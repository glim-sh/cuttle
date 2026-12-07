package serve

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// clickHarness drives a real proxyCDPWebsocket against a scriptable fake browser
// and records every Input.dispatchMouseEvent the browser receives. Tests script
// the in-page queries the click path issues: probeFn answers the settle gate's
// probeExpr at press time ({x,y,w,h,tattr,tval}); pollFn answers verifyToggle's
// togglePollExpr after release ({present,attr,val}); boxFn answers aimAt's
// centredBoxExpr ({left,top,width,height}) and hitFn its aimHitExpr ({i}) for the
// candidate points pts. A nil response value makes query() fail open. call is the
// 0-indexed occurrence. frames, when set, replaces the driver's default
// press+release. The fake builds an isolated world unless noWorld is set; with
// unmarked, the first world's id comes to name a context without its mark.
type clickHarness struct {
	probeFn  func(call int) map[string]any
	pollFn   func(call int) map[string]any
	boxFn    func(call int) map[string]any
	hitFn    func(call int, pts [][2]float64) map[string]any
	frames   []string
	noWorld  bool
	unmarked bool

	mu           sync.Mutex
	mouse        []map[string]any
	probeCalls   int
	pollCalls    int
	boxCalls     int
	hitCalls     int
	mainAims     int // aim probes sent without a contextId, i.e. into the page's main world
	worldBuilds  int
	staleAnswers int // probes the unmarked world answered stale
	unguarded    int // probes sent into a world without the mark check
}

// harnessWorld is the execution context the fake browser hands out for the
// probes' first isolated world; each rebuild gets the next id.
const harnessWorld = 7.0

// guardJS is what every probe sent into a world carries: the mark check's
// answer when the context does not hold the mark.
const guardJS = "?{stale:true}:"

// isMarkPlant reports whether cmd is createWorld planting the world's mark: an
// evaluate in the world that, unlike every probe, carries no mark check.
func isMarkPlant(cmd map[string]any) bool {
	params, _ := cmd["params"].(map[string]any)
	expr, _ := params["expression"].(string)
	_, isolated := params["contextId"]
	return cmd["method"] == "Runtime.evaluate" && isolated &&
		strings.HasPrefix(expr, "globalThis[") && !strings.Contains(expr, guardJS)
}

// targetBox is the harness's default element: its centre is the driver's target
// (125,220), as Playwright's click() aims.
var targetBox = map[string]any{"left": 100.0, "top": 200.0, "width": 50.0, "height": 40.0}

func (h *clickHarness) probeResp(call int) map[string]any {
	if h.probeFn != nil {
		return h.probeFn(call)
	}
	// Default: a stable, non-toggle element - the gate settles on the first pair.
	return map[string]any{"x": 100.0, "y": 200.0, "w": 50.0, "h": 40.0, "tattr": "", "tval": ""}
}

func (h *clickHarness) pollResp(call int) map[string]any {
	if h.pollFn != nil {
		return h.pollFn(call)
	}
	return map[string]any{"present": false}
}

func (h *clickHarness) boxResp(call int) map[string]any {
	if h.boxFn != nil {
		return h.boxFn(call)
	}
	return targetBox
}

func (h *clickHarness) hitResp(call int, pts [][2]float64) map[string]any {
	if h.hitFn != nil {
		return h.hitFn(call, pts)
	}
	return map[string]any{"i": 0.0}
}

// aimPoints recovers the candidate points an aimHitExpr carries in its trailing
// (cx,cy,[[x,y],...]) arguments.
func aimPoints(t *testing.T, expr string) [][2]float64 {
	t.Helper()
	var args []json.RawMessage
	if err := json.Unmarshal([]byte("["+strings.TrimSuffix(expr[strings.LastIndex(expr, "})(")+3:], ")")+"]"), &args); err != nil || len(args) != 3 {
		t.Errorf("aimHitExpr arguments unparseable (%v): %s", err, expr)
		return nil
	}
	var pts [][2]float64
	if err := json.Unmarshal(args[2], &pts); err != nil {
		t.Errorf("aimHitExpr points unparseable: %v", err)
	}
	return pts
}

func (h *clickHarness) mouseOfType(typ string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, e := range h.mouse {
		if e["type"] == typ {
			out = append(out, e)
		}
	}
	return out
}

func (h *clickHarness) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.probeCalls, h.pollCalls
}

const (
	driverMove    = `{"id":3,"method":"Input.dispatchMouseEvent","params":{"type":"mouseMoved","x":125,"y":220,"buttons":0}}`
	driverPress   = `{"id":1,"method":"Input.dispatchMouseEvent","params":{"type":"mousePressed","x":125,"y":220,"button":"left","buttons":1,"clickCount":1}}`
	driverRelease = `{"id":2,"method":"Input.dispatchMouseEvent","params":{"type":"mouseReleased","x":125,"y":220,"button":"left","buttons":0,"clickCount":1}}`
)

// run wires a fake browser + the real proxy + a client, sends the driver's
// frames (press then release at the fixed target (125,220) by default), and
// blocks until the browser stops receiving frames for quietFor - so async
// post-release work (the toggle poll and any re-click) has completed before the
// caller inspects the recording.
func (h *clickHarness) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	activity := make(chan struct{}, 512)
	browser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		for {
			_, data, rerr := conn.Read(context.Background())
			if rerr != nil {
				return
			}
			var m map[string]any
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			result := map[string]any{}
			switch m["method"] {
			case "Runtime.evaluate":
				params, _ := m["params"].(map[string]any)
				expr, _ := params["expression"].(string)
				ctxID, isolated := params["contextId"]
				guarded := strings.Contains(expr, guardJS)
				plant := isMarkPlant(m)
				var val map[string]any
				h.mu.Lock()
				if isolated && !guarded && !plant {
					h.unguarded++
				}
				switch {
				case plant:
					h.mu.Unlock()
				case h.unmarked && guarded && ctxID == harnessWorld: // no mark here: the check answers
					h.staleAnswers++
					h.mu.Unlock()
					val = map[string]any{"stale": true}
				case strings.Contains(expr, "tattr"): // probeExpr (settle gate)
					call := h.probeCalls
					h.probeCalls++
					h.mu.Unlock()
					val = h.probeResp(call)
				case strings.Contains(expr, "width:r.width"): // centredBoxExpr (aim)
					call := h.boxCalls
					h.boxCalls++
					if !isolated {
						h.mainAims++
					}
					h.mu.Unlock()
					val = h.boxResp(call)
				case strings.Contains(expr, "pts"): // aimHitExpr (aim verify)
					call := h.hitCalls
					h.hitCalls++
					if !isolated {
						h.mainAims++
					}
					h.mu.Unlock()
					val = h.hitResp(call, aimPoints(t, expr))
				default: // togglePollExpr (post-click verify)
					call := h.pollCalls
					h.pollCalls++
					h.mu.Unlock()
					val = h.pollResp(call)
				}
				if val != nil {
					result = map[string]any{"result": map[string]any{"value": val}}
				}
			case "Page.getFrameTree":
				if !h.noWorld {
					result = map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "F1"}}}
				}
			case "Page.createIsolatedWorld":
				h.mu.Lock()
				result = map[string]any{"executionContextId": harnessWorld + float64(h.worldBuilds)}
				h.worldBuilds++
				h.mu.Unlock()
			case "Input.dispatchMouseEvent":
				if p, _ := m["params"].(map[string]any); p != nil {
					h.mu.Lock()
					h.mouse = append(h.mouse, p)
					h.mu.Unlock()
				}
			}
			ack, _ := json.Marshal(map[string]any{"id": m["id"], "result": result})
			_ = conn.Write(context.Background(), websocket.MessageText, ack)
			select {
			case activity <- struct{}{}:
			default:
			}
		}
	}))
	defer browser.Close()
	target := "ws" + strings.TrimPrefix(browser.URL, "http")

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientWS, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		proxyCDPWebsocket(context.Background(), clientWS, target, "test", cdpSessionOpts{humanize: true})
	}))
	defer proxy.Close()

	cl, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
	if err != nil {
		t.Fatalf("client dial: %v", err)
	}
	defer cl.Close(websocket.StatusNormalClosure, "")
	// Drain the driver-facing acks so the proxy's clientSend never blocks.
	go func() {
		for {
			if _, _, rerr := cl.Read(ctx); rerr != nil {
				return
			}
		}
	}()

	frames := h.frames
	if frames == nil {
		frames = []string{driverPress, driverRelease}
	}
	for _, f := range frames {
		if werr := cl.Write(ctx, websocket.MessageText, []byte(f)); werr != nil {
			t.Fatalf("client write: %v", werr)
		}
	}

	// Wait for quiescence: no browser frame for quietFor, bounded by a deadline.
	// quietFor exceeds every inter-frame gap the click path can produce (the
	// longest is the settle-gate backoff, well under 500ms).
	quietFor := 500 * time.Millisecond
	deadline := time.After(8 * time.Second)
	timer := time.NewTimer(quietFor)
	defer timer.Stop()
	for {
		select {
		case <-activity:
			if !timer.Stop() {
				<-timer.C
			}
			timer.Reset(quietFor)
		case <-timer.C:
			return
		case <-deadline:
			return
		}
	}
}

// assertOffCentre fails unless the press at (x,y) lies inside targetBox, the
// aim's inset off its edges, and more than 1px from its centre, where a
// detector flags the click.
func assertOffCentre(t *testing.T, x, y float64) {
	t.Helper()
	left, top := targetBox["left"].(float64), targetBox["top"].(float64)
	w, h := targetBox["width"].(float64), targetBox["height"].(float64)
	ix, iy := math.Min(aimInsetPx, w/4), math.Min(aimInsetPx, h/4)
	if x < left+ix || x > left+w-ix || y < top+iy || y > top+h-iy {
		t.Fatalf("press at (%v,%v), outside the target box %v less its %vx%v inset", x, y, targetBox, ix, iy)
	}
	if math.Abs(x-(left+w/2)) <= 1 && math.Abs(y-(top+h/2)) <= 1 {
		t.Fatalf("press at (%v,%v), within 1px of the target's centre", x, y)
	}
}

// TestHumanizePressesOffCentre: a press aimed at an element's exact centre lands
// at a verified point inside the element instead, its release at the same point,
// and the settle gate runs its in-page stability query before the button goes down.
func TestHumanizePressesOffCentre(t *testing.T) {
	h := &clickHarness{}
	h.run(t)

	if probes, _ := h.counts(); probes == 0 {
		t.Fatal("no probeExpr issued - settle gate never ran")
	}
	presses := h.mouseOfType("mousePressed")
	if len(presses) != 1 {
		t.Fatalf("browser received %d presses, want exactly 1 (no spurious re-click)", len(presses))
	}
	px, _ := presses[0]["x"].(float64)
	py, _ := presses[0]["y"].(float64)
	assertOffCentre(t, px, py)
	if presses[0]["clickCount"].(float64) != 1 || presses[0]["button"] != "left" {
		t.Fatalf("press lost button/clickCount: %v", presses[0])
	}
	releases := h.mouseOfType("mouseReleased")
	if len(releases) != 1 || releases[0]["x"] != px || releases[0]["y"] != py {
		t.Fatalf("release %v, want one at the press point (%v,%v)", releases, px, py)
	}
	// The approach a lone press gets happens before the button goes down.
	for _, m := range h.mouseOfType("mouseMoved") {
		if _, held := m["buttons"]; held {
			t.Fatalf("approach move carried buttons before the press: %v", m)
		}
	}
}

// TestHumanizeMoveThenPressKeepsAim: Playwright's click() is a move to the centre,
// then a press there. The move goes to the off-centre aim and the press lands
// exactly where it ended, with no second move between them: blur-sensitive
// widgets read that stray motion as a mouse-leave.
func TestHumanizeMoveThenPressKeepsAim(t *testing.T) {
	h := &clickHarness{frames: []string{driverMove, driverPress, driverRelease}}
	h.run(t)

	h.mu.Lock()
	mouse := slices.Clone(h.mouse)
	h.mu.Unlock()
	pressAt := slices.IndexFunc(mouse, func(m map[string]any) bool { return m["type"] == "mousePressed" })
	if pressAt < 1 || mouse[pressAt-1]["type"] != "mouseMoved" {
		t.Fatalf("press not preceded by the approach: %v", mouse)
	}
	last, press := mouse[pressAt-1], mouse[pressAt]
	if last["x"] != press["x"] || last["y"] != press["y"] {
		t.Fatalf("press at (%v,%v) but the approach ended at (%v,%v)", press["x"], press["y"], last["x"], last["y"])
	}
	assertOffCentre(t, press["x"].(float64), press["y"].(float64))
	h.mu.Lock()
	aims := h.boxCalls
	h.mu.Unlock()
	if aims != 1 {
		t.Fatalf("aimed %d times, want once (the press reuses the move's aim)", aims)
	}
}

// TestHumanizeKeepsNonCentrePointsExact: a point that is no element's centre is
// already not a centre click, and may be one the driver means exactly.
func TestHumanizeKeepsNonCentrePointsExact(t *testing.T) {
	h := &clickHarness{boxFn: func(int) map[string]any { return nil }}
	h.run(t)

	presses := h.mouseOfType("mousePressed")
	if len(presses) != 1 || presses[0]["x"] != 125.0 || presses[0]["y"] != 220.0 {
		t.Fatalf("presses %v, want one at the driver's exact (125,220)", presses)
	}
}

// TestHumanizeAimFallsBackWhenCovered: when no off-centre draw still hits the
// element (something covers it), the press stays at the driver's point.
func TestHumanizeAimFallsBackWhenCovered(t *testing.T) {
	h := &clickHarness{hitFn: func(int, [][2]float64) map[string]any { return map[string]any{"i": -1.0} }}
	h.run(t)

	presses := h.mouseOfType("mousePressed")
	if len(presses) != 1 || presses[0]["x"] != 125.0 || presses[0]["y"] != 220.0 {
		t.Fatalf("presses %v, want one at the driver's exact (125,220)", presses)
	}
}

// TestHumanizeDragIsExactAndPressured: a move with a button held is a drag, sent
// to the driver's exact point with a held mouse's 0.5 pressure; the press carries
// 0.5 too and a release with nothing left held carries none (CDP's default 0).
func TestHumanizeDragIsExactAndPressured(t *testing.T) {
	drag := `{"id":4,"method":"Input.dispatchMouseEvent","params":{"type":"mouseMoved","x":300,"y":260,"buttons":1}}`
	drop := `{"id":5,"method":"Input.dispatchMouseEvent","params":{"type":"mouseReleased","x":300,"y":260,"button":"left","buttons":0,"clickCount":1}}`
	h := &clickHarness{frames: []string{driverMove, driverPress, drag, drop}}
	h.run(t)

	moves := h.mouseOfType("mouseMoved")
	end := moves[len(moves)-1]
	if end["x"] != 300.0 || end["y"] != 260.0 {
		t.Fatalf("drag ended at (%v,%v), want the driver's exact (300,260)", end["x"], end["y"])
	}
	for _, m := range moves {
		_, held := m["buttons"]
		if force, _ := m["force"].(float64); held != (force == mouseDownForce) {
			t.Fatalf("move %v: force must be %v exactly while a button is held", m, mouseDownForce)
		}
	}
	if p := h.mouseOfType("mousePressed"); p[0]["force"] != mouseDownForce {
		t.Fatalf("press force %v, want %v", p[0]["force"], mouseDownForce)
	}
	if r := h.mouseOfType("mouseReleased"); r[0]["force"] != nil {
		t.Fatalf("release force %v, want none", r[0]["force"])
	}
}

// TestHumanizeHeldMoveBackReturnsToPress: a held move away from an aimed press
// and back to its driver point ends where the press landed, so the release
// there comes up at a point the pointer really reached.
func TestHumanizeHeldMoveBackReturnsToPress(t *testing.T) {
	away := `{"id":4,"method":"Input.dispatchMouseEvent","params":{"type":"mouseMoved","x":300,"y":260,"buttons":1}}`
	back := `{"id":5,"method":"Input.dispatchMouseEvent","params":{"type":"mouseMoved","x":125,"y":220,"buttons":1}}`
	h := &clickHarness{frames: []string{driverPress, away, back, driverRelease}}
	h.run(t)

	px, py := h.pressAt(t)
	assertOffCentre(t, px, py)
	moves := h.mouseOfType("mouseMoved")
	if end := moves[len(moves)-1]; end["x"] != px || end["y"] != py {
		t.Fatalf("held move back ended at (%v,%v), want the press point (%v,%v)", end["x"], end["y"], px, py)
	}
	releases := h.mouseOfType("mouseReleased")
	if len(releases) != 1 || releases[0]["x"] != px || releases[0]["y"] != py {
		t.Fatalf("release %v, want one at the press point (%v,%v)", releases, px, py)
	}
}

// TestHumanizeSettleGateRetriesWhileMoving: while the target's box keeps moving
// the gate re-samples (backoff) instead of pressing immediately, then presses
// once the box comes to rest.
func TestHumanizeSettleGateRetriesWhileMoving(t *testing.T) {
	h := &clickHarness{
		// x drifts for the first samples, then holds at 110 from call 2 on, so the
		// gate sees motion on the first pairs and stability only after retrying.
		probeFn: func(call int) map[string]any {
			shift := min(call, 2)
			return map[string]any{
				"x": 100.0 + float64(shift)*5, "y": 200.0, "w": 50.0, "h": 40.0,
				"tattr": "", "tval": "",
			}
		},
	}
	h.run(t)

	if probes, _ := h.counts(); probes < 3 {
		t.Fatalf("settle gate issued %d probes, want >=3 (it must re-sample a moving target)", probes)
	}
	if n := len(h.mouseOfType("mousePressed")); n != 1 {
		t.Fatalf("browser received %d presses, want 1 (press once the target settles)", n)
	}
}

// TestHumanizeToggleReclickWhenSwallowed: a widget whose aria-expanded never
// flips after the click (the humanized click was swallowed) gets exactly one
// tight deterministic re-click.
func TestHumanizeToggleReclickWhenSwallowed(t *testing.T) {
	h := &clickHarness{
		probeFn: func(int) map[string]any {
			return map[string]any{"x": 100.0, "y": 200.0, "w": 50.0, "h": 40.0, "tattr": "aria-expanded", "tval": "false"}
		},
		pollFn: func(int) map[string]any { // state never changes -> swallowed click
			return map[string]any{"present": true, "attr": "aria-expanded", "val": "false"}
		},
	}
	h.run(t)

	if _, polls := h.counts(); polls == 0 {
		t.Fatal("verifyToggle never polled a toggle element")
	}
	if n := len(h.mouseOfType("mousePressed")); n != 2 {
		t.Fatalf("browser received %d presses, want 2 (driver click + one re-click)", n)
	}
	if n := len(h.mouseOfType("mouseReleased")); n != 2 {
		t.Fatalf("browser received %d releases, want 2 (driver click + one re-click)", n)
	}
}

// TestHumanizeNoReclickWhenToggleFlips: when aria-expanded flips after the click,
// the click registered - no re-click is issued.
func TestHumanizeNoReclickWhenToggleFlips(t *testing.T) {
	h := &clickHarness{
		probeFn: func(int) map[string]any {
			return map[string]any{"x": 100.0, "y": 200.0, "w": 50.0, "h": 40.0, "tattr": "aria-expanded", "tval": "false"}
		},
		pollFn: func(int) map[string]any { // flipped on the first poll
			return map[string]any{"present": true, "attr": "aria-expanded", "val": "true"}
		},
	}
	h.run(t)

	if n := len(h.mouseOfType("mousePressed")); n != 1 {
		t.Fatalf("browser received %d presses, want 1 (a click that flipped the state is not retried)", n)
	}
}

// TestHumanizeNoReclickWhenOverlayOpens: when the click point stops resolving to
// the toggle element (an overlay opened over it), the click took effect - no
// re-click.
func TestHumanizeNoReclickWhenOverlayOpens(t *testing.T) {
	h := &clickHarness{
		probeFn: func(int) map[string]any {
			return map[string]any{"x": 100.0, "y": 200.0, "w": 50.0, "h": 40.0, "tattr": "aria-expanded", "tval": "false"}
		},
		pollFn: func(int) map[string]any { return map[string]any{"present": false} }, // overlay now covers the point
	}
	h.run(t)

	if n := len(h.mouseOfType("mousePressed")); n != 1 {
		t.Fatalf("browser received %d presses, want 1 (overlay over the point means the click landed)", n)
	}
}

// pressAt returns the one press the browser received, failing on any other count.
func (h *clickHarness) pressAt(t *testing.T) (float64, float64) {
	t.Helper()
	presses := h.mouseOfType("mousePressed")
	if len(presses) != 1 {
		t.Fatalf("browser received %d presses, want 1", len(presses))
	}
	px, _ := presses[0]["x"].(float64)
	py, _ := presses[0]["y"].(float64)
	return px, py
}

// TestHumanizeAimNeedsIsolatedWorld: a session with no isolated world sends no
// aim probe into the page's main world, where the page could steer the press,
// and presses the driver's exact point. A session with one aims there only.
func TestHumanizeAimNeedsIsolatedWorld(t *testing.T) {
	h := &clickHarness{noWorld: true, frames: []string{driverMove, driverPress, driverRelease}}
	h.run(t)
	if px, py := h.pressAt(t); px != 125 || py != 220 {
		t.Fatalf("press at (%v,%v), want the driver's exact (125,220)", px, py)
	}
	h.mu.Lock()
	aims := h.boxCalls + h.hitCalls
	h.mu.Unlock()
	if aims != 0 {
		t.Fatalf("%d aim probes sent with no isolated world, want none", aims)
	}

	h = &clickHarness{frames: []string{driverMove, driverPress, driverRelease}}
	h.run(t)
	h.mu.Lock()
	main := h.mainAims
	h.mu.Unlock()
	if main != 0 {
		t.Fatalf("%d aim probes went to the page's main world, want none", main)
	}
}

// TestHumanizeDropsWorldWithoutMark: the cached world's id comes to name a
// context without the world's mark, as a page's main world can after a
// cross-process navigation the humanizer never saw. Every probe there answers
// stale instead of running, so the move aimed there goes to the driver's exact
// point and the world is dropped; the press then aims in a rebuilt one.
func TestHumanizeDropsWorldWithoutMark(t *testing.T) {
	h := &clickHarness{unmarked: true, frames: []string{driverMove, driverPress, driverRelease}}
	h.run(t)

	px, py := h.pressAt(t)
	assertOffCentre(t, px, py)
	h.mu.Lock()
	mouse := slices.Clone(h.mouse)
	builds, stale, unguarded := h.worldBuilds, h.staleAnswers, h.unguarded
	h.mu.Unlock()
	if stale == 0 || unguarded != 0 {
		t.Fatalf("%d probes answered stale and %d ran unchecked, want some and none", stale, unguarded)
	}
	if builds != 2 {
		t.Fatalf("world built %d times, want 2: dropped on the stale answer, then rebuilt", builds)
	}
	pressAt := slices.IndexFunc(mouse, func(m map[string]any) bool { return m["type"] == "mousePressed" })
	if !slices.ContainsFunc(mouse[:pressAt], func(m map[string]any) bool { return m["x"] == 125.0 && m["y"] == 220.0 }) {
		t.Fatalf("the move never reached the driver's exact (125,220): %v", mouse[:pressAt])
	}
}

// TestHumanizeAimRejectsUncentredBox: a box whose centre is not the driver's
// point is not the target, so the press stays exact rather than aimed around it.
func TestHumanizeAimRejectsUncentredBox(t *testing.T) {
	h := &clickHarness{boxFn: func(int) map[string]any {
		return map[string]any{"left": 100.0, "top": 200.0, "width": 60.0, "height": 40.0} // centre (130,220)
	}}
	h.run(t)
	if px, py := h.pressAt(t); px != 125 || py != 220 {
		t.Fatalf("press at (%v,%v), want the driver's exact (125,220)", px, py)
	}
}

// TestHumanizeAimKeepsAimWhenRecheckUnanswered: the press re-checks the move's
// aim; a re-check that gets no answer keeps it instead of falling back to the
// exact point, which would fire a micro-move off the aim before the press.
func TestHumanizeAimKeepsAimWhenRecheckUnanswered(t *testing.T) {
	h := &clickHarness{
		frames: []string{driverMove, driverPress, driverRelease},
		hitFn: func(call int, _ [][2]float64) map[string]any {
			if call == 0 {
				return map[string]any{"i": 0.0}
			}
			return nil
		},
	}
	h.run(t)

	h.mu.Lock()
	mouse := slices.Clone(h.mouse)
	boxes := h.boxCalls
	h.mu.Unlock()
	pressAt := slices.IndexFunc(mouse, func(m map[string]any) bool { return m["type"] == "mousePressed" })
	if pressAt < 1 {
		t.Fatalf("no approached press: %v", mouse)
	}
	last, press := mouse[pressAt-1], mouse[pressAt]
	if last["x"] != press["x"] || last["y"] != press["y"] {
		t.Fatalf("press at (%v,%v) but the approach ended at (%v,%v)", press["x"], press["y"], last["x"], last["y"])
	}
	assertOffCentre(t, press["x"].(float64), press["y"].(float64))
	if boxes != 1 {
		t.Fatalf("aimed %d times, want once (an unanswered re-check keeps the aim)", boxes)
	}
}

// TestHumanizeAimAvoidsNestedControl: the target is a list row centred on the
// driver's point with a "Remove" button nested in it. The page answers like
// aimHitExpr does when the wide draw lands on the button - a different
// interactive element than the centre - and the press takes the tight draw.
func TestHumanizeAimAvoidsNestedControl(t *testing.T) {
	var tight atomic.Pointer[[2]float64]
	h := &clickHarness{
		boxFn: func(int) map[string]any {
			return map[string]any{"left": 0.0, "top": 200.0, "width": 250.0, "height": 40.0}
		},
		hitFn: func(_ int, pts [][2]float64) map[string]any {
			tight.Store(&pts[1])
			return map[string]any{"i": 1.0}
		},
	}
	h.run(t)
	want := tight.Load()
	if want == nil {
		t.Fatal("the press offered no aim draws")
	}
	if px, py := h.pressAt(t); px != want[0] || py != want[1] {
		t.Fatalf("press at (%v,%v), want the tight draw %v", px, py, *want)
	}
}
