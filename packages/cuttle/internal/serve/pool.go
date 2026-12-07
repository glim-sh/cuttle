package serve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/glim-sh/cuttle/internal/atomicfile"
	"github.com/glim-sh/cuttle/internal/fingerprint"
)

// launchError carries an HTTP status for a get-or-launch failure so handlers can
// translate it into a CDP-style JSON error before any WebSocket upgrade.
type launchError struct {
	status int
	msg    string
}

func (e *launchError) Error() string { return e.msg }

// processHandle abstracts a spawned Chrome so the pool can be tested without a
// real browser.
type processHandle interface {
	running() bool
	signalTerm() error
	kill() error
	wait(timeout time.Duration) bool
	waitExit() <-chan struct{}
	pid() int
}

// launcher is the injectable seam that allocates a CDP port, starts the process,
// and waits for its CDP endpoint to answer. The default wires os/exec + a real
// port probe; tests substitute a fake CDP server.
type launcher struct {
	allocPort func() (int, error)
	start     func(binary string, args []string) (processHandle, error)
	waitReady func(ctx context.Context, port int) bool
}

type chromeInstance struct {
	seed        string
	process     processHandle
	cdpPort     int
	userDataDir string
	timezone    string
	locale      string
	proxy       string

	// keepAlive is the tab that keeps this Chrome alive: the last page a driver
	// is allowed to close (see keepalive.go). It MOVES - when a driver closes it,
	// the proxy opens a replacement first and points this at the new tab - so it
	// is read and written under its own mutex, never captured by value.
	keepAliveMu sync.Mutex
	keepAlive   string

	dialogs *dialogWatch

	passwords passwordMemo
}

// keepAliveID returns the tab currently holding this browser open.
func (c *chromeInstance) keepAliveID() string {
	c.keepAliveMu.Lock()
	defer c.keepAliveMu.Unlock()
	return c.keepAlive
}

// replaceKeepAlive opens a fresh about:blank and makes it the tab that holds the
// browser open, so the previous one can really be closed. It reports whether the
// swap happened; false means the caller must keep refusing the close, since
// letting it through could take the last page - and the browser - down.
//
// Serialized per instance: two drivers closing the same tab at once would
// otherwise each open a replacement, leaving a stray blank tab in the viewer.
func (c *chromeInstance) replaceKeepAlive(ctx context.Context, current string) bool {
	c.keepAliveMu.Lock()
	defer c.keepAliveMu.Unlock()
	if c.keepAlive != current {
		return true // another client already swapped it; this close is free to go
	}
	ctx, cancel := context.WithTimeout(ctx, keepAliveTimeout)
	defer cancel()
	next := createPage(ctx, c.cdpPort)
	if next == "" {
		return false
	}
	c.keepAlive = next
	return true
}

type chromePool struct {
	handover        handoverState
	mode            serveMode
	binary          string
	globalArgs      []string
	headless        bool
	dataDir         string
	defaultSeed     string
	defaultLocale   string
	defaultTimezone string
	defaultProxy    string
	idleTimeout     time.Duration
	screen          string // operator-pinned screen, "" = per seed (see fingerprint.ScreenArgs)
	keepProfile     bool
	ephemeral       bool
	launch          launcher
	geo             fingerprint.GeoResolver
	store           *stateStore
	secrets         *secretStore
	leases          *leaseTable
	state           stateOps
	boundSeeds      atomic.Pointer[map[string]bool]
	busyCheck       atomic.Pointer[func(string) bool]
	afterLaunch     func(seedKey string)

	allowOnionSelfSigned bool

	// blockThirdPartyCookies is written into every seed's profile; see
	// seedProfileDefaults.
	blockThirdPartyCookies bool

	// baseCtx bounds a launch's readiness wait to the daemon's lifetime, NOT the
	// triggering HTTP request. A readiness poll that disconnects (e.g. the CLI's
	// short-timeout `up` poll while a cold Chrome is still binding CDP under
	// emulation) must never cancel the launch and kill the browser mid-startup.
	baseCtx context.Context //nolint:containedctx // launch lifetime, not request scope

	mu      sync.Mutex
	closing bool // set at shutdown; stops the default seed from self-relaunching
	metrics *poolMetrics

	// probeMu guards lockProbe, the single outstanding "can p.mu be taken?"
	// goroutine every /healthz caller shares (see lockResponsive).
	probeMu      sync.Mutex
	lockProbe    chan struct{}
	processes    map[string]*chromeInstance
	seedLocks    map[string]*sync.Mutex
	conns        map[string]int
	idleTimers   map[string]*time.Timer
	launchFails  map[string]int         // consecutive failed launches per seed
	launchRetry  map[string]time.Time   // earliest next launch attempt per seed
	captureLocks map[string]*sync.Mutex // per-seed state-capture lock

	// launchSlots bounds how many Chromes cold-start at once (see spawn).
	launchSlots chan struct{}

	// directGeo caches the direct-egress geo for no-proxy seeds so their
	// timezone matches the real IP instead of clark's UTC default. Expires at
	// directGeoUntil so a host that changes network (VPN) is re-resolved;
	// guarded by directGeoMu.
	directGeoMu    sync.Mutex
	directGeoUntil time.Time
	directGeoTZ    string
	directGeoLoc   string
	directGeoIP    string
	// directGeoIPOnly marks an entry resolved without the geo DB (see
	// directEgressGeo).
	directGeoIPOnly bool
}

func newChromePool(cfg serveConfig, binary string, globalArgs []string, l launcher, geo fingerprint.GeoResolver) *chromePool {
	p := &chromePool{
		mode:            cfg.mode,
		binary:          binary,
		globalArgs:      globalArgs,
		headless:        cfg.headless,
		dataDir:         cfg.dataDir,
		defaultSeed:     cfg.defaultSeed,
		defaultLocale:   cfg.defaultLocale,
		defaultTimezone: cfg.defaultTimezone,
		defaultProxy:    cfg.proxy,
		idleTimeout:     cfg.idleTimeout,
		screen:          cfg.screen,
		keepProfile:     cfg.keepProfile,
		ephemeral:       cfg.ephemeral,
		launch:          l,
		geo:             geo,
		store:           newStateStore(cfg.dataDir),
		secrets:         newSecretStore(),
		leases:          newLeaseTable(),
		state:           defaultStateOps(),
		baseCtx:         context.Background(),
		processes:       map[string]*chromeInstance{},
		seedLocks:       map[string]*sync.Mutex{},
		conns:           map[string]int{},
		idleTimers:      map[string]*time.Timer{},
		launchFails:     map[string]int{},
		launchRetry:     map[string]time.Time{},
		captureLocks:    map[string]*sync.Mutex{},
		launchSlots:     make(chan struct{}, max(2, runtime.GOMAXPROCS(0))),

		allowOnionSelfSigned:   cfg.allowOnionSelfSigned,
		blockThirdPartyCookies: cfg.blockThirdPartyCookies,
	}
	p.metrics = newPoolMetrics(p)
	// Publish the store to the log masker: the daemon's logger predates any pool,
	// and a secret in a log line on a durable profile outlives the container.
	logMaskStore.Store(p.secrets)
	return p
}

// SetBoundSeeds publishes a copy so principal reloads never mutate readers' maps.
func (p *chromePool) SetBoundSeeds(names map[string]bool) {
	bound := make(map[string]bool, len(names))
	for name, enabled := range names {
		if enabled && name != mainSeedName && validBoundSeed(name) {
			bound[name] = true
		}
	}
	p.boundSeeds.Store(&bound)
}

func (p *chromePool) isBound(seedKey string) bool {
	bound := p.boundSeeds.Load()
	return bound != nil && (*bound)[seedKey]
}

func (p *chromePool) SetBusyCheck(busy func(seedKey string) bool) {
	p.busyCheck.Store(&busy)
}

// runningInstance returns the seed's live Chrome, or nil when the seed is not
// running. It is the state API's gate for a live extract/inject vs the snapshot.
func (p *chromePool) runningInstance(seedKey string) *chromeInstance {
	p.mu.Lock()
	defer p.mu.Unlock()
	if inst := p.processes[seedKey]; inst != nil && inst.process.running() {
		return inst
	}
	return nil
}

// lockSeed takes the seed's launch lock and returns it held. idleReap retires
// the lock once the seed is torn down, so a caller that queued on a retired lock
// retries on the current one: holders of two different locks could both launch.
func (p *chromePool) lockSeed(key string) *sync.Mutex {
	for {
		p.mu.Lock()
		l := p.seedLocks[key]
		if l == nil {
			l = &sync.Mutex{}
			p.seedLocks[key] = l
		}
		p.mu.Unlock()
		l.Lock()
		p.mu.Lock()
		current := p.seedLocks[key] == l
		p.mu.Unlock()
		if current {
			return l
		}
		l.Unlock()
	}
}

// connect increments a seed's connection refcount and cancels any pending idle
// reap. It reports whether this is the seed's only client.
func (p *chromePool) connect(seedKey string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancelIdleLocked(seedKey)
	p.conns[seedKey]++
	p.metrics.attaches.Inc()
	return p.conns[seedKey] == 1
}

// disconnect decrements a seed's refcount and, when the last client detaches,
// schedules an idle reap and captures the seed's auth state. The capture fires on
// every last-disconnect (not only when idle-reap is enabled) so a login is
// snapshotted the moment an agent detaches, even for a warm seed that stays up.
func (p *chromePool) disconnect(seedKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.conns[seedKey]--
	if p.conns[seedKey] <= 0 {
		delete(p.conns, seedKey)
		p.scheduleIdleLocked(seedKey)
		if inst := p.processes[seedKey]; inst != nil && p.supervised(seedKey) {
			go p.captureSupervised(seedKey, inst)
		}
	}
}

func (p *chromePool) cancelIdleLocked(seedKey string) {
	if t := p.idleTimers[seedKey]; t != nil {
		t.Stop()
		delete(p.idleTimers, seedKey)
	}
}

// scheduleIdleLocked arms an idle reap. Reaping runs only when a positive idle
// timeout is configured (the --idle-timeout flag / CUTTLE_IDLE_TIMEOUT env);
// otherwise idleTimeout <= 0 and a seed's browser is never reaped.
func (p *chromePool) scheduleIdleLocked(seedKey string) {
	if p.idleTimeout <= 0 || (p.mode == modeSession && seedKey == reservedSeed) {
		return
	}
	if _, ok := p.processes[seedKey]; !ok {
		return
	}
	p.cancelIdleLocked(seedKey)
	var t *time.Timer
	t = time.AfterFunc(p.idleTimeout, func() { p.idleReap(seedKey, &t) })
	p.idleTimers[seedKey] = t
}

// idleReap tears down an idle seed on behalf of the timer *armed points at, read
// under p.mu because scheduleIdleLocked writes it there after AfterFunc returns.
func (p *chromePool) idleReap(seedKey string, armed **time.Timer) {
	// Held until the profile dir is gone: a relaunch reuses the seed's stable
	// profile path, so one run alongside this teardown would have its live dir
	// deleted.
	defer p.lockSeed(seedKey).Unlock()

	p.mu.Lock()
	// A timer that fired while a launch held the seed lock is stale by now: the
	// launch re-armed or cancelled it and may have handed this browser, or a fresh
	// one, to a client that has not connected yet.
	if p.idleTimers[seedKey] != *armed || p.conns[seedKey] > 0 {
		p.mu.Unlock()
		return
	}
	inst := p.processes[seedKey]
	if inst == nil {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	_, leased := p.leases.status(seedKey)
	busy := p.busyCheck.Load()
	pinned := leased || (busy != nil && *busy != nil && (*busy)(seedKey))
	p.mu.Lock()
	if p.idleTimers[seedKey] != *armed || p.conns[seedKey] > 0 || p.closing {
		p.mu.Unlock()
		return
	}
	p.leases.mu.Lock()
	pinned = pinned || p.leases.held[seedKey].live(p.leases.now())
	if pinned {
		p.leases.mu.Unlock()
		p.scheduleIdleLocked(seedKey)
		p.mu.Unlock()
		return
	}
	delete(p.processes, seedKey)
	delete(p.idleTimers, seedKey)
	delete(p.conns, seedKey)
	p.leases.mu.Unlock()
	supervise := p.supervised(seedKey)
	p.mu.Unlock()

	// Capture the seed's auth state while Chrome is still alive, waiting for any
	// in-flight capture to finish first: terminate wipes an ephemeral profile dir,
	// so the snapshot is the only survivor of a fresh login.
	logInfo("cleaning up idle Chrome process (seed=%s)", seedKey)
	p.metrics.exits.WithLabelValues(causeIdleReap).Inc()
	ctx, cancel := context.WithTimeout(context.Background(), captureTimeout)
	defer cancel()
	p.captureAndTerminate(ctx, seedKey, inst, supervise)

	// Drop the capture and launch locks now the seed is fully torn down, so a farm
	// churning distinct seeds does not leak two mutexes per reaped seed. Safe after
	// captureAndTerminate: the process is gone, so a late captureSupervised
	// returns early on !running() before it would recreate the entry.
	// Secrets go first: a launch may take the seed's fresh lock the moment the
	// old one is retired.
	p.secrets.dropSeed(seedKey)
	p.mu.Lock()
	delete(p.captureLocks, seedKey)
	delete(p.seedLocks, seedKey)
	p.mu.Unlock()
}

// connectRequest carries the per-connection parameters resolved from the query
// string (and server defaults).
type connectRequest struct {
	seed      string
	extraArgs []string
	timezone  string
	locale    string
	proxy     string
	geoip     bool
}

// seedKeyFor maps a requested seed to its pool key under the daemon's mode.
// Session mode admits main and principal-bound names; pool mode retains arbitrary
// valid seeds and the operator's default.
func (p *chromePool) seedKeyFor(seed string) (string, *launchError) {
	if p.mode == modeSession {
		if seed == "" || seed == mainSeedName {
			return reservedSeed, nil
		}
		if p.isBound(seed) {
			return seed, nil
		}
		return "", &launchError{status: http.StatusBadRequest, msg: msgSeedInSession}
	}
	if seed == "" {
		seed = p.defaultSeed
	}
	if seed == "" {
		return "", &launchError{status: http.StatusBadRequest, msg: msgSeedRequired}
	}
	if !validSeed(seed) {
		return "", &launchError{status: http.StatusBadRequest, msg: msgInvalidSeed}
	}
	return seed, nil
}

// proxyForLog reduces a proxy to scheme://host:port, since logs and /status are
// readable without the proxy's password. A scheme-less proxy gets the launch
// path's default scheme, and anything without a parseable host is withheld whole.
func proxyForLog(proxy string) string {
	if proxy == "" {
		return ""
	}
	u, err := url.Parse(fingerprint.EnsureProxyScheme(proxy))
	if err != nil || u.Host == "" {
		return "<redacted>"
	}
	return u.Scheme + "://" + u.Host
}

// getOrLaunch returns the running Chrome for a seed, launching it on first use.
// seedKeyFor decides what the request's seed means under the daemon's mode (and
// refuses it outright when the mode says so). First-launch wins: later params for
// a live seed are ignored.
func (p *chromePool) getOrLaunch(_ context.Context, req connectRequest) (*chromeInstance, error) {
	seedKey, lerr := p.seedKeyFor(req.seed)
	if lerr != nil {
		return nil, lerr
	}
	// A bound seed takes only the instance's settings; main keeps honoring a
	// first launch's connection params, as it did before seeds.
	if p.mode == modeSession && seedKey != reservedSeed {
		req = connectRequest{seed: req.seed}
	}
	locale := req.locale
	if locale == "" {
		locale = p.defaultLocale
	}
	timezone := req.timezone
	if timezone == "" {
		timezone = p.defaultTimezone
	}
	proxy := req.proxy
	if proxy == "" {
		proxy = p.defaultProxy
	}

	defer p.lockSeed(seedKey).Unlock()
	if _, lerr := p.seedKeyFor(req.seed); lerr != nil {
		return nil, lerr
	}

	p.mu.Lock()
	existing := p.processes[seedKey]
	pending := p.idleTimers[seedKey] != nil
	p.mu.Unlock()

	if existing != nil && existing.process.running() {
		if pending {
			p.mu.Lock()
			p.scheduleIdleLocked(seedKey)
			p.mu.Unlock()
		}
		if len(req.extraArgs) > 0 || timezone != "" || locale != "" || proxy != "" || req.geoip {
			logWarn("seed %s already running (port %d, tz=%s, locale=%s, proxy=%s) - ignoring new params (first-launch wins)",
				seedKey, existing.cdpPort, existing.timezone, existing.locale, proxyForLog(existing.proxy))
		}
		return existing, nil
	}
	if existing != nil {
		p.removeProcess(seedKey)
		p.terminateForRelaunch(existing)
	}

	if wait, fails := p.launchCooldown(seedKey); wait > 0 {
		logWarn("seed %s in launch backoff (%s remaining, %d consecutive failures) - not respawning",
			seedKey, wait.Round(time.Millisecond), fails)
		return nil, &launchError{status: http.StatusServiceUnavailable, msg: msgChromeFailed}
	}

	actualSeed := seedKey
	if seedKey == reservedSeed {
		actualSeed = p.defaultFingerprintSeed()
	} else if p.mode == modeSession {
		actualSeed = persistedSeedFor(p.dataDir, seedKey)
	}

	// A connection that pins its own WebRTC policy wants real ICE (media), which
	// the forced IP would replace, so it gets neither the derived IP nor ours.
	// The policy flags are appended AFTER req.extraArgs and BuildArgs is
	// last-writer-wins, so without this guard cuttle would silently override the
	// caller.
	pinsPolicy := slices.ContainsFunc(req.extraArgs, func(a string) bool {
		return strings.HasPrefix(a, "--webrtc-ip-handling-policy") ||
			strings.HasPrefix(a, "--force-webrtc-ip-handling-policy")
	})
	// =auto is not a pin: with no proxy ResolveWebRTCArgs drops it, so a direct
	// seed still needs the egress IP.
	pinsWebRTCIP := slices.ContainsFunc(req.extraArgs, func(a string) bool {
		return strings.HasPrefix(a, "--fingerprint-webrtc-ip") && a != "--fingerprint-webrtc-ip=auto"
	})

	var exitIP string
	switch {
	// The server default proxy (--proxy / CUTTLE_PROXY, a context's proxy) has no
	// connection to ask for geoip, so its geo follows it unasked: UTC on a proxied
	// exit is a geo-vs-timezone tell. A connection's own ?proxy= opts in.
	case proxy != "" && (req.geoip || req.proxy == ""):
		timezone, locale, exitIP = p.resolveGeo(proxy, timezone, locale)
	case proxy == "" && (timezone == "" || (!pinsPolicy && !pinsWebRTCIP)):
		// The egress IP feeds the direct seed's --fingerprint-webrtc-ip below,
		// whose presence turns on forced WebRTC. Without a pinned timezone the
		// seed would otherwise inherit clark's UTC default, and UTC on a
		// residential/datacenter IP is an obvious geo-vs-timezone mismatch, so the
		// egress geo fills it.
		var tz, loc string
		tz, loc, exitIP = p.directEgressGeo(timezone != "")
		if timezone == "" && tz != "" {
			timezone = tz
			if locale == "" {
				locale = fingerprint.EnglishContentLocale(loc)
			}
		}
	}

	fpExtra := []string{"--fingerprint=" + actualSeed}
	// A connection that pins the display itself (?screen-width= and friends arrive
	// as --fingerprint-screen-*) owns the whole coherent set, and the Mac is then
	// drawn among those with its screen.
	machineScreen := p.screen
	if fingerprint.PinsScreen(req.extraArgs) {
		machineScreen = fingerprint.PinnedScreen(req.extraArgs)
	} else {
		fpExtra = append(fpExtra, fingerprint.ScreenArgs(actualSeed, p.screen)...)
	}
	// Ahead of req.extraArgs and ForkParityArgs for the same reason as the screen:
	// a connection that names its own GPU or core count keeps it.
	fpExtra = append(fpExtra, fingerprint.AppleSiliconArgs(actualSeed, machineScreen)...)
	fpExtra = append(fpExtra, fingerprint.WindowsMachineArgs(actualSeed)...)
	fpExtra = append(fpExtra, req.extraArgs...)
	if proxy != "" {
		// Fork binaries reject inline creds on --proxy-server; strip them here
		// and answer the proxy 407 over CDP (see wsproxy). geoip above still uses
		// the credentialed proxy; the full proxy is stored on the instance so the
		// ws proxy can recover the credentials.
		stripped, _, _ := fingerprint.SplitProxyAuth(proxy)
		fpExtra = append(fpExtra, "--proxy-server="+fingerprint.NormalizeSocksStringURL(stripped))
	}

	// resolveGeo above already resolved the exit IP over the network; reuse it for
	// --fingerprint-webrtc-ip=auto instead of letting ResolveWebRTCArgs hit the
	// echo services a second time on the launch path.
	webrtcResolver := p.exitIPForWebRTC
	if exitIP != "" {
		webrtcResolver = func(string) string { return exitIP }
	}
	fpExtra = fingerprint.ResolveWebRTCArgs(fpExtra, proxy, webrtcResolver)
	if exitIP != "" && !pinsPolicy && !slices.ContainsFunc(fpExtra, func(a string) bool {
		return strings.HasPrefix(a, "--fingerprint-webrtc-ip")
	}) {
		fpExtra = append(fpExtra, "--fingerprint-webrtc-ip="+exitIP)
	}
	// A forced WebRTC IP (patch 0057 reads only the flag's presence) gives the
	// page one UDP host candidate named <uuid>.local, bound to loopback, turns
	// off STUN, TURN over UDP and ICE-TCP, and lets TURN over TCP or TLS dial
	// through the proxy. It overrides any handling policy, so the policy flags
	// would be redundant.
	// Without one, a proxied seed's ICE would enumerate the container's real
	// interfaces and STUN a srflx from the real egress, contradicting the
	// proxy-derived geo, so the policy fails closed to zero candidates. The
	// policy still lets WebRTC resolve a TURN hostname through the system
	// resolver, outside the proxy, so that lookup is failed too.
	if proxy != "" && !pinsPolicy && !forcesWebRTCIP(fpExtra) {
		fpExtra = append(
			fpExtra,
			"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
			"--webrtc-ip-handling-policy=disable_non_proxied_udp",
			"--fingerprint-webrtc-no-local-dns",
		)
	}

	fpExtra = append(fpExtra, fingerprint.ForkParityArgs(locale, proxy)...)

	chromeArgs := fingerprint.BuildArgs(fingerprint.BuildArgsInput{
		StealthArgs: true,
		ExtraArgs:   fpExtra,
		Timezone:    timezone,
		Locale:      locale,
		Headless:    p.headless,
	})

	launchStart := time.Now()
	inst, err := p.spawn(seedKey, actualSeed, chromeArgs, timezone, locale, proxy)
	if err != nil {
		p.recordLaunchFailure(seedKey)
		p.metrics.launches.WithLabelValues(resultFailed).Inc()
		return nil, err
	}
	p.clearLaunchFailure(seedKey)
	p.metrics.launches.WithLabelValues(resultOK).Inc()
	p.metrics.launchSeconds.Observe(time.Since(launchStart).Seconds())

	p.mu.Lock()
	p.processes[seedKey] = inst
	p.mu.Unlock()

	// Self-heal the persistent default browser if its Chrome later exits on its own
	// (see superviseDefaultSeed). One watcher per spawned default instance.
	go p.superviseDefaultSeed(seedKey, inst)

	// Restore the last-known auth state into the fresh browser. This is what makes
	// an ephemeral profile dir transparent: cookies/localStorage captured before
	// the prior teardown (or seeded via PUT) are re-injected at launch. Best-effort
	// and bounded so a wedged inject never blocks the launching connection past the
	// timeout. Runs under the seed lock (still held), serializing per seed.
	if e, ok := p.store.get(seedKey); ok && e.State != nil {
		p.reinjectAtLaunch(seedKey, inst, e.State)
	}

	// A launch with no client on it yet - a bare /json/version probe, a driver
	// that fails before its WebSocket opens - would otherwise never be reaped:
	// only a last disconnect arms the timer, and this browser may never see a
	// first connect. A client that does arrive cancels it in connect. Armed only
	// now, after the re-inject: a reap mid-inject would kill the browser under it.
	p.mu.Lock()
	if p.conns[seedKey] == 0 {
		p.scheduleIdleLocked(seedKey)
	}
	p.mu.Unlock()
	if seedKey != reservedSeed && p.afterLaunch != nil {
		p.afterLaunch(seedKey)
	}
	return inst, nil
}

// launchCooldown reports how long a seed must wait before its next launch
// attempt (0 if it may launch now) and its consecutive-failure count.
func (p *chromePool) launchCooldown(seedKey string) (time.Duration, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Until(p.launchRetry[seedKey]), p.launchFails[seedKey]
}

// recordLaunchFailure grows the seed's backoff window after a failed launch.
func (p *chromePool) recordLaunchFailure(seedKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.launchFails[seedKey]++
	backoff := min(time.Duration(p.launchFails[seedKey])*launchBackoffStep, launchBackoffMax)
	p.launchRetry[seedKey] = time.Now().Add(backoff)
}

func (p *chromePool) clearLaunchFailure(seedKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.launchFails, seedKey)
	delete(p.launchRetry, seedKey)
}

// superviseDefaultSeed keeps the persistent default browser alive for the viewer.
// It blocks until this instance's Chrome exits; if the pool did not initiate that
// exit it relaunches, so the viewer and the logged-in session recover on their
// own instead of staying dead until the next CDP client happens to connect. Scope
// is the reserved default seed only: a named agent seed exiting is normal
// teardown, not a failure. A launch still in backoff is left alone so a
// crash-looping Chrome cannot hot-spin.
//
// Every unasked exit is relaunched, a crash and a person closing the last tab
// alike: the session browser is shared, so nobody gets to take it away from the
// others, and "close the last tab" simply yields a fresh blank tab. Drivers
// cannot exit it at all (Browser.close is answered and detached in the proxy, and
// one tab always survives a close-every-tab teardown), and the image's
// window manager shows the window without a close button, so this path is rare.
func (p *chromePool) superviseDefaultSeed(seedKey string, inst *chromeInstance) {
	if seedKey != reservedSeed {
		return
	}
	<-inst.process.waitExit()

	p.mu.Lock()
	// closing: the daemon is shutting down. processes[seedKey] != inst: the pool
	// already swapped in a replacement or tore this instance down. Both mean the
	// exit was pool-initiated (intentional) and must not be undone here.
	relaunch := !p.closing && p.processes[seedKey] == inst
	p.mu.Unlock()
	if !relaunch {
		return
	}
	// Counted before the backoff check: an exit is an exit whether or not this
	// one gets relaunched, and a crash-looping browser is exactly what the series
	// is for.
	p.metrics.exits.WithLabelValues(causeUnexpected).Inc()
	if wait, fails := p.launchCooldown(seedKey); wait > 0 {
		logWarn("default browser is down but in launch backoff (%s left, %d failures) - not auto-relaunching", wait.Round(time.Millisecond), fails)
		return
	}
	logWarn("default browser exited unexpectedly - relaunching to keep the viewer and session alive")
	if _, err := p.getOrLaunch(p.baseCtx, connectRequest{}); err != nil {
		logWarn("default browser auto-relaunch failed: %v", err)
	}
}

// closingNow reports whether the daemon has begun shutting down.
func (p *chromePool) closingNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closing
}

// dropMaximizeIfSized removes --start-maximized from the Chrome passthrough when
// the seed's args already pin a --window-size. The passthrough is appended after
// the built args and never runs through BuildArgs' dedupe, so it is the one place
// the two can meet; --start-maximized wins on show state, which would stretch the
// window to the whole display and undo the window-vs-screen coherence ScreenArgs
// establishes. The VNC entrypoint adds the flag purely so a human viewer gets a
// full-looking window, which is worth less than a coherent identity.
func dropMaximizeIfSized(chromeArgs, global []string) ([]string, bool) {
	if !slices.ContainsFunc(chromeArgs, func(a string) bool {
		return strings.HasPrefix(a, "--window-size=")
	}) {
		return global, false
	}
	out := slices.DeleteFunc(slices.Clone(global), func(a string) bool {
		return a == "--start-maximized"
	})
	return out, len(out) != len(global)
}

func (p *chromePool) spawn(seedKey, actualSeed string, chromeArgs []string, timezone, locale, proxy string) (*chromeInstance, error) {
	// A cold start is CPU-bound, and a burst of them unbounded - a pool farm's
	// first wave of distinct seeds - starved each other past the readiness wait,
	// so most of the burst failed with "Chrome failed to start" (24/24 on a
	// 1-CPU container). Queued launches start in turn instead. GOMAXPROCS, not
	// NumCPU: it follows the container's CPU limit; the floor of 2 keeps one slow
	// start from stalling every other seed behind it.
	select {
	case p.launchSlots <- struct{}{}:
		defer func() { <-p.launchSlots }()
	case <-p.baseCtx.Done():
	}
	// Checked again after the select, which picks at random when a slot is free
	// at shutdown too.
	if p.baseCtx.Err() != nil {
		return nil, &launchError{status: http.StatusServiceUnavailable, msg: msgChromeFailed}
	}

	userDataDir, err := p.profileDir(seedKey)
	if err != nil {
		logError("failed to create profile dir for seed=%s: %v", seedKey, err)
		return nil, &launchError{status: http.StatusBadGateway, msg: msgChromeFailed}
	}
	seedProfileDefaults(userDataDir, p.blockThirdPartyCookies)

	port, err := p.launch.allocPort()
	if err != nil {
		p.safeRemoveTree(userDataDir)
		return nil, &launchError{status: http.StatusBadGateway, msg: msgChromeFailed}
	}

	fullArgs := fingerprint.BaseChromeArgs()
	fullArgs = append(fullArgs, chromeArgs...)
	global, droppedMaximize := dropMaximizeIfSized(chromeArgs, p.globalArgs)
	fullArgs = append(fullArgs, global...)
	fullArgs = append(
		fullArgs,
		"--remote-debugging-port="+strconv.Itoa(port),
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir="+userDataDir,
	)

	if droppedMaximize {
		logInfo("seed=%s: --start-maximized dropped; the seed's window is sized to its own screen", actualSeed)
	}
	logInfo("launching Chrome (seed=%s, port=%d)", actualSeed, port)
	proc, err := p.launch.start(p.binary, fullArgs)
	if err != nil {
		logError("Chrome launch failed (seed=%s, port=%d): could not start process: %v", actualSeed, port, err)
		p.safeRemoveTree(userDataDir)
		return nil, &launchError{status: http.StatusBadGateway, msg: msgChromeFailed}
	}

	// Wait under baseCtx (daemon lifetime), never a request context: a readiness
	// poll that disconnects must not cancel this wait and kill a Chrome that is
	// still binding CDP (e.g. a slow cold start under CPU emulation). A Chrome
	// that exits ends the wait once its process group drains, which is what lets
	// the deadline be long.
	readyCtx, cancelReady := context.WithCancel(p.baseCtx)
	go func() {
		select {
		case <-proc.waitExit():
			cancelReady()
		case <-readyCtx.Done():
		}
	}()
	ready := p.launch.waitReady(readyCtx, port)
	cancelReady()
	if !ready {
		reason := "CDP endpoint never answered within the readiness window"
		if !proc.running() {
			reason = "Chrome exited during startup (see Chrome stderr above)"
		}
		logError("Chrome launch failed (seed=%s, port=%d): %s", actualSeed, port, reason)
		_ = proc.kill()
		proc.wait(terminateGrace)
		p.safeRemoveTree(userDataDir)
		return nil, &launchError{status: http.StatusBadGateway, msg: msgChromeFailed}
	}

	if p.allowOnionSelfSigned {
		if err := startOnionCertificates(p.baseCtx, port); err != nil {
			logError("onion certificate handler failed (seed=%s): %v", actualSeed, err)
			_ = proc.kill()
			proc.wait(terminateGrace)
			p.safeRemoveTree(userDataDir)
			return nil, &launchError{status: http.StatusBadGateway, msg: msgChromeFailed}
		}
	}

	logInfo("Chrome ready (seed=%s, port=%d, pid=%d)", actualSeed, port, proc.pid())

	// Adopt (or, for a browser that came up with none, open) the immortal tab so a
	// driver closing its last working tab on teardown can never take the whole
	// browser down (see keepalive.go).
	keepAliveID := keepAlivePage(p.baseCtx, port, opensPage(p.globalArgs))
	if keepAliveID == "" {
		logWarn("keep-alive tab not created (seed=%s, port=%d) - a teardown that closes the last page can still exit Chrome", actualSeed, port)
	} else {
		logInfo("keep-alive tab ready (seed=%s, port=%d)", actualSeed, port)
	}

	return &chromeInstance{
		seed:        actualSeed,
		process:     proc,
		cdpPort:     port,
		userDataDir: userDataDir,
		timezone:    timezone,
		locale:      locale,
		proxy:       proxy,
		keepAlive:   keepAliveID,
		dialogs:     watchDialogs(p.baseCtx, port),
	}, nil
}

// opensPage reports whether the Chrome passthrough ends in a URL for Chrome to
// open, which is how the image maps a headed window (see the entrypoint). A
// positional argument is the only thing in that argv that is not a flag.
func opensPage(args []string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return true
		}
	}
	return false
}

// profileDir returns the seed's user_data_dir. When ephemeral, it is a fresh
// scratch dir under dataDir (nothing persists across sessions); otherwise it is
// the stable per-seed path.
func (p *chromePool) profileDir(seedKey string) (string, error) {
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		return "", err //nolint:wrapcheck
	}
	if p.ephemeral {
		dir, err := os.MkdirTemp(p.dataDir, seedKey+"-")
		if err != nil {
			return "", err //nolint:wrapcheck
		}
		return dir, nil
	}
	dir := filepath.Join(p.dataDir, seedKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err //nolint:wrapcheck
	}
	// A durable profile dir can carry a stale Chrome SingletonLock across a
	// container/pod recreate (a crash, or a drain that outran the stop grace); the
	// new Chrome then refuses to launch ("profile appears to be in use ... on
	// another computer"). No Chrome owns this seed here (getOrLaunch holds the seed
	// lock and terminated any prior process), so clearing it is safe. Doing it in
	// the daemon (which owns dataDir) keeps the container command a plain, shell-
	// metacharacter-free `cuttle serve` on every backend.
	clearSingletonLocks(dir)
	return dir, nil
}

// clearSingletonLocks removes any Chrome Singleton* lock files left in a durable
// profile dir, best-effort. Called before (re)launching a persistent seed's
// Chrome, never while that seed's Chrome is running.
func clearSingletonLocks(dir string) {
	matches, err := filepath.Glob(filepath.Join(dir, "Singleton*"))
	if err != nil {
		return
	}
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// defaultFingerprintSeed returns the reserved default seed's --fingerprint value.
// When the profile is durable (keep-profile, not ephemeral) it is persisted under
// dataDir so it survives a container/pod recreate: a login kept across recreate
// must keep the SAME device fingerprint, or a site sees one account on a shifting
// canvas/WebGL/font identity - the correlation a stealth farm exists to defeat.
// A non-durable default stays random per launch; bound named seeds persist their
// fingerprint separately.
func (p *chromePool) defaultFingerprintSeed() string {
	if !p.durableProfile() {
		// A profile that does not outlive its Chrome has no identity to be stable
		// for: a fresh seed every launch is the point.
		return strconv.Itoa(randSeed())
	}
	return persistedSeedIn(p.dataDir)
}

// persistedSeedIn is the durable default seed for a data dir, without a pool, so
// the viewer-geometry command can resolve the same seed the daemon will launch
// with. It reads the seed persisted beside the profile, or mints and persists one.
func persistedSeedIn(dataDir string) string {
	return persistedSeedFor(dataDir, reservedSeed)
}

func persistedSeedFor(dataDir, seedKey string) string {
	path := filepath.Join(dataDir, seedKey+".seed")
	if b, err := os.ReadFile(path); err == nil {
		if s := strings.TrimSpace(string(b)); validSeed(s) {
			return s
		}
	}
	s := strconv.Itoa(randSeed())
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		logWarn("default-seed persist: mkdir %s failed: %v", dataDir, err)
		return s
	}
	if err := atomicfile.Write(path, []byte(s+"\n"), 0o600); err != nil {
		logWarn("default-seed persist: write failed: %v", err)
	}
	return s
}

// removeProcess forgets a seed's browser. Every teardown that leaves the daemon
// running goes through here or through idleReap, and both drop the seed's
// secrets: a value outliving the browser it was typed into would sit in memory
// for the rest of its TTL belonging to nothing. That holds under --keep-profile
// too, where the login survives but the session that resolved these values does
// not - `cuttle secret refresh` is how they come back, and for a value with no
// recipe, being asked again is the correct outcome.
func (p *chromePool) removeProcess(seedKey string) {
	p.mu.Lock()
	delete(p.processes, seedKey)
	p.cancelIdleLocked(seedKey)
	delete(p.conns, seedKey)
	p.mu.Unlock()
	p.secrets.dropSeed(seedKey)
}

// terminate stops a Chrome (SIGTERM, then SIGKILL after the grace period) and
// removes its profile dir. It blocks and must be called without p.mu held.
func (p *chromePool) terminate(inst *chromeInstance) {
	p.stopProcess(inst)
	p.safeRemoveTree(inst.userDataDir)
}

// terminateForRelaunch retires a dead seed the launch below is about to bring
// straight back. The seed is not being retired, so with a stable profile path
// that launch reuses this very dir: deleting it would destroy what the session
// still owns - a `cuttle pw` --filename output sitting in Downloads, the browser
// cache - only to hand the relaunch an empty dir. An --ephemeral run mints a
// fresh scratch dir per launch, so there the old one must still go or every
// crash leaks one.
func (p *chromePool) terminateForRelaunch(inst *chromeInstance) {
	if p.ephemeral {
		p.terminate(inst)
		return
	}
	p.stopProcess(inst)
}

// terminateKeepingProfile stops Chrome but leaves its profile dir behind, for the
// one case where deleting it would destroy state nothing else holds (see
// captureAndTerminate).
func (p *chromePool) terminateKeepingProfile(inst *chromeInstance) {
	p.stopProcess(inst)
	logWarn("keeping %s: its final state could not be captured, so the profile dir is all that is left of the session", inst.userDataDir)
}

func (p *chromePool) stopProcess(inst *chromeInstance) {
	if inst.process.running() {
		_ = inst.process.signalTerm()
		if !inst.process.wait(terminateGrace) {
			_ = inst.process.kill()
		}
	}
	// Also for a Chrome that exited on its own: its helpers may still be writing
	// into the profile the caller deletes next (see drainProcessGroup).
	inst.process.wait(terminateGrace)
}

// safeRemoveTree deletes a profile dir, refusing any path outside dataDir. An
// ephemeral profile is always removed; otherwise --keep-profile preserves it.
func (p *chromePool) safeRemoveTree(path string) {
	if p.keepProfile && !p.ephemeral {
		logInfo("keep-profile: preserving %s", path)
		return
	}
	resolved, err := filepath.Abs(path)
	if err != nil {
		return
	}
	dataResolved, err := filepath.Abs(p.dataDir)
	if err != nil {
		return
	}
	if resolved == dataResolved || !withinDir(dataResolved, resolved) {
		logError("refusing to delete path outside data_dir: %s", resolved)
		return
	}
	_ = os.RemoveAll(path)
}

func withinDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// shutdown terminates every Chrome process on daemon exit.
func (p *chromePool) shutdown() {
	p.mu.Lock()
	p.closing = true
	for key, t := range p.idleTimers {
		t.Stop()
		delete(p.idleTimers, key)
	}
	insts := make([]*chromeInstance, 0, len(p.processes))
	keys := make([]string, 0, len(p.processes))
	supervise := make([]bool, 0, len(p.processes))
	for key, inst := range p.processes {
		keys = append(keys, key)
		insts = append(insts, inst)
		supervise = append(supervise, p.supervised(key))
	}
	for _, key := range keys {
		delete(p.processes, key)
		delete(p.conns, key)
	}
	p.mu.Unlock()

	// Snapshot supervised seeds before tearing Chrome down, so a clean shutdown
	// (`cuttle down`) persists the session's final auth state to the snapshot store
	// even when no CDP client is attached to trigger a disconnect capture. The
	// blocking capture waits out any in-flight disconnect/ticker capture so a
	// racing teardown never strands it.
	//
	// Seeds run concurrently under ONE budget: the container stop (docker's -t,
	// k8s' terminationGracePeriodSeconds) SIGKILLs us if we overrun, and a pool
	// with a dozen seeds would blow any grace period doing this one at a time.
	// Snapshots are written atomically, so a seed the budget cuts off simply
	// keeps its previous snapshot.
	ctx, cancel := context.WithTimeout(context.Background(), shutdownCaptureBudget)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i, inst := range insts {
			p.metrics.exits.WithLabelValues(causeShutdown).Inc()
			wg.Go(func() { p.captureAndTerminate(ctx, keys[i], inst, supervise[i]) })
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		// The budget is what bounds this, so it has to reach the work: cancelling
		// the context aborts the in-flight extracts (they are CDP calls on it),
		// and each seed then falls through to its own SIGTERM-then-grace teardown.
		// Killing the browsers here instead would land inside that grace and cost
		// the profile flush the graceful exit exists for.
		logWarn("shutdown: %s budget spent before every seed was snapshotted - tearing down the rest", shutdownCaptureBudget)
		<-done
	}
	logInfo("all Chrome processes terminated")
}

// status reports the live process table for the health-check endpoint.
func (p *chromePool) status() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	procs := map[string]any{}
	for key, inst := range p.processes {
		if !inst.process.running() {
			continue
		}
		// The proxy is reported WITHOUT its inline credentials: this endpoint has
		// no auth and the daemon binds 0.0.0.0 in a container, so echoing the
		// launch URL verbatim handed the seed's proxy password to anything that
		// could reach the port. SplitProxyAuth keeps SOCKS and scheme-less
		// credentials, so this uses the log rendering instead.
		strippedProxy := proxyForLog(inst.proxy)
		procs[key] = map[string]any{
			"pid":                  inst.process.pid(),
			"port":                 inst.cdpPort,
			"seed":                 inst.seed,
			"connections":          p.conns[key],
			"idle_cleanup_pending": p.idleTimers[key] != nil,
			keyTimezone:            inst.timezone,
			keyLocale:              inst.locale,
			keyProxy:               strippedProxy,
		}
	}
	return map[string]any{
		keyStatus:         "ok",
		"active":          len(procs),
		"idle_timeout":    p.idleTimeout.Seconds(),
		"durable_profile": p.durableProfile(),
		"processes":       procs,
	}
}

// resolveGeo mirrors maybe_resolve_geoip: when both tz and locale are explicit,
// only the exit IP is resolved (for WebRTC); otherwise tz/locale are filled from
// the egress geo. The credentialed proxy is used so the egress IP is the proxy's
// exit IP.
func (p *chromePool) resolveGeo(proxy, timezone, locale string) (string, string, string) {
	proxyURL := fingerprint.EnsureProxyScheme(proxy)
	if timezone != "" && locale != "" {
		exitIP := ""
		if p.geo.ExitIP != nil {
			if ip, err := p.geo.ExitIP(proxyURL); err == nil {
				exitIP = ip
			}
		}
		return timezone, locale, exitIP
	}
	geoTZ, geoLocale, exitIP := p.geo.ResolveProxyGeoWithIP(proxyURL)
	if timezone == "" {
		timezone = geoTZ
	}
	if locale == "" {
		// English content in the English variant a user in the exit IP's region
		// would have (see EnglishContentLocale).
		locale = fingerprint.EnglishContentLocale(geoLocale)
	}
	return timezone, locale, exitIP
}

const (
	directGeoTTL     = 10 * time.Minute
	directGeoFailTTL = time.Minute
)

// directEgressGeo resolves and caches the direct-egress timezone, locale and IP
// so a no-proxy seed reports a timezone coherent with its real IP rather than
// clark's UTC default, and gets the --fingerprint-webrtc-ip that turns on forced
// WebRTC. A failed lookup returns empty (clark keeps UTC and no forced WebRTC
// flag is passed) and is cached briefly so an offline host does not pay the
// echo timeouts on every launch. ipOnly (a pinned timezone) skips the geo DB,
// which may download on first use, and its result never serves a seed that
// needs the timezone.
func (p *chromePool) directEgressGeo(ipOnly bool) (string, string, string) {
	p.directGeoMu.Lock()
	defer p.directGeoMu.Unlock()
	if time.Now().Before(p.directGeoUntil) && (ipOnly || !p.directGeoIPOnly) {
		return p.directGeoTZ, p.directGeoLoc, p.directGeoIP
	}
	var tz, loc, ip string
	if ipOnly {
		ip = p.exitIPForWebRTC("")
	} else {
		tz, loc, ip = p.geo.ResolveProxyGeoWithIP("")
	}
	ttl := directGeoTTL
	if ip == "" || (!ipOnly && tz == "") {
		ttl = directGeoFailTTL
	}
	p.directGeoTZ, p.directGeoLoc, p.directGeoIP = tz, loc, ip
	p.directGeoIPOnly, p.directGeoUntil = ipOnly, time.Now().Add(ttl)
	return tz, loc, ip
}

// forcesWebRTCIP reports whether the final --fingerprint-webrtc-ip (Chrome
// reads the last occurrence) is an IP the binary will accept.
func forcesWebRTCIP(args []string) bool {
	const prefix = "--fingerprint-webrtc-ip="
	for _, a := range slices.Backward(args) {
		if v, ok := strings.CutPrefix(a, prefix); ok {
			// The binary's IPFromString rejects a zoned IPv6 address.
			addr, err := netip.ParseAddr(v)
			return err == nil && addr.Zone() == ""
		}
	}
	return false
}

func (p *chromePool) exitIPForWebRTC(proxyURL string) string {
	if p.geo.ExitIP == nil {
		return ""
	}
	ip, err := p.geo.ExitIP(proxyURL)
	if err != nil {
		return ""
	}
	return ip
}

// seedProfileDefaults ensures the seed's launch-time profile defaults: it seeds
// DuckDuckGo as the default search on a brand-new profile (matching the upstream
// seeding), reconciles Chrome's download-directory pin and third-party-cookie
// mode into the profile on every launch (fresh or existing), and fills in the
// stock-Chrome prefs ungoogled re-defaults (see stockChromePrefs). Chrome owns the
// file afterward; tab restore is handled by clean shutdown, not by forging flags
// here.
func seedProfileDefaults(userDataDir string, blockThirdPartyCookies bool) {
	// Ensure the download dir exists and is pinned in Chrome's own Preferences.
	// A CDP Browser.setDownloadBehavior would be reset the moment a driver
	// (playwright, ...) attaches, sending downloads to Chrome's home default;
	// the profile preference is Chrome's built-in default and survives that.
	downloadDir := filepath.Join(userDataDir, downloadsDirName)
	_ = os.MkdirAll(downloadDir, 0o700)

	defaultDir := filepath.Join(userDataDir, "Default")
	prefsPath := filepath.Join(defaultDir, "Preferences")

	// Existing profile: reconcile only the prefs cuttle owns, leaving Chrome's own
	// Preferences untouched. A read that fails for any reason OTHER than "not
	// there" - EACCES on a volume with a shifted uid, EIO, a Preferences that is a
	// directory - must not fall through to the fresh-profile branch below, which
	// would replace a real profile with the defaults document.
	existing, readErr := os.ReadFile(prefsPath)
	if readErr == nil {
		reconcileProfilePrefs(prefsPath, existing, downloadDir, blockThirdPartyCookies)
		return
	}
	if !errors.Is(readErr, os.ErrNotExist) {
		return
	}
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		return
	}
	prefs := map[string]any{
		"default_search_provider_data": map[string]any{
			"template_url_data": map[string]any{
				"keyword":         "duckduckgo.com",
				"short_name":      "DuckDuckGo",
				"url":             "https://duckduckgo.com/?q={searchTerms}",
				"suggestions_url": "https://duckduckgo.com/ac/?q={searchTerms}&type=list",
				"favicon_url":     "https://duckduckgo.com/favicon.ico",
			},
		},
		"default_search_provider": map[string]any{"enabled": true},
	}
	pinDownloadDir(prefs, downloadDir)
	setCookieControlsMode(prefs, blockThirdPartyCookies)
	setStockChromePrefs(prefs)
	data, err := json.Marshal(prefs)
	if err != nil {
		return
	}
	if err := atomicfile.Write(prefsPath, data, 0o600); err != nil {
		logWarn("profile defaults not written to %s: %v", prefsPath, err)
	}
}

// reconcileProfilePrefs re-applies the prefs cuttle owns - the download pin, the
// third-party-cookie mode and any missing stock-Chrome pref - to an existing
// profile, and writes only when one of them actually changed. Preferences it
// cannot parse are left alone rather than replaced: Chrome owns that file, and
// a rewrite would drop real state.
func reconcileProfilePrefs(prefsPath string, existing []byte, downloadDir string, blockThirdPartyCookies bool) {
	var prefs map[string]any
	if json.Unmarshal(existing, &prefs) != nil {
		return
	}
	changed := pinDownloadDir(prefs, downloadDir)
	if setCookieControlsMode(prefs, blockThirdPartyCookies) {
		changed = true
	}
	if setStockChromePrefs(prefs) {
		changed = true
	}
	if !changed {
		return
	}
	if data, err := json.Marshal(prefs); err == nil {
		if err := atomicfile.Write(prefsPath, data, 0o600); err != nil {
			logWarn("profile prefs not reconciled in %s: %v", prefsPath, err)
		}
	}
}

// pinDownloadDir sets Chrome's download directory (and disables the save-as
// prompt) in a Preferences map so downloads land where the /downloads API
// serves from. It gates the rewrite on the download directory alone - the field
// that determines where files land - since the whole download/savefile block is
// written atomically, so a matching directory means the rest is already ours.
// Reports whether it changed anything, so an already-pinned profile is not
// rewritten each launch.
func pinDownloadDir(prefs map[string]any, dir string) bool {
	if dl, ok := prefs["download"].(map[string]any); ok && dl["default_directory"] == dir {
		return false
	}
	prefs["download"] = map[string]any{
		"default_directory":   dir,
		"prompt_for_download": false,
		"directory_upgrade":   true,
	}
	prefs["savefile"] = map[string]any{"default_directory": dir}
	return true
}

// Chromium's CookieControlsMode (components/content_settings/core/browser/
// cookie_settings.h): 1 = kBlockThirdParty, 2 = kIncognitoOnly. Stock Chrome
// registers kIncognitoOnly, but ungoogled's
// extra/inox-patchset/0006-modify-default-prefs.patch re-registers the default as
// kBlockThirdParty, and we inherit it by applying ungoogled's series in full. A
// registered default only applies while the pref is absent, so writing the pref
// puts a cuttle profile back on stock behavior - which embedded SSO, silent token
// refresh in an iframe, and some payment/captcha challenges need to complete.
const (
	cookieControlsBlockThirdParty = 1
	cookieControlsIncognitoOnly   = 2
)

// setCookieControlsMode writes profile.cookie_controls_mode, merging into the
// existing "profile" map rather than replacing it: Chrome keeps exit_type there,
// and clobbering that turns a clean shutdown into a phantom crash (session-restore
// bubble on the next launch). Reports whether it changed anything, so a profile
// already on the wanted mode is not rewritten each launch.
func setCookieControlsMode(prefs map[string]any, blockThirdParty bool) bool {
	mode := cookieControlsIncognitoOnly
	if blockThirdParty {
		mode = cookieControlsBlockThirdParty
	}
	profile, ok := prefs["profile"].(map[string]any)
	if !ok {
		profile = map[string]any{}
		prefs["profile"] = profile
	}
	// A profile read back from disk holds float64 (json.Unmarshal decodes every
	// number that way); one this function already wrote holds the int below.
	switch cur := profile["cookie_controls_mode"].(type) {
	case float64:
		if int(cur) == mode {
			return false
		}
	case int:
		if cur == mode {
			return false
		}
	}
	profile["cookie_controls_mode"] = mode
	return true
}

// stockChromePrefs are the other registered defaults ungoogled's
// 0006-modify-default-prefs.patch moves away from stock Chrome, with stock
// Chrome's value (pref names as of 154). Like cookie_controls_mode, writing the
// pref is what restores stock behavior. Three are visible from outside: with
// can_make_payment_enabled off, canMakePayment() answers true for every method
// (even the long-removed basic-card, where real Chrome says false); with
// enable_a_ping off, <a ping> is never sent; and the bookmark bar shifts the gap
// between outerHeight and innerHeight.
//
// custom_chrome_frame is not one of those: it swaps Chrome's own Linux window
// frame, which keeps a 4px border per side (outerWidth - innerWidth 8,
// outerHeight - innerHeight 91), for the system one. Real Chrome 154 maximized
// measures 0 and 87 on both macOS and Windows, and so does the system frame
// once openbox leaves the window undecorated (ops/docker/Dockerfile).
var stockChromePrefs = []struct {
	path  []string
	value bool
}{
	{[]string{"payments", "can_make_payment_enabled"}, true},
	{[]string{"credentials_enable_service"}, true},
	{[]string{"credentials_enable_autosignin"}, true},
	{[]string{"autofill", "credit_card_enabled"}, true},
	{[]string{"bookmark_bar", "show_on_all_tabs"}, false},
	{[]string{"enable_a_ping"}, true},
	{[]string{"browser", "custom_chrome_frame"}, false},
}

// setStockChromePrefs writes each stockChromePrefs entry that is absent, merging
// into existing nested maps. A present value is left alone: Chrome only writes
// one when it was set in the browser, and that choice is the user's. Reports
// whether it changed anything.
func setStockChromePrefs(prefs map[string]any) bool {
	changed := false
	for _, p := range stockChromePrefs {
		parent, ok := prefs, true
		for _, key := range p.path[:len(p.path)-1] {
			if parent[key] == nil {
				parent[key] = map[string]any{}
			}
			if parent, ok = parent[key].(map[string]any); !ok {
				break
			}
		}
		leaf := p.path[len(p.path)-1]
		if !ok {
			continue
		}
		if _, set := parent[leaf]; set {
			continue
		}
		parent[leaf] = p.value
		changed = true
	}
	return changed
}

func randSeed() int {
	// A fingerprint seed, not a security token; math/rand mirrors the oracle.
	return rand.IntN(90000) + 10000 //nolint:gosec // non-cryptographic seed
}

// ---------------------------------------------------------------------------
// Default launcher (os/exec)
// ---------------------------------------------------------------------------

func defaultLauncher() launcher {
	return launcher{
		allocPort: newSequentialPortAllocator(),
		start:     startChrome,
		waitReady: waitForCDP,
	}
}

// cdpReadyTimeout is how long a started Chrome gets to answer on CDP. Generous
// because it only ever runs out on a browser that is alive and still starting -
// one that exits ends the wait early (see spawn) - and failing a slow start
// costs the client far more than waiting it out.
const cdpReadyTimeout = 30 * time.Second

var errNoFreePorts = errors.New("no free ports available for Chrome CDP")

func newSequentialPortAllocator() func() (int, error) {
	var mu sync.Mutex
	next := basePort
	return func() (int, error) {
		mu.Lock()
		defer mu.Unlock()
		var lc net.ListenConfig
		for range 100 {
			port := next
			next++
			l, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			if err != nil {
				continue
			}
			_ = l.Close()
			return port, nil
		}
		return 0, errNoFreePorts
	}
}

func startChrome(binary string, args []string) (processHandle, error) {
	// context.Background, not any request context: the pool owns Chrome's
	// lifecycle (signalTerm/kill), so the process must outlive the HTTP request
	// that launched it.
	cmd := exec.CommandContext(context.Background(), binary, args...)
	cmd.Env = chromeEnv(os.Environ(), args)
	cmd.Stdout = nil
	cmd.Stderr = os.Stderr
	// Chrome gets its own process group so a group-wide SIGTERM does not reach
	// it. The image runs `tini -g`, which forwards the stop signal to the whole
	// group: Chrome died in the same instant as the daemon, and the shutdown
	// state capture - the thing that saves a login Chrome has not flushed to its
	// profile yet - found a dead browser every time ("connection refused" on the
	// loopback CDP). The daemon owns Chrome's lifecycle; it terminates it after
	// the capture. A Ctrl+C on a bare-metal daemon works the same way, and if the
	// daemon is killed outright the container's PID namespace takes Chrome with
	// it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err //nolint:wrapcheck
	}
	h := &osProcess{cmd: cmd, done: make(chan struct{})}
	pid := cmd.Process.Pid
	go func() {
		werr := cmd.Wait()
		h.mu.Lock()
		h.exited = true
		intentional := h.intentional
		h.mu.Unlock()
		// running() turns false with the browser process, so nothing hands out a
		// dead browser; done (wait, waitExit) waits for the helpers too, so no
		// relaunch or profile delete runs under a helper still writing into it.
		drainProcessGroup(pid)
		close(h.done)
		logChromeExit(pid, werr, intentional)
	}()
	return h, nil
}

// chromeEnv sets TZ, LANGUAGE and LANG from the last --fingerprint-timezone and
// --fingerprint-locale, as Chrome reads them, because on Linux the environment is
// the only way in: patch 0032 moves ICU's zone but libc-formatted times such as
// document.lastModified read TZ, and Chrome ignores --lang.
// Every Chrome process matches LANGUAGE, ahead of an inherited LC_ALL, to a locale
// it ships, as it matches a Windows user's (en-AU gives en-GB, de-DE gives de), and
// makes that Intl's default and the language of validationMessage in every
// renderer, worker and out-of-process frame, attached or not.
func chromeEnv(base, args []string) []string {
	var tz, locale string
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--fingerprint-timezone="); ok {
			tz = v
		}
		if v, ok := strings.CutPrefix(a, "--fingerprint-locale="); ok {
			locale = v
		}
	}
	// os/exec keeps only the last value of a repeated key, so an appended entry
	// overrides the inherited one.
	env := slices.Clone(base)
	if tz != "" {
		env = append(env, "TZ="+tz)
	}
	if locale != "" {
		env = append(env, "LANGUAGE="+locale, "LANG="+strings.ReplaceAll(locale, "-", "_")+".UTF-8")
	}
	return env
}

// groupDrainTimeout is how long Chrome's helpers get to exit on their own once
// the browser process has.
const (
	groupDrainTimeout = 2 * time.Second
	groupDrainPoll    = 50 * time.Millisecond
)

// drainProcessGroup holds a Chrome's exit until the rest of its process group -
// renderers, the network service, the GPU process - is gone too, killing any
// helper that outlives groupDrainTimeout. The browser process exiting is not the
// end of the writes into its profile: a helper finishing a flush after the reap
// had already removed the dir recreated Default/ around one stray temp file,
// stranding a stub dir per unlucky seed (4 of ~150 reaped seeds).
func drainProcessGroup(pgid int) {
	deadline := time.Now().Add(groupDrainTimeout)
	killed := false
	for syscall.Kill(-pgid, 0) == nil {
		if time.Now().After(deadline) {
			if killed {
				logWarn("Chrome process group %d outlived SIGKILL - its profile may be deleted under a helper", pgid)
				return
			}
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			killed = true
			deadline = time.Now().Add(groupDrainTimeout)
		}
		time.Sleep(groupDrainPoll)
	}
}

// logChromeExit surfaces WHY a Chrome process ended - without it the exit is
// discarded and a browser that vanishes looks like nothing happened. A Chrome
// the pool did not signal (intentional==false) that exits is a real event:
// a crash exits via signal; an *unexpected clean exit* (code 0, no signal) is
// the fingerprint of something closing the last tab out from under it. Correlate
// pid with the "launching Chrome"/"Chrome ready" lines to recover seed and port.
func logChromeExit(pid int, werr error, intentional bool) {
	if intentional {
		return // pool-initiated signalTerm/kill (idle reap, shutdown, relaunch)
	}
	var ee *exec.ExitError
	switch {
	case werr == nil:
		logWarn("Chrome exited UNEXPECTEDLY (pid=%d, code=0, no signal) - a client likely closed its last tab", pid)
	case errors.As(werr, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			logWarn("Chrome CRASHED (pid=%d, killed by %s)", pid, ws.Signal())
		} else {
			logWarn("Chrome exited UNEXPECTEDLY (pid=%d, code=%d)", pid, ee.ExitCode())
		}
	default:
		logWarn("Chrome exit unobservable (pid=%d): %v", pid, werr)
	}
}

func waitForCDP(ctx context.Context, port int) bool {
	deadline := time.Now().Add(cdpReadyTimeout)
	delay := 100 * time.Millisecond
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port) + "/json/version"
	client := &http.Client{Timeout: time.Second}
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err == nil {
			resp, err := client.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return true
				}
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Second)
	}
	return false
}

type osProcess struct {
	cmd         *exec.Cmd
	mu          sync.Mutex
	done        chan struct{}
	exited      bool
	intentional bool // pool signalled SIGTERM/kill; distinguishes a stop from a crash
}

func (o *osProcess) running() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.exited
}

func (o *osProcess) signalTerm() error {
	o.mu.Lock()
	o.intentional = true
	o.mu.Unlock()
	return o.cmd.Process.Signal(syscall.SIGTERM) //nolint:wrapcheck
}

func (o *osProcess) kill() error {
	o.mu.Lock()
	o.intentional = true
	o.mu.Unlock()
	// Chrome leads its own process group (see startChrome), so kill the GROUP: a
	// browser that had to be forced down would otherwise leave its zygote, GPU
	// and renderer helpers behind, and they are no longer in the group the
	// container's init signals.
	if pid := o.cmd.Process.Pid; pid > 0 {
		if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
			return nil
		}
	}
	return o.cmd.Process.Kill() //nolint:wrapcheck
}

func (o *osProcess) wait(timeout time.Duration) bool {
	select {
	case <-o.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (o *osProcess) waitExit() <-chan struct{} { return o.done }

func (o *osProcess) pid() int { return o.cmd.Process.Pid }
