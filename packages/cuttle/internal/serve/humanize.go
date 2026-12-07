package serve

import (
	"context"
	crand "crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/glim-sh/cuttle/internal/fingerprint"
)

// Behavioral humanization rewrites a driver's instant CDP Input events into
// human-like sequences before they reach Chrome. It is the dynamic half of
// stealth: a flawless fingerprint still fails behavioral checks (mouse-trajectory
// analysis, keystroke dynamics, isTrusted/cadence) when input teleports. Because
// the rewrite emits real Input.dispatch* commands over the same CDP session, the
// resulting events keep isTrusted=true with no JS stack - the property naive
// in-page humanizers cannot achieve.
//
// The statistics here deliberately beat the common uniform-jitter approach:
// movement time follows Fitts' law (scales with distance AND target size - the
// one pointing law behavioral detectors actually test), per-sample intervals are
// log-normal (right-skewed, like real motion, not flat-topped uniform), Bezier
// control points are randomized (no templated 25/75 arc), and positional noise is
// low-frequency correlated tremor rather than per-sample white noise (whose flat
// spectrum is itself a tell).

const (
	// Fitts' law movement time: MT = fittsA + fittsB*log2(dist/fittsW + 1).
	fittsA = 0.075 // s, intercept (base reaction/settle)
	fittsB = 0.105 // s/bit, slope
	// fittsW is the nominal effective target width. The Input layer carries no
	// element size, so we assume a small target - the conservative (slower) end,
	// which reads as more deliberate rather than flick-fast.
	fittsW = 18.0

	moveDurSigma  = 0.22 // log-normal sigma on total movement time
	moveStepMs    = 12.0 // target ms between emitted samples (real devices ~8-16ms)
	moveMinSteps  = 12
	moveMaxSteps  = 120
	moveDtSigma   = 0.28 // log-normal sigma on per-step dt (skews intervals right)
	ctrlPerpFrac  = 0.09 // gaussian sigma of perpendicular control-point offset / dist
	tremorPx      = 1.4  // peak correlated-tremor amplitude
	overshootProb = 0.14
)

const (
	interKeyBaseMs   = 85.0 // median gap between keystrokes
	keyDtSigma       = 0.35 // log-normal sigma on inter-key gap (skews right)
	keyHoldBaseMs    = 24.0 // median key DOWN->UP hold
	keyHoldSigma     = 0.30
	keyPauseProb     = 0.03 // chance a gap is a longer "thinking" pause instead
	keyPauseMeanMs   = 520.0
	keyPauseSpreadMs = 320.0

	typoProb            = 0.015 // per printable-letter chance of a corrected typo
	typoNoticeMs        = 180.0 // pause after the wrong key, before backspacing
	typoNoticeSpreadMs  = 90.0
	typoCorrectMs       = 90.0 // pause after backspacing, before the right key
	typoCorrectSpreadMs = 45.0
)

// CDP's mouseWheel always carries exactly one tick (input_handler.cc sets
// wheel_ticks to +-1), and a page reads that tick as wheelDeltaY 120. So every
// event is one notch of the persona's wheel, or wheelDeltaY and deltaY disagree.
const (
	wheelNotchWindowsPx = 100.0 // 3 lines per tick x kScrollbarPixelsPerLine (100/3)
	wheelNotchMacPx     = 40.0  // kScrollbarPixelsPerCocoaTick
	scrollMaxNotches    = 100

	scrollStrokeMin     = 2 // notches one finger stroke rolls
	scrollStrokeMax     = 6
	scrollNotchGapMs    = 30.0 // median gap between notches inside a stroke
	scrollNotchSigma    = 0.30
	scrollStrokePauseMs = 160.0 // median pause to reposition the finger between strokes
	scrollStrokeSigma   = 0.35

	// scrollBudget caps one wheel command's paced plan. The driver is answered
	// only after the last notch and the humanizer runs on the reader goroutine, so
	// a 100-notch plan at natural pace held every command on the connection for
	// 5-7s. Over budget every gap shrinks by one factor: notches stay whole and
	// the strokes keep their rhythm, just quicker.
	scrollBudget = 2500 * time.Millisecond
)

const (
	prePressMs     = 55.0 // median dwell after the cursor settles, before pressing
	prePressSigma  = 0.40
	clickHoldMs    = 80.0 // median button DOWN->UP hold of a click
	clickHoldSigma = 0.35

	queryTimeout = 2 * time.Second // bound on one probe round-trip
	// aimTimeout bounds one aim probe. The aim is optional - an unanswered first
	// probe presses the driver's exact point, an unanswered re-check keeps the
	// aim - so a slow page costs a click a quarter second, not the 2s a
	// settle-gate probe may take.
	aimTimeout = 250 * time.Millisecond
	// worldTimeout bounds the three setup calls that build a session's isolated
	// world and plant its mark, all together. They are not the gate itself, and
	// they are sequential (createIsolatedWorld needs getFrameTree's frameId), so
	// with queryTimeout on each they could add 6s to the first click of a
	// session - against awaitStable's promise that a click is never blocked, only
	// delayed. All three are cheap browser-side calls: a browser that misses this
	// deadline was going to stall the probe too.
	worldTimeout = 500 * time.Millisecond

	// Settle gate: wait for the target under the click point to stop moving
	// before pressing, so a click never lands on an element still animating into
	// place. gateSampleGap separates the two rect samples; on motion the gate
	// re-checks after a growing backoff, up to gateMaxRetries, then fails open.
	gateSampleGap  = 40 * time.Millisecond
	gateMaxRetries = 3

	// Post-click toggle verify + settle window: poll the pressed element's aria
	// toggle state (every togglePollGap) until it flips, for up to
	// togglePollBudget. verifyToggle returns the instant it flips - so a click that
	// works only waits the real open latency - and only a state that NEVER moves in
	// the whole window is treated as swallowed and re-clicked. The budget is
	// deliberately generous so a slow-but-working open is never re-clicked shut;
	// it doubles as the settle-before-ack hold, and only bites clicks that fail.
	togglePollBudget = 600 * time.Millisecond
	togglePollGap    = 35 * time.Millisecond
	tightHoldMs      = 30.0
	tightHoldSpread  = 10.0
)

// Off-centre aim. A click within 1px of a control's centre is a known automation
// tell (Playwright aims at the exact centre), so the cursor goes to a gaussian
// point around it instead: spread scaled to the box, kept aimInsetPx off its
// edges and aimMinOffPx off its centre on at least one axis, so a page rounding
// the click to whole pixels still sees it more than 1px away.
const (
	aimSpreadFrac  = 0.16 // sigma per axis as a fraction of the box side
	aimSpreadMaxPx = 24.0
	aimInsetPx     = 6.0
	aimMinOffPx    = 2.0
	aimTries       = 8
)

// mouseDownForce is the pressure a real mouse reports while a button is held.
// CDP defaults force to 0 and blink passes it through as PointerEvent.pressure,
// mapping only a NaN force (a real mouse) to 0.5.
const mouseDownForce = 0.5

// clickTarget is what the settle gate saw under the click point: the aria toggle
// state the post-click verify re-checks, plus enough identity to report what the
// click actually landed on.
type clickTarget struct {
	toggleAttr, toggleVal string
	desc                  string // tag#id.class of the hit element
	modal                 bool   // hit element sits inside a dialog or modal
	shifted               bool   // a different element took the point while settling
}

// gateBackoff returns the delay before settle-gate re-check number attempt
// (0-indexed), mirroring Playwright/cloakbrowser actionability's growing wait.
func gateBackoff(attempt int) time.Duration {
	schedule := []time.Duration{60 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond}
	if attempt >= len(schedule) {
		return schedule[len(schedule)-1]
	}
	return schedule[attempt]
}

// cdpKeyUp is the CDP key-event type dispatched to release a key.
const cdpKeyUp = "keyUp"

// CDP frame field names, hoisted so each literal appears once (and to satisfy
// goconst) across the humanizer's decode paths and command builders.
const (
	cdpID        = "id"
	cdpMethod    = "method"
	cdpParams    = "params"
	cdpSessionID = "sessionId"
	cdpType      = "type"
	cdpResult    = "result"
	cdpText      = "text"
	cdpValue     = "value"
	cdpURL       = "url"
	cdpExpr      = "expression"
	targetPage   = "page"

	cdpReturnByValue = "returnByValue"
	cdpEnabled       = "enabled"
)

const (
	methodMouse      = "Input.dispatchMouseEvent"
	methodKey        = "Input.dispatchKeyEvent"
	methodInsertText = "Input.insertText"
	// methodIMEComposition places text into the focused field as an uncommitted
	// IME composition - a whole value in ONE call, live in .value and submitted
	// with the form, with no insertText or dispatchKeyEvent frame ever crossing
	// the wire. See handleComposition.
	methodIMEComposition = "Input.imeSetComposition"
)

// isolatedWorldName labels the private execution context the probes evaluate in,
// so they never touch the page's main world. See query.
const isolatedWorldName = "cuttle_probe"

const (
	shiftModifier   = 8  // CDP modifier bit for Shift (Alt=1, Ctrl=2, Meta=4)
	vkShift         = 16 // windowsVirtualKeyCode for Shift
	keyLocationLeft = 1  // KeyboardEvent.DOM_KEY_LOCATION_LEFT

	// insertTextMaxRunes caps how many runes are typed as real keystrokes. The
	// budget is the driver's action timeout (playwright-cli defaults to 5000ms),
	// not the value's length: measured pacing is ~140ms/rune, so the old 80 ran
	// ~10.6s and anything over ~38 runes timed the driver out mid-word and got
	// retried into the field twice. 20 runes is ~2.8s, leaving room for the
	// log-normal tail. The remainder rides one insertText (see handleInsertText).
	insertTextMaxRunes = 20
)

// insertTextBudget bounds the rewrite in wall-clock terms; it must stay UNDER the
// driver's action timeout or the error it raises arrives after the driver has
// already given up. The humanizer runs on the reader goroutine, so an overlong
// type stalls every other command from that driver, not just the field.
const insertTextBudget = 4500 * time.Millisecond

// mouseEvent is one emitted cursor sample: an absolute position and the delay to
// wait BEFORE dispatching it (so the caller paces the sequence in real time).
type mouseEvent struct {
	x, y float64
	dt   time.Duration
}

// planMouseMove builds a humanized cursor trajectory from (fromX,fromY) to
// (toX,toY). The final event lands exactly on the target; intermediate samples
// ride a randomized cubic Bezier with correlated tremor, and an occasional
// overshoot-then-correct. rng makes it deterministic under test and unique per
// connection in production.
func planMouseMove(rng *rand.Rand, fromX, fromY, toX, toY float64) []mouseEvent {
	dx, dy := toX-fromX, toY-fromY
	dist := math.Hypot(dx, dy)
	if dist < 1 {
		return []mouseEvent{{x: toX, y: toY, dt: jitterDur(rng, 8, 4)}}
	}

	id := math.Log2(dist/fittsW + 1)
	mt := clampF((fittsA+fittsB*id)*logNormal(rng, moveDurSigma), 0.04, 2.0)
	steps := clampI(int(math.Round(mt*1000/moveStepMs)), moveMinSteps, moveMaxSteps)

	// Randomized control points: anchors jittered along the path and offset along
	// its normal by a gaussian, so the arc is never the fixed shape a classifier
	// could template.
	nx, ny := -dy/dist, dx/dist
	t1 := 0.2 + rng.Float64()*0.2
	t2 := 0.6 + rng.Float64()*0.2
	o1 := rng.NormFloat64() * ctrlPerpFrac * dist
	o2 := rng.NormFloat64() * ctrlPerpFrac * dist
	p1x, p1y := fromX+dx*t1+nx*o1, fromY+dy*t1+ny*o1
	p2x, p2y := fromX+dx*t2+nx*o2, fromY+dy*t2+ny*o2

	// Correlated tremor: two low-frequency sinusoids with random phase, enveloped
	// to zero at both ends. Smooth, human wander - not per-sample white noise.
	f1, f2 := 1.0+rng.Float64()*2, 2.0+rng.Float64()*3
	ph1, ph2 := rng.Float64()*2*math.Pi, rng.Float64()*2*math.Pi
	a1 := tremorPx * (0.5 + rng.Float64())
	a2 := tremorPx * (0.3 + rng.Float64()*0.5)
	skew := 0.85 + rng.Float64()*0.3

	stepMs := mt * 1000 / float64(steps)
	events := make([]mouseEvent, 0, steps+1)
	for i := 1; i <= steps; i++ {
		p := float64(i) / float64(steps)
		e := easeInOut(p, skew)
		bx, by := cubicBezier(e, fromX, fromY, p1x, p1y, p2x, p2y, toX, toY)
		env := math.Sin(math.Pi * p)
		tx := env * (a1*math.Sin(2*math.Pi*f1*p+ph1) + a2*math.Sin(2*math.Pi*f2*p+ph2))
		ty := env * (a1*math.Cos(2*math.Pi*f1*p+ph1) + a2*math.Cos(2*math.Pi*f2*p+ph2)) * 0.7
		dt := time.Duration(stepMs * logNormal(rng, moveDtSigma) * float64(time.Millisecond))
		events = append(events, mouseEvent{x: bx + tx, y: by + ty, dt: dt})
	}
	// Pin the last sample to the exact target so tremor never leaves the cursor
	// a pixel off the move's target, where the press lands.
	events[len(events)-1] = mouseEvent{x: toX, y: toY, dt: events[len(events)-1].dt}

	// Occasional overshoot then correction: land a few px past, settle back.
	if rng.Float64() < overshootProb {
		ux, uy := dx/dist, dy/dist
		over := 3 + rng.Float64()*5
		events[len(events)-1] = mouseEvent{x: toX + ux*over, y: toY + uy*over, dt: events[len(events)-1].dt}
		events = append(events, mouseEvent{x: toX, y: toY, dt: jitterDur(rng, 45, 20)})
	}
	return events
}

func cubicBezier(t, x0, y0, x1, y1, x2, y2, x3, y3 float64) (float64, float64) {
	u := 1 - t
	c0, c1, c2, c3 := u*u*u, 3*u*u*t, 3*u*t*t, t*t*t
	return c0*x0 + c1*x1 + c2*x2 + c3*x3, c0*y0 + c1*y1 + c2*y2 + c3*y3
}

// easeInOut is a smoothstep with an asymmetry knob: skew!=1 tilts the balance of
// acceleration vs deceleration so the velocity profile is not perfectly mirrored.
func easeInOut(p, skew float64) float64 {
	pe := math.Pow(p, skew)
	return pe * pe * (3 - 2*pe)
}

// logNormal returns a positive multiplier with median 1 and the given sigma, for
// right-skewed jitter on durations and intervals.
func logNormal(rng *rand.Rand, sigma float64) float64 {
	return math.Exp(rng.NormFloat64() * sigma)
}

// jitterDur returns meanMs +/- spreadMs (uniform), floored at 1ms.
func jitterDur(rng *rand.Rand, meanMs, spreadMs float64) time.Duration {
	ms := meanMs + (rng.Float64()-0.5)*2*spreadMs
	if ms < 1 {
		ms = 1
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func clampF(v, lo, hi float64) float64 {
	return math.Min(math.Max(v, lo), hi)
}

func clampI(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// scrollEvent is one emitted wheel notch: a delta and the delay to wait BEFORE
// dispatching it.
type scrollEvent struct {
	dx, dy float64
	dt     time.Duration
}

// planScroll turns one (deltaX,deltaY) wheel command into whole notches of
// notchPx, one axis per notch, rolled in short finger strokes: quick notches
// that slow at a stroke's ends, then a pause before the next stroke. The total is
// the request rounded to whole notches, at least one per non-zero axis, since no
// real wheel scrolls a fraction of a notch, and at most scrollMaxNotches per
// axis. The whole plan fits in scrollBudget.
func planScroll(rng *rand.Rand, deltaX, deltaY, notchPx float64) []scrollEvent {
	events := make([]scrollEvent, 0, notchCount(deltaY, notchPx)+notchCount(deltaX, notchPx))
	for range notchCount(deltaY, notchPx) {
		events = append(events, scrollEvent{dy: math.Copysign(notchPx, deltaY)})
	}
	for range notchCount(deltaX, notchPx) {
		events = append(events, scrollEvent{dx: math.Copysign(notchPx, deltaX)})
	}

	pos, size := 0, scrollStrokeSize(rng)
	for i := range events {
		switch {
		case i == 0:
			events[i].dt = jitterDur(rng, 12, 6)
		case pos == 0:
			events[i].dt = time.Duration(scrollStrokePauseMs * logNormal(rng, scrollStrokeSigma) * float64(time.Millisecond))
		default:
			p := (float64(pos) + 0.5) / float64(size)
			events[i].dt = time.Duration(scrollNotchGapMs / scrollEnvelope(p) * logNormal(rng, scrollNotchSigma) * float64(time.Millisecond))
		}
		if pos++; pos == size {
			pos, size = 0, scrollStrokeSize(rng)
		}
	}
	var total time.Duration
	for _, e := range events {
		total += e.dt
	}
	if total > scrollBudget {
		f := float64(scrollBudget) / float64(total)
		for i := range events {
			events[i].dt = time.Duration(float64(events[i].dt) * f)
		}
	}
	return events
}

// notchCount is how many whole notches of notchPx best cover delta.
func notchCount(delta, notchPx float64) int {
	if delta == 0 {
		return 0
	}
	return clampI(int(math.Round(math.Abs(delta)/notchPx)), 1, scrollMaxNotches)
}

func scrollStrokeSize(rng *rand.Rand) int {
	return scrollStrokeMin + rng.IntN(scrollStrokeMax-scrollStrokeMin+1)
}

// wheelNotchPx is one notch of the persona's wheel. The macOS persona's
// devicePixelRatio of 2 halves both deltaY and wheelDeltaY, so their ratio, the
// thing a page can check, stays a real Mac's.
func wheelNotchPx() float64 {
	if fingerprint.PersonaIsMacOS() {
		return wheelNotchMacPx
	}
	return wheelNotchWindowsPx
}

// scrollEnvelope is a trapezoid in [0,1]: ramps up over the first fifth, cruises
// at 1, ramps down over the last fifth (min 0.4 so the ends never stall).
func scrollEnvelope(p float64) float64 {
	switch {
	case p < 0.2:
		return 0.4 + 3*p
	case p > 0.8:
		return 0.4 + 3*(1-p)
	default:
		return 1.0
	}
}

// humanizeIDBase is the id floor for humanizer-injected Input commands: far above
// any real client id (drivers count up from 1) so their browser responses are
// recognizable and swallowed instead of leaking to the driver, yet well under
// math.MaxInt32. Chrome parses a CDP message id as a 32-bit int and rejects
// anything larger with "Message must have integer 'id' property" - so this base
// (and the whole per-connection range above it) MUST stay below 2^31. It sits
// below injectedIDBase (proxy-auth's 2e9 range, also under 2^31): the two ranges
// [1e9,2e9) and [2e9,2^31) never overlap, and the humanizer resets nextID per
// connection so its 1e9-wide range is never exhausted.
const humanizeIDBase = 1_000_000_000

// humanizer rewrites a driver's Input.dispatchMouseEvent commands into human
// motion. It lives for one CDP connection. Cursor state is touched only by the
// client->browser goroutine (all Input flows one way); the injected-id set is
// shared with the browser->client loop, which swallows the injected commands'
// responses.
type humanizer struct {
	ctx        context.Context //nolint:containedctx // bounds paced injection to the connection
	enabled    bool
	rng        *rand.Rand
	cdpSend    func(websocket.MessageType, []byte) error
	clientSend func(websocket.MessageType, []byte) error
	typeBudget time.Duration // 0 = insertTextBudget; raised in tests

	// secrets is the pool-wide store; seed keys this connection's bucket in it.
	// The secrets path runs whether or not humanization is enabled, so neither
	// field may be gated on `enabled` (see secretfill.go).
	secrets *secretStore
	seed    string
	// secretBudget overrides secretTypeBudget; tests shorten it so a paced type
	// stays well inside `go test` wall-clock.
	secretBudget time.Duration

	// cursor + last-click state, touched only by the client->browser goroutine.
	curX, curY               float64
	lastClickX, lastClickY   float64 // humanized point a press landed on; a held move or release at the press point goes there
	lastPressCX, lastPressCY float64 // the driver's ORIGINAL press coords, to tell a click from a drag
	haveClick                bool

	// aim is the off-centre point the cursor was sent to when the driver aimed at
	// aimFrom; a later move or press at the same driver point reuses it.
	aimFromX, aimFromY float64
	aimX, aimY         float64
	haveAim            bool

	// toggle state (aria-expanded/-pressed/-checked) of the element under the last
	// press, captured by the settle gate and re-checked after release so a click a
	// widget silently swallowed can be retried. Empty attr = no toggle to verify.
	pressToggleAttr string
	pressToggleVal  string

	// composed holds the text of the composition handleComposition just typed
	// out, so the driver's insertText commit of that same value is answered
	// rather than typed a second time. Same goroutine as the cursor state above.
	composed string

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]struct{}
	waiters  map[int64]chan []byte // ids whose response is awaited (queries) not just swallowed
	worlds   map[string]probeWorld // session id -> isolated world for the probes
	inFlight atomic.Int64          // count of pending injected ids; a cheap steady-state gate
}

func newHumanizer(ctx context.Context, enabled bool, secrets *secretStore, seed string, cdpSend, clientSend func(websocket.MessageType, []byte) error) *humanizer {
	return &humanizer{
		ctx:        ctx,
		enabled:    enabled,
		secrets:    secrets,
		seed:       seed,
		rng:        rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())), //nolint:gosec // motion jitter, not security-sensitive
		cdpSend:    cdpSend,
		clientSend: clientSend,
		typeBudget: insertTextBudget,
		nextID:     humanizeIDBase,
		pending:    map[int64]struct{}{},
		waiters:    map[int64]chan []byte{},
		worlds:     map[string]probeWorld{},
	}
}

// handleClientMsg intercepts a decoded client->browser command. It returns true
// when it has fully handled the command (emitted a humanized sequence and
// answered the driver) so the caller must NOT forward the original; false to
// forward as-is (possibly after pacing it in real time).
func (h *humanizer) handleClientMsg(msg map[string]any) bool {
	params, _ := msg[cdpParams].(map[string]any)
	if params == nil {
		return false
	}
	sid := asString(msg[cdpSessionID])
	switch asString(msg[cdpMethod]) {
	case methodMouse:
		return h.handleMouse(msg, params, sid)
	case methodKey:
		return h.handleKey(params, sid)
	case methodInsertText:
		return h.handleInsertText(msg, params, sid)
	case methodIMEComposition:
		return h.handleComposition(msg, params, sid)
	default:
		return false
	}
}

func (h *humanizer) handleMouse(msg, params map[string]any, sid string) bool {
	x, y := asFloat(params["x"]), asFloat(params["y"])
	buttons, modifiers := asFloat(params["buttons"]), asFloat(params["modifiers"])
	switch asString(params[cdpType]) {
	case "mouseMoved":
		// Replace the instant teleport with a curved, paced trajectory, then
		// answer the driver's command ourselves - the browser never sees the
		// original single move, only our sequence. A move with a button held is a
		// drag, whose path the driver means exactly, so only a free move is aimed;
		// a held move back at the press point returns to where the press landed.
		tx, ty := x, y
		switch {
		case buttons == 0:
			tx, ty = h.aimAt(sid, x, y)
		case h.atPress(x, y):
			tx, ty = h.lastClickX, h.lastClickY
		}
		h.emitMove(h.curX, h.curY, tx, ty, sid, buttons, modifiers)
		h.curX, h.curY = tx, ty
		id, _ := clientID(msg)
		_ = h.clientSend(websocket.MessageText, okResponse(id, sid))
		return true
	case "mousePressed":
		// Settle gate (fail-open): wait for whatever is under the target point to
		// stop moving before we commit, so a click never lands on an element still
		// animating into place (e.g. an option in a just-opened dropdown). It also
		// captures the element's aria toggle state for the post-release verify.
		tgt := h.awaitStable(sid, x, y)
		h.pressToggleAttr, h.pressToggleVal = tgt.toggleAttr, tgt.toggleVal
		// The gate already hit-tests the point; saying what it found turns a click
		// that silently hits an overlay into one line naming the culprit.
		// Only a shifted target is an anomaly; clicking inside a modal is routine
		// (consent banners, pickers), so it rides the message rather than firing one.
		if tgt.shifted && tgt.desc != "" {
			where := ""
			if tgt.modal {
				where = " (inside a modal/dialog)"
			}
			logWarn("humanize: click at (%.0f,%.0f) landed on %s%s - a different element took the point while settling",
				x, y, tgt.desc, where)
		}
		// Press where the approach already aimed: aimAt reuses the aim of the move
		// to this same driver point, and keeps it when its re-check gets no answer.
		// A fresh pick, or a fall back to the exact point, would fire a micro-move
		// away from where the cursor rests, and blur/dismiss-sensitive widgets
		// (Material/CDK selects, menus) read that as a mouse-leave and never open.
		// Only a re-check that answers "no longer on the element" moves the press.
		// A press with no preceding move still gets an approach, made before the
		// button goes down so it carries none.
		px, py := h.aimAt(sid, x, y)
		if math.Hypot(px-h.curX, py-h.curY) > 2 {
			h.emitMove(h.curX, h.curY, px, py, sid, 0, modifiers)
		}
		h.curX, h.curY = px, py
		h.lastPressCX, h.lastPressCY = x, y
		h.lastClickX, h.lastClickY = px, py
		h.haveClick = true
		h.sleep(h.prePressDwell())
		params["x"], params["y"] = px, py
		setButtonForce(params)
		return h.forwardRewritten(msg)
	case "mouseReleased":
		// Release at the same point as its press (a click), holding the button a
		// human moment first. A release whose coords differ from the press is a
		// drag - forward it verbatim rather than snap it to the press point.
		px, py := x, y
		isClick := h.atPress(x, y)
		isLeftClick := isClick && asString(params["button"]) == "left"
		if isClick {
			px, py = h.lastClickX, h.lastClickY
		}
		h.haveClick = false
		h.curX, h.curY = px, py
		h.sleep(h.clickHold())
		params["x"], params["y"] = px, py
		setButtonForce(params)
		// Settle-before-ack: a left click on an element that exposes a toggle state
		// (aria-expanded/-pressed/-checked) is the race-prone case - the widget
		// opens a beat after the click, so a driver that snapshots the instant its
		// click() returns reads the OLD state, thinks nothing happened, and re-clicks
		// (which toggles it shut). Here we dispatch the release ourselves (injected,
		// swallowed), then WITHHOLD the driver's ack until verifyToggle sees the
		// state settle (or re-issues one tight click if it never does), and only then
		// answer the driver - so its next read reflects the reacted DOM. Every other
		// release forwards immediately under the driver's id, unchanged.
		if isLeftClick && h.pressToggleAttr != "" {
			h.inject(sid, methodMouse, params)
			h.verifyToggle(sid, px, py, modifiers)
			id, _ := clientID(msg)
			_ = h.clientSend(websocket.MessageText, okResponse(id, sid))
			return true
		}
		return h.forwardRewritten(msg)
	case "mouseWheel":
		// Replace one big wheel event with paced whole notches, then answer the
		// driver ourselves. A driver wheels where it believes the cursor is, so a
		// wheel at the point it last aimed goes to the aim the cursor really sits on.
		if h.haveAim && x == h.aimFromX && y == h.aimFromY {
			x, y = h.aimX, h.aimY
		}
		h.emitScroll(x, y, asFloat(params["deltaX"]), asFloat(params["deltaY"]), sid, modifiers)
		id, _ := clientID(msg)
		_ = h.clientSend(websocket.MessageText, okResponse(id, sid))
		return true
	default:
		return false
	}
}

// atPress reports whether the driver's (x,y) is the held press's own point,
// within the 2px that still makes a release there a click rather than a drag.
func (h *humanizer) atPress(x, y float64) bool {
	return h.haveClick && math.Hypot(x-h.lastPressCX, y-h.lastPressCY) < 2
}

// handleKey paces a driver key event with human timing and, occasionally,
// injects a QWERTY-adjacent typo the driver never asked for and corrects it. It
// always returns false: the driver's OWN key event is forwarded (keeping its
// exact keycodes/text/isTrusted), just delayed - only the extra typo keystrokes
// are synthesized. keystroke-dynamics detectors histogram the DOWN->UP hold and
// key-to-key gaps; both are log-normal here, not the flat uniform a naive
// humanizer emits.
func (h *humanizer) handleKey(params map[string]any, sid string) bool {
	switch asString(params[cdpType]) {
	case "keyDown", "rawKeyDown":
		if text := asString(params[cdpText]); isTypoable(text) && h.rng.Float64() < typoProb {
			h.emitTypo(text, sid)
		}
		h.sleep(h.interKeyDelay())
	case cdpKeyUp:
		h.sleep(h.keyHold())
	}
	return false
}

// emitTypo types a wrong (adjacent) key, pauses as if noticing, backspaces it,
// and pauses again before the real key is forwarded. Net text is unchanged - the
// injected char is deleted by the injected Backspace, all self-contained.
//
// The wrong key goes out through the same full key shape as a real one
// (charKeyParams: code, virtual-key code, and a held Shift for a capital). A
// bare {key,text} pair would land a keydown with code "", keyCode 0 and
// shiftKey false on an uppercase letter - the exact anomaly typeChar holds Shift
// to avoid, injected right next to the character it is imitating.
func (h *humanizer) emitTypo(text, sid string) {
	wrong := adjacentKey(h.rng, text)
	if wrong == "" {
		return
	}
	if k, ok := charKeys[[]rune(wrong)[0]]; ok {
		h.typeKey(sid, k)
	} else {
		h.inject(sid, methodKey, keyEventParams("keyDown", wrong, wrong, "", 0))
		h.inject(sid, methodKey, keyEventParams(cdpKeyUp, "", wrong, "", 0))
	}
	if !h.sleep(jitterDur(h.rng, typoNoticeMs, typoNoticeSpreadMs)) {
		return
	}
	for _, typ := range []string{"rawKeyDown", cdpKeyUp} {
		h.inject(sid, methodKey, keyEventParams(typ, "", "Backspace", "Backspace", 8))
	}
	h.sleep(jitterDur(h.rng, typoCorrectMs, typoCorrectSpreadMs))
}

// keyEventParams builds an Input.dispatchKeyEvent params map. A key with text
// produces a character; code + a virtual-key code are needed for named keys
// (e.g. Backspace) to register as the real key rather than inert text.
func keyEventParams(typ, text, key, code string, vk int) map[string]any {
	p := map[string]any{cdpType: typ}
	if text != "" {
		p["text"] = text
	}
	if key != "" {
		p["key"] = key
	}
	if code != "" {
		p["code"] = code
	}
	if vk != 0 {
		p["windowsVirtualKeyCode"] = vk
		p["nativeVirtualKeyCode"] = vk
	}
	return p
}

// inject fires one proxy-owned CDP command under an injected id, so the browser's
// reply is swallowed rather than forwarded to a driver that never sent it.
// It reports whether the frame reached the wire, which a caller about to ack a
// value must check; keystroke callers have no better answer than dropping it.
func (h *humanizer) inject(sid, method string, params map[string]any) bool {
	id := h.allocID()
	if err := h.cdpSend(websocket.MessageText, dispatchCmd(id, method, sid, params)); err != nil {
		h.releaseID(id)
		return false
	}
	return true
}

// handleInsertText replaces a driver's Input.insertText with real keystrokes.
// Both drivers' fill() lands here: Playwright's injected fill selects the field's
// text and commits the whole value through insertText, which Chrome routes down
// the IME path - so the field ends up populated by a single input event with ZERO
// keydown/keyup. That absence is exactly what a keystroke-dynamics detector reads
// as "no human typed here", and it is the one input path the humanizer never saw.
//
// Typing it out costs nothing in correctness: the client has ALREADY selected the
// old text, so the first keystroke replaces it just as the commit would have (no
// select-all of our own is needed). Characters with no US-layout keycode - emoji,
// CJK, accents, newlines - keep their runs on insertText, the same carve-out
// Playwright's own keyboard.type makes.
func (h *humanizer) handleInsertText(msg, params map[string]any, sid string) bool {
	// Decided before any keystroke goes out: once we have typed, forwarding the
	// original too would type the value twice.
	id, hasID := clientID(msg)
	if !hasID {
		return false // nothing is waiting on a reply; let the original through
	}
	text := asString(params[cdpText])
	if text == "" {
		return false // nothing to type: forward as-is
	}
	// A composition we already typed out (handleComposition) is committed by the
	// driver with an insertText carrying the same value. Typing it again would
	// double the field, so the commit is answered without touching the browser.
	// Consumed either way: only the composition's OWN commit can match.
	if composed := h.composed; composed != "" {
		h.composed = ""
		if composed == text {
			_ = h.clientSend(websocket.MessageText, okResponse(id, sid))
			return true
		}
	}
	if !hasTypeable(text) {
		// All emoji/CJK: re-injecting the identical command under our own id would
		// only cost a round-trip and hide the browser's real answer.
		return false
	}

	// The client has already selected the field's existing text, so the head's
	// first keystroke replaces it and the tail appends at the caret.
	return h.typeValueAndAck(id, sid, text)
}

// handleComposition rewrites a driver's Input.imeSetComposition into real
// keystrokes. It is the humanizer's blind spot: one call places a whole value,
// the value is live in .value and the form submits it, yet no insertText and no
// dispatchKeyEvent ever crosses the wire - so it was never humanized and never
// counted, fill()'s zero-keystroke tell in a new costume. (The composition path
// also ignores the field's own maxlength, which the insertText path respects.)
// Playwright never emits it, so rewriting costs no supported flow today.
//
// A GENUINE composition is left alone: one carrying a replacement range is
// mid-edit, and one with no US-layout-typeable rune is the CJK case the IME path
// exists for. Both forward unchanged and are logged, because a value placed that
// way is still a value the humanizer did not see.
func (h *humanizer) handleComposition(msg, params map[string]any, sid string) bool {
	text := asString(params[cdpText])
	if text == "" {
		return false // clearing or cancelling a composition places no value
	}
	id, hasID := clientID(msg)
	if !hasID {
		return false // nothing is waiting on a reply; let the original through
	}
	_, hasStart := params["replacementStart"]
	_, hasEnd := params["replacementEnd"]
	if hasStart || hasEnd || !hasTypeable(text) {
		logWarn("humanize: forwarding %s verbatim (%d runes) - a composition with a replacement range or no typeable rune is a real IME edit, but its text reaches the field unhumanized",
			methodIMEComposition, len([]rune(text)))
		return false
	}
	// The commit that follows carries this same text; remember it so the value is
	// typed once, not twice.
	h.composed = text
	return h.typeValueAndAck(id, sid, text)
}

// typeValueAndAck types text as humanized keystrokes and answers the driver's
// command itself - the original frame must never also reach the browser, or the
// value lands twice. Runes past insertTextMaxRunes ride one insertText so a long
// value cannot blow the driver's action timeout. Always returns true (handled).
func (h *humanizer) typeValueAndAck(id any, sid, text string) bool {
	runes := []rune(text)
	head, tail := runes, []rune(nil)
	if len(runes) > insertTextMaxRunes {
		head, tail = runes[:insertTextMaxRunes], runes[insertTextMaxRunes:]
	}

	done, abandoned := h.typeHumanized(sid, head, 0, false)
	if abandoned {
		// Never ack a partial type: the driver would advance believing the field
		// holds the whole value.
		h.answerError(id, sid, fmt.Sprintf(
			"cuttle: humanized typing stopped after %d of %d characters (budget %s) - the field holds a partial value; re-read it before continuing",
			done, len(runes), h.typingBudget(),
		))
		return true
	}
	if len(tail) > 0 && !h.inject(sid, methodInsertText, map[string]any{cdpText: string(tail)}) {
		// Same rule as the abandoned head: never ack a partial type.
		h.answerError(id, sid, fmt.Sprintf(
			"cuttle: humanized typing sent %d of %d characters - the connection dropped the rest; the field holds a partial value",
			len(head), len(runes),
		))
		return true
	}

	_ = h.clientSend(websocket.MessageText, okResponse(id, sid))
	return true
}

// typeHumanized types runes as real keystrokes, batching each run of characters
// with no US-layout keycode onto one insertText (the same carve-out Playwright's
// keyboard.type makes). It returns how many runes landed and whether the budget
// or a torn-down connection cut it short. noTypo suppresses the injected-typo
// behaviour, which a secret must never take (see substitute).
func (h *humanizer) typeHumanized(sid string, runes []rune, budget time.Duration, noTypo bool) (int, bool) {
	var untypeable []rune
	// The batched run is counted in done before it is sent, so a frame that never
	// reaches the wire has to abandon rather than be reported as landed. flush
	// reports how many runes it carried so the caller can take them back off done.
	flush := func() (int, bool) {
		n := len(untypeable)
		if n == 0 {
			return 0, true
		}
		ok := h.inject(sid, methodInsertText, map[string]any{cdpText: string(untypeable)})
		untypeable = untypeable[:0]
		return n, ok
	}
	if budget <= 0 {
		budget = h.typingBudget()
	}
	deadline := time.Now().Add(budget)
	done := 0
	abandoned := false
	for _, r := range runes {
		if time.Now().After(deadline) {
			abandoned = true
			break
		}
		k, ok := charKeys[r]
		if !ok {
			untypeable = append(untypeable, r)
			done++
			continue
		}
		if n, ok := flush(); !ok {
			return done - n, true
		}
		if !h.typeChar(sid, k, noTypo) {
			abandoned = true // connection torn down mid-word
			break
		}
		done++
	}
	if n, ok := flush(); !ok {
		return done - n, true
	}
	return done, abandoned
}

// typingBudget is the wall-clock ceiling on one rewritten value; tests raise it.
func (h *humanizer) typingBudget() time.Duration {
	if h.typeBudget <= 0 {
		return insertTextBudget
	}
	return h.typeBudget
}

// hasTypeable reports whether any rune of text has a US-layout keycode.
func hasTypeable(text string) bool {
	for _, r := range text {
		if _, ok := charKeys[r]; ok {
			return true
		}
	}
	return false
}

// typeChar paces one character: the gap before it, an occasional corrected typo,
// then the keystroke itself. Returns false when the connection went away.
func (h *humanizer) typeChar(sid string, k charKey, noTypo bool) bool {
	if !h.sleep(h.interKeyDelay()) {
		return false
	}
	if ch := string(k.char); h.shouldTypo(ch, noTypo) {
		h.emitTypo(ch, sid)
	}
	return h.typeKey(sid, k)
}

// shouldTypo decides whether this character gets fumbled and corrected. A secret
// never does: emitTypo corrects with a blind Backspace, and on a segmented
// auto-advancing OTP field the wrong character advances focus, so the Backspace
// lands in the NEXT box.
func (h *humanizer) shouldTypo(ch string, noTypo bool) bool {
	return !noTypo && isTypoable(ch) && h.rng.Float64() < typoProb
}

// typeKey emits one character's keystroke, holding Shift around it when the
// character needs one. Playwright does NOT press Shift for capitals - it sends a
// bare key with modifiers 0, leaving event.shiftKey false on an uppercase letter,
// an anomaly no real keyboard produces. Pressing it is both more correct and more
// human. The release always goes out, even when the hold was cut short, so a
// teardown mid-keystroke never leaves a key logically down.
func (h *humanizer) typeKey(sid string, k charKey) bool {
	if k.shift {
		h.inject(sid, methodKey, shiftKeyParams("rawKeyDown"))
	}
	h.inject(sid, methodKey, charKeyParams("keyDown", k))
	held := h.sleep(h.keyHold())
	h.inject(sid, methodKey, charKeyParams(cdpKeyUp, k))
	if k.shift {
		h.inject(sid, methodKey, shiftKeyParams(cdpKeyUp))
	}
	return held
}

// charKeyParams builds the Input.dispatchKeyEvent params for one printable
// character - the same shape a driver's own pressSequentially would send, so an
// injected keystroke is indistinguishable from a driver-issued one.
func charKeyParams(typ string, k charKey) map[string]any {
	p := keyEventParams(typ, "", string(k.char), k.code, k.vk)
	if k.shift {
		p["modifiers"] = shiftModifier
	}
	if typ != cdpKeyUp {
		p["text"] = string(k.char)
		p["unmodifiedText"] = string(k.base)
	}
	return p
}

func shiftKeyParams(typ string) map[string]any {
	p := keyEventParams(typ, "", "Shift", "ShiftLeft", vkShift)
	p["location"] = keyLocationLeft
	if typ != cdpKeyUp {
		p["modifiers"] = shiftModifier
	}
	return p
}

// charKey is one produced character and the CDP identity a real keystroke of it
// carries: the physical key (code, virtual-key code), the character that key
// produces unshifted, and whether Shift is held to reach this one.
type charKey struct {
	code       string
	vk         int
	char, base rune
	shift      bool
}

// charKeys indexes the US layout by produced character. Anything absent has no
// keycode to synthesize and stays on the insertText path.
var charKeys = buildCharKeys()

func buildCharKeys() map[rune]charKey {
	m := map[rune]charKey{}
	// shifted is 0 for a key that produces nothing extra with Shift held.
	add := func(code string, vk int, base, shifted rune) {
		m[base] = charKey{code: code, vk: vk, char: base, base: base}
		if shifted != 0 {
			m[shifted] = charKey{code: code, vk: vk, char: shifted, base: base, shift: true}
		}
	}
	for i := range 26 {
		add("Key"+string(rune('A'+i)), 65+i, rune('a'+i), rune('A'+i))
	}
	const digitShifts = ")!@#$%^&*("
	for i := range 10 {
		add("Digit"+string(rune('0'+i)), 48+i, rune('0'+i), rune(digitShifts[i]))
	}
	for _, k := range []struct {
		code          string
		vk            int
		base, shifted rune
	}{
		{"Space", 32, ' ', 0},
		{"Semicolon", 186, ';', ':'},
		{"Equal", 187, '=', '+'},
		{"Comma", 188, ',', '<'},
		{"Minus", 189, '-', '_'},
		{"Period", 190, '.', '>'},
		{"Slash", 191, '/', '?'},
		{"Backquote", 192, '`', '~'},
		{"BracketLeft", 219, '[', '{'},
		{"Backslash", 220, '\\', '|'},
		{"BracketRight", 221, ']', '}'},
		{"Quote", 222, '\'', '"'},
	} {
		add(k.code, k.vk, k.base, k.shifted)
	}
	return m
}

func (h *humanizer) interKeyDelay() time.Duration {
	if h.rng.Float64() < keyPauseProb {
		return jitterDur(h.rng, keyPauseMeanMs, keyPauseSpreadMs)
	}
	return time.Duration(interKeyBaseMs * logNormal(h.rng, keyDtSigma) * float64(time.Millisecond))
}

func (h *humanizer) keyHold() time.Duration {
	return time.Duration(keyHoldBaseMs * logNormal(h.rng, keyHoldSigma) * float64(time.Millisecond))
}

// emitMove dispatches a paced, humanized cursor trajectory to the browser.
func (h *humanizer) emitMove(fromX, fromY, toX, toY float64, sid string, buttons, modifiers float64) {
	for _, e := range planMouseMove(h.rng, fromX, fromY, toX, toY) {
		if !h.sleep(e.dt) {
			return
		}
		id := h.allocID()
		if err := h.cdpSend(websocket.MessageText, moveCmd(id, sid, e.x, e.y, buttons, modifiers)); err != nil {
			h.releaseID(id)
			return
		}
	}
}

// emitScroll dispatches the requested scroll as paced whole wheel notches.
func (h *humanizer) emitScroll(x, y, deltaX, deltaY float64, sid string, modifiers float64) {
	notch := wheelNotchPx()
	if math.Max(math.Abs(deltaX), math.Abs(deltaY)) > (scrollMaxNotches+0.5)*notch {
		logInfo("humanize: wheel (%.0f,%.0f) capped at %d notches of %.0fpx per command; the rest needs another wheel",
			deltaX, deltaY, scrollMaxNotches, notch)
	}
	for _, e := range planScroll(h.rng, deltaX, deltaY, notch) {
		if !h.sleep(e.dt) {
			return
		}
		id := h.allocID()
		if err := h.cdpSend(websocket.MessageText, wheelCmd(id, sid, x, y, e.dx, e.dy, modifiers)); err != nil {
			h.releaseID(id)
			return
		}
	}
}

// aimAt returns where the cursor really goes when the driver aims at (x,y). A
// point at the exact centre of an element, which is where Playwright's click()
// aims, becomes a verified off-centre point inside that element; any other point,
// and any doubt, stays exact. The same driver point keeps the same aim while it
// still hits, so hover-then-click and a double click land as one gesture.
//
// Aiming runs only in the session's isolated world. In the main world the page
// owns elementFromPoint and getBoundingClientRect, so it could choose where the
// press lands; with no isolated world the press goes to the exact point.
func (h *humanizer) aimAt(sid string, x, y float64) (float64, float64) {
	world := h.isolatedWorld(sid)
	if world.id == 0 {
		h.haveAim = false
		return x, y
	}
	if h.haveAim && x == h.aimFromX && y == h.aimFromY {
		// No answer is no evidence the aim stopped hitting: keep it (see the press
		// path in handleMouse). Only an answered miss re-aims.
		if i, answered := h.aimHit(sid, world, x, y, [][2]float64{{h.aimX, h.aimY}}); i == 0 || !answered {
			return h.aimX, h.aimY
		}
	}
	h.haveAim = false
	res, ok, _ := h.evaluateIn(sid, centredBoxExpr(x, y), world, aimTimeout)
	if !ok || res == nil {
		return x, y
	}
	box := aimBox{x: asFloat(res["left"]), y: asFloat(res["top"]), w: asFloat(res["width"]), h: asFloat(res["height"])}
	// The probe already requires this; checked again so no answer can steer the
	// draw around a box that is not the driver's target.
	if box.w < 1 || box.h < 1 || math.Abs(box.x+box.w/2-x) > 1 || math.Abs(box.y+box.h/2-y) > 1 {
		return x, y
	}
	// A wide draw can land on something covering part of the element (an
	// overlay, a positioned sibling, a nested control), so a tighter draw backs it up.
	wx, wy := offCentre(h.rng, box, 1)
	nx, ny := offCentre(h.rng, box, 0.5)
	pts := [][2]float64{{wx, wy}, {nx, ny}}
	i, _ := h.aimHit(sid, world, x, y, pts)
	if i < 0 {
		return x, y
	}
	h.aimFromX, h.aimFromY = x, y
	h.aimX, h.aimY = pts[i][0], pts[i][1]
	h.haveAim = true
	return h.aimX, h.aimY
}

// aimHit returns the index of the first point that still lands inside the
// element centred on (cx,cy) and under the same interactive element as the
// centre does, or -1. answered is false when the probe got no answer at all.
func (h *humanizer) aimHit(sid string, world probeWorld, cx, cy float64, pts [][2]float64) (int, bool) {
	res, ok, _ := h.evaluateIn(sid, aimHitExpr(cx, cy, pts), world, aimTimeout)
	if !ok || res == nil {
		return -1, false
	}
	i, ok := res["i"].(float64)
	if !ok {
		return -1, false
	}
	if i < 0 || int(i) >= len(pts) {
		return -1, true
	}
	return int(i), true
}

// aimBox is an element's viewport box, as getBoundingClientRect reports it.
type aimBox struct{ x, y, w, h float64 }

// offCentre draws a press point inside b around its centre: gaussian per axis
// with sigma scaled by spread, aimInsetPx off the edges where the box allows, and
// aimMinOffPx off the centre on some axis whenever the box is 8px or more a side.
func offCentre(rng *rand.Rand, b aimBox, spread float64) (float64, float64) {
	cx, cy := b.x+b.w/2, b.y+b.h/2
	hx := b.w/2 - math.Min(aimInsetPx, b.w/4)
	hy := b.h/2 - math.Min(aimInsetPx, b.h/4)
	sx := math.Min(b.w*aimSpreadFrac, aimSpreadMaxPx) * spread
	sy := math.Min(b.h*aimSpreadFrac, aimSpreadMaxPx) * spread
	for range aimTries {
		dx, dy := rng.NormFloat64()*sx, rng.NormFloat64()*sy
		if math.Abs(dx) <= hx && math.Abs(dy) <= hy && math.Max(math.Abs(dx), math.Abs(dy)) >= aimMinOffPx {
			return cx + dx, cy + dy
		}
	}
	// The draws keep missing a box small for its spread: put one random axis
	// aimMinOffPx off the centre and the other anywhere up to that, inside the inset.
	dx, dy := aimMinOffPx, (rng.Float64()*2-1)*aimMinOffPx
	if rng.IntN(2) == 0 {
		dx = -dx
	}
	if rng.IntN(2) == 0 {
		dx, dy = dy, dx
	}
	return cx + clampF(dx, -hx, hx), cy + clampF(dy, -hy, hy)
}

// aimJS defines the helpers the aim probes share. hit resolves the element at a
// point through open shadow roots; up steps to the parent, out of a shadow root
// to its host; act is the nearest interactive element at or above e, or null.
// centred is the element whose box is centred within 1px on (cx,cy) - the hit
// there or one of its ancestors - or null when none is, or when the point is
// over a frame, whose inside a probe cannot see.
const aimJS = `var I='a,button,input,select,textarea,label,summary,[role=button],[role=link],[role=checkbox],` +
	`[role=radio],[role=switch],[role=menuitem],[role=tab],[role=option],[onclick],[tabindex]';` +
	`function hit(x,y){var e=document.elementFromPoint(x,y);` +
	`for(var d=0;e&&e.shadowRoot&&d<32;d++){var s=e.shadowRoot.elementFromPoint(x,y);if(!s||s===e)break;e=s;}return e;}` +
	`function up(e){return e.parentElement||(e.parentNode&&e.parentNode.host)||null;}` +
	`function act(e){for(;e;e=up(e))if(e.matches(I))return e;return null;}` +
	`function centred(cx,cy){for(var e=hit(cx,cy),d=0;e&&d<8;d++,e=up(e)){if(e.tagName==='IFRAME'||e.tagName==='FRAME')return null;` +
	`var r=e.getBoundingClientRect();if(Math.abs(r.left+r.width/2-cx)<=1&&Math.abs(r.top+r.height/2-cy)<=1)return e;}return null;}`

// aimExactJS selects what an off-centre press would change the outcome of: on
// a slider, a canvas or a media element the press point is itself the input,
// and a draggable is grabbed at that offset for the whole drag.
const aimExactJS = `'input[type=range],canvas,video,audio,[draggable=true]'`

// centredBoxExpr returns the box of the element centred on (cx,cy), or null -
// also when the centred element, or anything between it and the point, is one
// aimExactJS names.
func centredBoxExpr(cx, cy float64) string {
	return fmt.Sprintf(`(function(cx,cy){%s;var e=centred(cx,cy);if(!e)return null;`+
		`for(var n=hit(cx,cy);n;n=up(n)){if(n.matches(%s))return null;if(n===e)break;}`+
		`var r=e.getBoundingClientRect();return{left:r.left,top:r.top,width:r.width,height:r.height};})(%g,%g)`,
		aimJS, aimExactJS, cx, cy)
}

// aimHitExpr returns {i} for the first of pts that hits the element centred on
// (cx,cy), or a node inside it, under the same interactive element the centre
// hits (both may be none), i=-1 for none. A row's off-centre point must not land
// on a button nested in the row.
func aimHitExpr(cx, cy float64, pts [][2]float64) string {
	list := make([]string, len(pts))
	for i, p := range pts {
		list[i] = fmt.Sprintf("[%g,%g]", p[0], p[1])
	}
	return fmt.Sprintf(`(function(cx,cy,pts){%s;var e=centred(cx,cy);if(!e)return{i:-1};var a=act(hit(cx,cy));`+
		`for(var i=0;i<pts.length;i++){var h=hit(pts[i][0],pts[i][1]),n=h;while(n&&n!==e)n=up(n);`+
		`if(n&&act(h)===a)return{i:i};}return{i:-1};})(%g,%g,[%s])`,
		aimJS, cx, cy, strings.Join(list, ","))
}

// awaitStable is the fail-open settle gate. It waits until whatever element is
// under (cx,cy) stops moving before the caller presses, so a click never lands
// on a target still animating into place (e.g. an option in a dropdown that just
// opened). It samples the element's box twice; on motion it re-checks after a
// growing backoff up to gateMaxRetries, then presses anyway. ANY doubt - no
// element, a failed/slow round-trip, the connection closing - returns
// immediately, so a click is never blocked, only delayed until the layout rests.
//
// The gate never inspects WHAT is under the point (the proxy has no target
// selector); it only confirms the point has come to rest. Its final sample also
// carries the element's aria toggle attribute/value, which the post-click verify
// in mouseReleased uses to detect a click the widget silently swallowed.
func (h *humanizer) awaitStable(sid string, cx, cy float64) clickTarget {
	prev, ok := h.query(sid, probeExpr(cx, cy))
	if !ok || prev == nil {
		return clickTarget{} // fail-open: nothing to click or cannot inspect
	}
	first := asString(prev["desc"])
	settle := func(p map[string]any) clickTarget {
		t := targetOf(p)
		t.shifted = first != "" && t.desc != "" && first != t.desc
		return t
	}
	for attempt := 0; ; attempt++ {
		if !h.sleep(gateSampleGap) {
			return settle(prev)
		}
		cur, ok := h.query(sid, probeExpr(cx, cy))
		if !ok || cur == nil {
			return settle(prev)
		}
		if probeRectsMatch(prev, cur) || attempt >= gateMaxRetries {
			return settle(cur) // settled, or out of budget - press anyway
		}
		prev = cur
		if !h.sleep(gateBackoff(attempt)) {
			return settle(prev)
		}
	}
}

// verifyToggle is the fail-safe retry. When the pressed element advertised an
// aria toggle state (aria-expanded/-pressed/-checked) that a real click flips,
// it polls that state for up to togglePollBudget. If the state flips, or the
// point stops resolving to that toggle element (an overlay opened over it), the
// click registered - nothing to do. If the state never moves across the whole
// window, the humanized click was swallowed: re-issue ONE tight, deterministic
// click (no curve, minimal hold) at the same point. Because a click that worked
// changes the state, a working click never reaches the re-issue - only a
// swallowed one does, so this cannot double-toggle a widget that opened.
func (h *humanizer) verifyToggle(sid string, x, y, modifiers float64) {
	if h.pressToggleAttr == "" {
		return // element exposed no toggle state - nothing to verify
	}
	for waited := time.Duration(0); waited < togglePollBudget; waited += togglePollGap {
		if !h.sleep(togglePollGap) {
			return
		}
		res, ok := h.query(sid, togglePollExpr(x, y))
		if !ok || res == nil {
			return // fail-open: cannot confirm, do not risk a stray click
		}
		if present, _ := res["present"].(bool); !present {
			return // point no longer over the toggle element (overlay opened) - it took effect
		}
		if asString(res["attr"]) != h.pressToggleAttr || asString(res["val"]) != h.pressToggleVal {
			return // state flipped - the click registered
		}
	}
	h.emitTightClick(sid, x, y, modifiers)
}

// emitTightClick dispatches a single crisp down/up at (x,y) - no approach curve,
// a short hold - as injected commands the browser->client loop swallows. Used
// only by verifyToggle to recover a click a widget swallowed.
func (h *humanizer) emitTightClick(sid string, x, y, modifiers float64) {
	h.inject(sid, methodMouse, tightClickParams("mousePressed", x, y, 1, modifiers))
	h.sleep(jitterDur(h.rng, tightHoldMs, tightHoldSpread))
	h.inject(sid, methodMouse, tightClickParams("mouseReleased", x, y, 0, modifiers))
}

// tightClickParams builds a left-button press/release with the given held-button
// bitmask (1 while down, 0 on release) and clickCount 1.
func tightClickParams(typ string, x, y, buttons, modifiers float64) map[string]any {
	p := map[string]any{cdpType: typ, "x": x, "y": y, "button": "left", "clickCount": 1, "buttons": buttons}
	if modifiers != 0 {
		p["modifiers"] = modifiers
	}
	setButtonForce(p)
	return p
}

// toggleOf extracts the aria toggle attribute name and value a probe carried, or
// two empty strings when the element exposed none.
func targetOf(probe map[string]any) clickTarget {
	modal, _ := probe["modal"].(bool)
	return clickTarget{
		toggleAttr: asString(probe["tattr"]),
		toggleVal:  asString(probe["tval"]),
		desc:       asString(probe["desc"]),
		modal:      modal,
	}
}

// probeRectsMatch reports whether two probes put the element's box in the same
// place within a 1px tolerance - i.e. it has stopped moving.
func probeRectsMatch(a, b map[string]any) bool {
	return math.Abs(asFloat(a["x"])-asFloat(b["x"])) <= 1 &&
		math.Abs(asFloat(a["y"])-asFloat(b["y"])) <= 1 &&
		math.Abs(asFloat(a["w"])-asFloat(b["w"])) <= 1 &&
		math.Abs(asFloat(a["h"])-asFloat(b["h"])) <= 1
}

// callWithin sends one CDP command under an injected id and waits for its
// response, returning the raw frame. Unlike the fire-and-swallow injections, it
// registers a waiter so the browser->client loop hands the response back here.
// Bounded by the caller's timeout and the connection ctx; a miss returns
// ok=false so the caller falls back.
func (h *humanizer) callWithin(sid, method string, params map[string]any, timeout time.Duration) ([]byte, bool) {
	return h.callOn(h.ctx, h.cdpSend, sid, method, params, timeout)
}

// callOn is callWithin over the caller's own connection context and send, for a
// command that must still go out after the humanizer's own are cut off with the
// client (see openDialogs.dismiss). The response is matched and swallowed the same way.
func (h *humanizer) callOn(ctx context.Context, send func(websocket.MessageType, []byte) error, sid, method string, params map[string]any, timeout time.Duration) ([]byte, bool) {
	id := h.allocID()
	ch := make(chan []byte, 1)
	h.mu.Lock()
	h.waiters[id] = ch
	h.mu.Unlock()
	// Drop only the waiter here; do NOT releaseID. On timeout / ctx-cancel the id
	// stays pending so its (still in-flight) response is recognized and swallowed by
	// maybeSwallow instead of leaking to the driver with an id it never sent.
	// A CDP command always replies unless the connection dies, so this reconciles.
	defer func() {
		h.mu.Lock()
		delete(h.waiters, id)
		h.mu.Unlock()
	}()

	if err := send(websocket.MessageText, dispatchCmd(id, method, sid, params)); err != nil {
		h.releaseID(id) // the command never left; no response will ever reconcile it
		return nil, false
	}

	select {
	case <-ctx.Done():
		return nil, false
	case <-time.After(timeout):
		return nil, false
	case data := <-ch:
		return data, true
	}
}

// query evaluates expr against the page and returns the JSON object it produced.
// It runs in the session's ISOLATED world, not the page's main world: the settle
// gate and the post-click toggle poll fire up to ~17 evaluates per click, and a
// main-world evaluate is observable by the page - it can trap elementFromPoint or
// getBoundingClientRect and read the probe as automation. An isolated world sees
// the same DOM, so the probe expressions are unchanged. If the world cannot be
// built the probe still runs in the main world rather than dropping the gate
// (the aim does not: see aimAt).
func (h *humanizer) query(sid, expr string) (map[string]any, bool) {
	return h.queryWithin(sid, expr, queryTimeout)
}

// queryWithin is query under an explicit deadline, for a caller whose whole
// sequence is budgeted (see the secret fill, which must finish inside the
// driver's action timeout or get retried into the field twice).
func (h *humanizer) queryWithin(sid, expr string, timeout time.Duration) (map[string]any, bool) {
	val, ok, stale := h.evaluate(sid, expr, timeout)
	if !stale {
		return val, ok
	}
	// The isolated world went with the document the page just navigated away from.
	// evaluate has dropped it; rebuild and retry ONCE, so the first click after a
	// navigation still gets its settle gate and toggle capture instead of failing
	// open - navigate-then-click is exactly what those exist for.
	val, ok, _ = h.evaluate(sid, expr, timeout)
	return val, ok
}

// evaluate runs one probe in whatever world the session currently has, falling
// back to the page's main world when none can be built. stale reports that the
// evaluate failed because the session's cached isolated world no longer exists
// (and has now been dropped), which is the one failure worth retrying.
func (h *humanizer) evaluate(sid, expr string, timeout time.Duration) (map[string]any, bool, bool) {
	return h.evaluateIn(sid, expr, h.isolatedWorld(sid), timeout)
}

// evaluateIn runs one probe in an EXPLICIT world. The zero world is the page's
// main world, which only a caller that can live with a page-authored answer may
// ask for (see probe and aimAt, which cannot).
func (h *humanizer) evaluateIn(sid, expr string, w probeWorld, timeout time.Duration) (map[string]any, bool, bool) {
	params := map[string]any{cdpExpr: expr, cdpReturnByValue: true}
	if w.id != 0 {
		params[cdpExpr] = w.guard(expr)
		params["contextId"] = w.id
	}
	data, sent := h.callWithin(sid, "Runtime.evaluate", params, timeout)
	if !sent {
		return nil, false, false
	}

	var resp struct {
		Error  json.RawMessage `json:"error"`
		Result struct {
			Result struct {
				Value json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &resp) != nil {
		return nil, false, false
	}
	if len(resp.Error) == 0 {
		var val map[string]any
		if len(resp.Result.Result.Value) == 0 || json.Unmarshal(resp.Result.Result.Value, &val) != nil {
			return nil, false, false
		}
		if w.id == 0 || !asBool(val["stale"]) {
			return val, true, false
		}
	}
	// Only a probe that actually carried a contextId can have been rejected for
	// a stale one, or answered without the world's mark; without it the error is
	// a different class (detached target, dead session) and dropping the cache
	// would just buy two more round-trips on the next probe.
	if w.id == 0 {
		return nil, false, false
	}
	h.mu.Lock()
	delete(h.worlds, sid)
	h.mu.Unlock()
	return nil, false, true
}

// invalidateWorld drops a session's cached isolated world when its document is
// replaced. Without this the cache is only dropped on an evaluate ERROR, and a
// bfcached context stays valid across a navigation - so evaluate keeps
// succeeding against the document the page already left, silently degrading the
// settle gate and the toggle verify to no-ops for the rest of the connection.
func (h *humanizer) invalidateWorld(data []byte) {
	msg, ok := decodeCDP(data)
	if !ok {
		return
	}
	sid := asString(msg[cdpSessionID])
	params, _ := msg[cdpParams].(map[string]any)
	switch asString(msg[cdpMethod]) {
	case "Page.frameNavigated":
		frame, _ := params["frame"].(map[string]any)
		if frame == nil || asString(frame["parentId"]) != "" {
			return // a subframe navigation leaves the main world alone
		}
	case "Runtime.executionContextsCleared":
	case "Runtime.executionContextDestroyed":
		id, idOK := asInt(params["executionContextId"])
		if !idOK {
			return
		}
		h.mu.Lock()
		if cur, cached := h.worlds[sid]; cached && cur.id == id {
			delete(h.worlds, sid)
		}
		h.mu.Unlock()
		return
	default:
		return
	}
	h.mu.Lock()
	delete(h.worlds, sid)
	h.mu.Unlock()
}

// isolatedWorld returns the execution-context id of this session's private world,
// creating it on first use. The result is cached, INCLUDING a 0 "unavailable":
// a session that cannot host one (no Page domain, a target that is not a page)
// would otherwise pay two failed round-trips on every one of the ~17 probes a
// click fires. The cost of that choice is that such a session keeps probing the
// main world for the rest of the connection, so the downgrade is logged.
func (h *humanizer) isolatedWorld(sid string) probeWorld {
	return h.isolatedWorldWithin(sid, worldTimeout)
}

// isolatedWorldWithin is isolatedWorld under an explicit deadline, for a caller
// whose whole sequence is budgeted. The setup calls share it.
func (h *humanizer) isolatedWorldWithin(sid string, timeout time.Duration) probeWorld {
	h.mu.Lock()
	w, cached := h.worlds[sid]
	h.mu.Unlock()
	if cached {
		return w
	}

	w = h.createWorld(sid, timeout)
	if w.id == 0 {
		logWarn("humanize: no isolated world for session %q; probes fall back to the page's main world and clicks press the exact point", sid)
	}
	h.mu.Lock()
	h.worlds[sid] = w
	h.mu.Unlock()
	return w
}

// probeWorld is a session's isolated world for the probes. CDP reuses context
// ids across processes, so after a navigation the humanizer never saw, id can
// name another context - even the new page's main world. createWorld plants a
// random mark under a random key in the world, and guard checks it first.
type probeWorld struct {
	id        int64
	key, mark string
}

// guard makes expr answer {stale:true} without running in any context that
// does not hold the world's mark. A page never sees the mark, so whatever it
// hooks, it cannot pass the check.
func (w probeWorld) guard(expr string) string {
	return fmt.Sprintf(`globalThis[%q]!==%q?{stale:true}:%s`, w.key, w.mark, expr)
}

// createWorld builds the isolated world for a session and plants its mark,
// returning the zero world if any step fails (no Page domain, a detached
// target, a dead connection). The steps run in sequence within timeout.
func (h *humanizer) createWorld(sid string, timeout time.Duration) probeWorld {
	deadline := time.Now().Add(timeout)
	data, ok := h.callWithin(sid, "Page.getFrameTree", map[string]any{}, budgetFor(deadline, timeout))
	if !ok {
		return probeWorld{}
	}
	var tree struct {
		Result struct {
			FrameTree struct {
				Frame struct {
					ID string `json:"id"`
				} `json:"frame"`
			} `json:"frameTree"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &tree) != nil || tree.Result.FrameTree.Frame.ID == "" {
		return probeWorld{}
	}

	data, ok = h.callWithin(sid, "Page.createIsolatedWorld", map[string]any{
		"frameId":   tree.Result.FrameTree.Frame.ID,
		"worldName": isolatedWorldName,
	}, budgetFor(deadline, timeout))
	if !ok {
		return probeWorld{}
	}
	var world struct {
		Result struct {
			ExecutionContextID int64 `json:"executionContextId"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &world) != nil || world.Result.ExecutionContextID == 0 {
		return probeWorld{}
	}

	w := probeWorld{id: world.Result.ExecutionContextID, key: crand.Text(), mark: crand.Text()}
	data, ok = h.callWithin(sid, "Runtime.evaluate", map[string]any{
		cdpExpr:     fmt.Sprintf(`globalThis[%q]=%q`, w.key, w.mark),
		"contextId": w.id,
	}, budgetFor(deadline, timeout))
	var planted struct {
		Error json.RawMessage `json:"error"`
	}
	if !ok || json.Unmarshal(data, &planted) != nil || len(planted.Error) > 0 {
		return probeWorld{}
	}
	return w
}

// toggleAttrsJS is the ordered list of aria attributes a click flips, shared by
// the probe (captured at press) and the poll (re-checked after release). The
// value is read from the element at the point or its nearest ancestor that
// carries one, so a click on an inner label still finds the host's state.
const toggleAttrsJS = `['aria-expanded','aria-pressed','aria-checked']`

// probeExpr resolves the element at (cx,cy) and returns its box plus the aria
// toggle attribute/value it (or its nearest ancestor) exposes. The box drives the
// settle gate's stability check; the toggle fields seed the post-click verify.
// null when nothing is under the point.
func probeExpr(cx, cy float64) string {
	return fmt.Sprintf(`(function(cx,cy){var e=document.elementFromPoint(cx,cy);if(!e)return null;`+
		`var r=e.getBoundingClientRect();var a='',v='',n=%s,node=e;`+
		`while(node&&node.getAttribute){for(var i=0;i<n.length;i++){if(node.hasAttribute(n[i])){a=n[i];v=node.getAttribute(n[i]);break;}}`+
		`if(a)break;node=node.parentElement;}`+
		`var d=e.tagName.toLowerCase();if(e.id)d+='#'+e.id;`+
		`var k=(typeof e.className==='string'&&e.className.trim())?e.className.trim().split(/\s+/).slice(0,2).join('.'):'';`+
		`if(k)d+='.'+k;`+
		`var m=!!(e.closest&&e.closest('[role=dialog],[role=alertdialog],dialog[open],[aria-modal="true"]'));`+
		`return{x:r.left,y:r.top,w:r.width,h:r.height,tattr:a,tval:v,desc:d,modal:m};})(%g,%g)`, toggleAttrsJS, cx, cy)
}

// togglePollExpr re-reads the aria toggle state at (cx,cy) after a click. present
// is false when the point no longer resolves to a toggle-bearing element (an
// overlay opened over it) - which the verify treats as "the click took effect".
func togglePollExpr(cx, cy float64) string {
	return fmt.Sprintf(`(function(cx,cy){var e=document.elementFromPoint(cx,cy);if(!e)return{present:false};`+
		`var n=%s,node=e;while(node&&node.getAttribute){for(var i=0;i<n.length;i++){if(node.hasAttribute(n[i]))`+
		`return{present:true,attr:n[i],val:node.getAttribute(n[i])};}node=node.parentElement;}`+
		`return{present:false};})(%g,%g)`, toggleAttrsJS, cx, cy)
}

// forwardRewritten marshals a coordinate-rewritten Input command and sends it to
// the browser under the driver's ORIGINAL id, so the browser's real response
// flows back to the driver. Returns true (handled); false on a marshal failure so
// the caller forwards the untouched original.
func (h *humanizer) forwardRewritten(msg map[string]any) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	_ = h.cdpSend(websocket.MessageText, b)
	return true
}

func (h *humanizer) prePressDwell() time.Duration {
	return time.Duration(prePressMs * logNormal(h.rng, prePressSigma) * float64(time.Millisecond))
}

func (h *humanizer) clickHold() time.Duration {
	return time.Duration(clickHoldMs * logNormal(h.rng, clickHoldSigma) * float64(time.Millisecond))
}

// maybeSwallow reports whether data is a response to one of our injected Input
// commands, consuming it. It skips the JSON decode entirely in steady state (no
// injection in flight), so it adds ~nothing to the thousands of frames a session
// streams.
func (h *humanizer) maybeSwallow(data []byte) bool {
	if h.inFlight.Load() == 0 {
		return false
	}
	msg, ok := decodeCDP(data)
	if !ok {
		return false
	}
	id, ok := asInt(msg[cdpID])
	if !ok || id < humanizeIDBase {
		return false
	}
	h.mu.Lock()
	_, injected := h.pending[id]
	if injected {
		delete(h.pending, id)
	}
	w := h.waiters[id]
	h.mu.Unlock()
	if injected {
		h.inFlight.Add(-1)
	}
	// A query awaits this response: hand it over (buffered, never blocks) as well
	// as swallowing it, so the driver never sees the injected id.
	if w != nil {
		w <- data
	}
	return injected
}

func (h *humanizer) allocID() int64 {
	h.mu.Lock()
	id := h.nextID
	h.nextID++
	h.pending[id] = struct{}{}
	h.mu.Unlock()
	h.inFlight.Add(1)
	return id
}

func (h *humanizer) releaseID(id int64) {
	h.mu.Lock()
	_, ok := h.pending[id]
	if ok {
		delete(h.pending, id)
	}
	h.mu.Unlock()
	if ok {
		h.inFlight.Add(-1)
	}
}

// sleep waits d, returning false if the connection is torn down first.
func (h *humanizer) sleep(d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-h.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// dispatchCmd marshals one CDP command with the given id and session, shared by
// every injected command the proxy sends.
func dispatchCmd(id int64, method, sid string, params map[string]any) []byte {
	cmd := map[string]any{cdpID: id, cdpMethod: method, cdpParams: params}
	if sid != "" {
		cmd[cdpSessionID] = sid
	}
	b, _ := json.Marshal(cmd)
	return b
}

func moveCmd(id int64, sid string, x, y, buttons, modifiers float64) []byte {
	params := map[string]any{cdpType: "mouseMoved", "x": x, "y": y}
	if buttons != 0 {
		params["buttons"] = buttons
	}
	if modifiers != 0 {
		params["modifiers"] = modifiers
	}
	setButtonForce(params)
	return dispatchCmd(id, methodMouse, sid, params)
}

// setButtonForce gives a mouse event that leaves a button down a real mouse's
// pressure, unless the driver set its own. A release with nothing left held
// keeps CDP's default 0, which is what a page reads after a real release too.
func setButtonForce(p map[string]any) {
	if _, set := p["force"]; set {
		return
	}
	if asString(p[cdpType]) == "mousePressed" || asFloat(p["buttons"]) != 0 {
		p["force"] = mouseDownForce
	}
}

func wheelCmd(id int64, sid string, x, y, dx, dy, modifiers float64) []byte {
	params := map[string]any{cdpType: "mouseWheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy}
	if modifiers != 0 {
		params["modifiers"] = modifiers
	}
	return dispatchCmd(id, methodMouse, sid, params)
}

// clientID returns the client's own command id, to be echoed back verbatim in
// any reply.
//
// The id is deliberately NOT parsed. CDP ids are integers by spec, but a driver
// can send 7.0, 7e0, "7" or an oversized integer, and requiring an int64 made
// every one of those read as "no id at all" - which skipped the
// credential-field refusal and forwarded the literal. What Chrome would have
// done with such a frame is Chrome's business (a probe against a real browser
// has it resetting the connection on a float id rather than answering); the
// point is that cuttle now decides before the frame gets that far, and answers
// with the exact token the driver used so it can match its own pending command.
func clientID(msg map[string]any) (any, bool) {
	id, ok := msg[cdpID]
	return id, ok && id != nil
}

func okResponse(id any, sid string) []byte {
	resp := map[string]any{cdpID: id, cdpResult: map[string]any{}}
	if sid != "" {
		resp[cdpSessionID] = sid
	}
	b, _ := json.Marshal(resp)
	return b
}

// answerError answers one client command with a CDP error. Everything cuttle
// writes goes through the mask on its way out - these messages are built from
// names and lengths, never values, so this is the belt to that braces.
func (h *humanizer) answerError(id any, sid, message string) {
	_ = h.clientSend(websocket.MessageText, errResponse(id, sid, maskWith(h.secrets, message)))
}

// errResponse answers a client command with a CDP error under its own id, so a
// driver sees a clean failure rather than a success it cannot act on.
func errResponse(id any, sid, message string) []byte {
	resp := map[string]any{
		cdpID:   id,
		"error": map[string]any{"code": -32000, "message": message},
	}
	if sid != "" {
		resp[cdpSessionID] = sid
	}
	b, _ := json.Marshal(resp)
	return b
}

// qwertyNeighbors maps a lowercase letter to the keys physically adjacent on a
// QWERTY keyboard - the pool a realistic slip lands in.
var qwertyNeighbors = map[rune]string{
	'q': "wa", 'w': "qeas", 'e': "wrsd", 'r': "etdf", 't': "ryfg",
	'y': "tugh", 'u': "yijh", 'i': "uojk", 'o': "ipkl", 'p': "ol",
	'a': "qwsz", 's': "awedxz", 'd': "serfcx", 'f': "drtgvc", 'g': "ftyhbv",
	'h': "gyujnb", 'j': "huiknm", 'k': "jiolm", 'l': "kop",
	'z': "asx", 'x': "zsdc", 'c': "xdfv", 'v': "cfgb", 'b': "vghn",
	'n': "bhjm", 'm': "njk",
}

// isTypoable reports whether text is a single ASCII letter - the only chars we
// risk fumbling (digits/symbols/control keys are left exact).
func isTypoable(text string) bool {
	if len(text) != 1 {
		return false
	}
	c := text[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// adjacentKey returns a QWERTY neighbor of the given single letter, preserving
// case, or "" if it has none.
func adjacentKey(rng *rand.Rand, text string) string {
	r := rune(text[0])
	lower := r
	upper := false
	if r >= 'A' && r <= 'Z' {
		lower = r + ('a' - 'A')
		upper = true
	}
	pool := qwertyNeighbors[lower]
	if pool == "" {
		return ""
	}
	c := rune(pool[rng.IntN(len(pool))])
	if upper {
		c -= 'a' - 'A'
	}
	return string(c)
}

// asFloat reads a numeric CDP field. decodeCDP preserves numbers as json.Number
// (for id fidelity), so a plain float64 assertion would silently yield 0 - which
// would collapse every move to the origin.
func asFloat(v any) float64 {
	if n, ok := v.(json.Number); ok {
		f, _ := n.Float64()
		return f
	}
	f, _ := v.(float64)
	return f
}
