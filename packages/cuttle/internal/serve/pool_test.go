package serve

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/glim-sh/cuttle/internal/cdp"
	"github.com/glim-sh/cuttle/internal/fingerprint"
)

var errFakeNoFile = errors.New("no such file")

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

type fakeProcess struct {
	mu     sync.Mutex
	alive  bool
	termed bool
	killed bool
	done   chan struct{}
}

func newFakeProcess() *fakeProcess { return &fakeProcess{alive: true, done: make(chan struct{})} }

func (f *fakeProcess) running() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.alive
}

func (f *fakeProcess) signalTerm() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.termed = true
	f.alive = false
	f.closeDoneLocked()
	return nil
}

func (f *fakeProcess) kill() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = true
	f.alive = false
	f.closeDoneLocked()
	return nil
}

func (f *fakeProcess) wait(time.Duration) bool   { return true }
func (f *fakeProcess) waitExit() <-chan struct{} { return f.done }
func (f *fakeProcess) pid() int                  { return 4242 }

// crash simulates Chrome dying on its own - an exit the pool did not initiate and
// that Chrome did not choose (a signal, a non-zero status).
func (f *fakeProcess) crash() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alive = false
	f.closeDoneLocked()
}

// closeLastTab simulates a person closing the browser's last tab in the viewer:
// Chrome quits itself, cleanly, without the pool asking.
func (f *fakeProcess) closeLastTab() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alive = false
	f.closeDoneLocked()
}

func (f *fakeProcess) closeDoneLocked() {
	select {
	case <-f.done:
	default:
		close(f.done)
	}
}

func (f *fakeProcess) terminated() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.termed || f.killed
}

type fakeLauncher struct {
	port    int
	mu      sync.Mutex
	started [][]string
	procs   []*fakeProcess
}

func (f *fakeLauncher) toLauncher() launcher {
	return launcher{
		allocPort: func() (int, error) { return f.port, nil },
		start: func(_ string, args []string) (processHandle, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.started = append(f.started, args)
			p := newFakeProcess()
			f.procs = append(f.procs, p)
			return p, nil
		},
		waitReady: func(context.Context, int) bool { return true },
	}
}

func (f *fakeLauncher) lastArgs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.started) == 0 {
		return nil
	}
	return f.started[len(f.started)-1]
}

func (f *fakeLauncher) launchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.procs)
}

func newTestPool(t *testing.T, cfg serveConfig, l launcher) *chromePool {
	t.Helper()
	cfg.dataDir = t.TempDir()
	cfg.headless = true
	// Most tests drive named seeds, which only pool mode admits; the session-mode
	// tests set cfg.mode explicitly.
	if cfg.mode == "" {
		cfg.mode = modePool
	}
	pool := newChromePool(cfg, "/fake/chrome", nil, l, fingerprint.GeoResolver{})
	// Default to a CDP state seam whose extract fails, so lifecycle triggers
	// (disconnect/shutdown capture, launch re-inject) never reach chromedp against
	// a fake launcher's dead port NOR persist a snapshot into the test's TempDir
	// after the test ends. Tests that assert on captured state install their own
	// fake with a result.
	pool.state = (&fakeStateOps{err: errFakeNoExtract}).toStateOps()
	return pool
}

// ---------------------------------------------------------------------------
// Pool behavior
// ---------------------------------------------------------------------------

func TestGetOrLaunchDefaultProxyInheritance(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{proxy: "http://bob:secret@proxy.example:8080"}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatalf("getOrLaunch: %v", err)
	}
	if inst.proxy != "http://bob:secret@proxy.example:8080" {
		t.Errorf("instance proxy=%q (should inherit server default with creds)", inst.proxy)
	}
	if !slices.Contains(fl.lastArgs(), "--proxy-server=http://proxy.example:8080") {
		t.Errorf("chrome args missing cred-stripped proxy-server: %v", fl.lastArgs())
	}
	// The credentials must NOT reach the argv (answered over CDP instead).
	for _, a := range fl.lastArgs() {
		if strings.Contains(a, "secret") {
			t.Errorf("credentials leaked into argv: %q", a)
		}
	}
}

// A direct-egress seed has no proxy to confine WebRTC to, so the policy flags
// must stay off: they would be a behavioral difference no real browser shows.
func TestGetOrLaunchNoWebRTCPolicyWithoutProxy(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())

	if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"}); err != nil {
		t.Fatalf("getOrLaunch: %v", err)
	}
	for _, a := range fl.lastArgs() {
		if strings.Contains(a, "webrtc-ip-handling-policy") {
			t.Errorf("unproxied seed must not pin a WebRTC policy: %q", a)
		}
	}
}

var errNoExitIP = errors.New("no exit ip")

// webrtcSwitch returns the --fingerprint-webrtc-ip arg Chrome would see, or "".
func webrtcSwitch(args []string) string {
	got := ""
	for _, a := range args {
		if a == "--fingerprint-webrtc-ip" || strings.HasPrefix(a, "--fingerprint-webrtc-ip=") {
			got = a
		}
	}
	return got
}

// The presence of --fingerprint-webrtc-ip forces WebRTC to one loopback
// <uuid>.local host candidate plus TURN over TCP or TLS through the proxy,
// overriding any policy; its value is never read, so no case depends on an
// exit-IP lookup (every one fails here, as behind a fail-closed gateway). A
// proxied seed without the switch keeps the fail-closed policy flags. The
// fingerprint golden does not cover these flags (they are appended in
// getOrLaunch, not in BuildArgs), so this is their only tripwire.
func TestGetOrLaunchForcedWebRTCReplacesPolicy(t *testing.T) {
	t.Parallel()
	const proxy = "http://p.example:8080"
	failClosed := []string{
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--fingerprint-webrtc-no-local-dns",
	}
	callerPolicy := "--webrtc-ip-handling-policy=default"
	cases := []struct {
		name       string
		cfg        serveConfig
		req        connectRequest
		wantSwitch string
		wantPolicy bool
	}{
		{"default proxy", serveConfig{proxy: proxy}, connectRequest{seed: "s1"}, "--fingerprint-webrtc-ip", false},
		{"proxied geoip", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, geoip: true}, "--fingerprint-webrtc-ip", false},
		{"proxied without geoip", serveConfig{}, connectRequest{seed: "s1", proxy: proxy}, "", true},
		{"proxied auto", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, extraArgs: []string{"--fingerprint-webrtc-ip=auto"}}, "--fingerprint-webrtc-ip", false},
		{"proxied pinned ip", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, extraArgs: []string{"--fingerprint-webrtc-ip=203.0.113.7"}}, "--fingerprint-webrtc-ip=203.0.113.7", false},
		{"proxied value is not parsed", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, extraArgs: []string{"--fingerprint-webrtc-ip=bogus"}}, "--fingerprint-webrtc-ip=bogus", false},
		{"proxied caller policy", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, geoip: true, extraArgs: []string{callerPolicy}}, "", false},
		{"direct", serveConfig{}, connectRequest{seed: "s1"}, "--fingerprint-webrtc-ip", false},
		{"direct pinned tz auto", serveConfig{}, connectRequest{seed: "s1", timezone: "Europe/Berlin", extraArgs: []string{"--fingerprint-webrtc-ip=auto"}}, "--fingerprint-webrtc-ip", false},
		{"direct caller policy", serveConfig{}, connectRequest{seed: "s1", extraArgs: []string{callerPolicy}}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fl := &fakeLauncher{port: 5100}
			pool := newTestPool(t, c.cfg, fl.toLauncher())
			pool.geo = fingerprint.GeoResolver{ExitIP: func(string) (string, error) { return "", errNoExitIP }}
			if _, err := pool.getOrLaunch(context.Background(), c.req); err != nil {
				t.Fatalf("getOrLaunch: %v", err)
			}
			args := fl.lastArgs()
			if got := webrtcSwitch(args); got != c.wantSwitch {
				t.Errorf("webrtc switch=%q, want %q: %v", got, c.wantSwitch, args)
			}
			for _, flag := range failClosed {
				if got := slices.Contains(args, flag); got != c.wantPolicy {
					t.Errorf("%s present=%v, want %v: %v", flag, got, c.wantPolicy, args)
				}
			}
		})
	}
}

// countingGeo stubs both geo lookups - the exit-IP echo and the geo DB - and
// counts them.
type countingGeo struct {
	mu        sync.Mutex
	exit, db  int
	exitIP    string
	exitIPErr error
}

func (g *countingGeo) resolver() fingerprint.GeoResolver {
	return fingerprint.GeoResolver{
		ExitIP: func(string) (string, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.exit++
			return g.exitIP, g.exitIPErr
		},
		DBPath: func() string {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.db++
			return ""
		},
	}
}

func (g *countingGeo) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exit, g.db
}

// The server default proxy has no connection to ask for geoip, so its geo must
// follow it; a per-connection proxy keeps geoip as the caller's opt-in.
func TestDefaultProxyResolvesGeo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cfg     serveConfig
		req     connectRequest
		wantGeo bool
	}{
		{"default proxy, pool", serveConfig{proxy: "http://p.example:8080"}, connectRequest{seed: "s1"}, true},
		{"default proxy, session", serveConfig{mode: modeSession, proxy: "http://p.example:8080"}, connectRequest{}, true},
		{"connection proxy without geoip", serveConfig{}, connectRequest{seed: "s1", proxy: "http://p.example:8080"}, false},
		{"connection proxy overrides default", serveConfig{proxy: "http://d.example:8080"}, connectRequest{seed: "s1", proxy: "http://p.example:8080"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fl := &fakeLauncher{port: 5100}
			pool := newTestPool(t, c.cfg, fl.toLauncher())
			geo := &countingGeo{exitIP: "203.0.113.7"}
			pool.geo = geo.resolver()
			if _, err := pool.getOrLaunch(context.Background(), c.req); err != nil {
				t.Fatalf("getOrLaunch: %v", err)
			}
			if exit, _ := geo.counts(); (exit > 0) != c.wantGeo {
				t.Errorf("geo lookups=%d, want geo resolved=%v", exit, c.wantGeo)
			}
		})
	}
}

// --fingerprint-webrtc-ip carries no address, so a launch whose timezone and
// locale are both pinned has nothing to look up: no exit-IP request (behind a
// fail-closed gateway, a refused one) and no geo DB, proxied or direct. A direct
// seed fills only a missing timezone, so a pinned timezone alone suffices there.
func TestPinnedGeoSkipsExitIPLookup(t *testing.T) {
	t.Parallel()
	const proxy = "http://p.example:8080"
	cases := []struct {
		name string
		cfg  serveConfig
		req  connectRequest
	}{
		{"default proxy", serveConfig{proxy: proxy, defaultTimezone: "Europe/Berlin", defaultLocale: "de-DE"}, connectRequest{seed: "s1"}},
		{"default proxy, session", serveConfig{mode: modeSession, proxy: proxy, defaultTimezone: "Europe/Berlin", defaultLocale: "de-DE"}, connectRequest{}},
		{"connection proxy with geoip", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, geoip: true, timezone: "Europe/Berlin", locale: "de-DE"}},
		{"connection proxy with auto", serveConfig{}, connectRequest{seed: "s1", proxy: proxy, timezone: "Europe/Berlin", locale: "de-DE", extraArgs: []string{"--fingerprint-webrtc-ip=auto"}}},
		{"direct", serveConfig{}, connectRequest{seed: "s1", timezone: "Europe/Berlin", locale: "de-DE"}},
		{"direct, timezone only", serveConfig{}, connectRequest{seed: "s1", timezone: "Europe/Berlin"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fl := &fakeLauncher{port: 5100}
			pool := newTestPool(t, c.cfg, fl.toLauncher())
			geo := &countingGeo{exitIP: "203.0.113.7"}
			pool.geo = geo.resolver()
			if _, err := pool.getOrLaunch(context.Background(), c.req); err != nil {
				t.Fatalf("getOrLaunch: %v", err)
			}
			if exit, db := geo.counts(); exit != 0 || db != 0 {
				t.Errorf("exit-ip lookups=%d geo db lookups=%d, want 0 and 0", exit, db)
			}
			args := fl.lastArgs()
			if got := webrtcSwitch(args); got != "--fingerprint-webrtc-ip" {
				t.Errorf("webrtc switch=%q, want the bare switch: %v", got, args)
			}
			if !slices.Contains(args, "--fingerprint-timezone=Europe/Berlin") {
				t.Errorf("pinned timezone lost: %v", args)
			}
		})
	}
}

func TestDirectEgressGeoLookupsAreCached(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())
	geo := &countingGeo{exitIPErr: errNoExitIP}
	pool.geo = geo.resolver()
	launch := func(req connectRequest) {
		t.Helper()
		if _, err := pool.getOrLaunch(context.Background(), req); err != nil {
			t.Fatalf("getOrLaunch: %v", err)
		}
	}
	wantCalls := func(want int) {
		t.Helper()
		if exit, _ := geo.counts(); exit != want {
			t.Fatalf("egress lookups=%d, want %d", exit, want)
		}
	}

	launch(connectRequest{seed: "fail1"})
	launch(connectRequest{seed: "fail2"})
	wantCalls(1) // a failure is negative-cached

	geo.mu.Lock()
	geo.exitIP, geo.exitIPErr = "198.51.100.4", nil
	geo.mu.Unlock()
	pool.directGeoMu.Lock()
	pool.directGeoUntil = time.Time{}
	pool.directGeoMu.Unlock()
	launch(connectRequest{seed: "ok1"})
	launch(connectRequest{seed: "ok2"})
	wantCalls(2)
	// The stub has no geo DB, so the IP resolves to no timezone, which is
	// retried after the short TTL.
	pool.directGeoMu.Lock()
	ttl := time.Until(pool.directGeoUntil)
	pool.directGeoMu.Unlock()
	if ttl > directGeoFailTTL {
		t.Errorf("an ip without a timezone is cached for %v, want at most %v", ttl, directGeoFailTTL)
	}

	pool.directGeoMu.Lock()
	pool.directGeoUntil = time.Now().Add(-time.Second)
	pool.directGeoMu.Unlock()
	launch(connectRequest{seed: "ok3"})
	wantCalls(3) // an expired entry is re-resolved
}

func TestGetOrLaunchExplicitProxyOverridesDefault(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{proxy: "http://default:pw@def.example:8080"}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1", proxy: "socks5://per.example:1080"})
	if err != nil {
		t.Fatalf("getOrLaunch: %v", err)
	}
	if inst.proxy != "socks5://per.example:1080" {
		t.Errorf("per-connection proxy should win, got %q", inst.proxy)
	}
}

func TestGetOrLaunchInvalidSeed(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())

	_, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "bad seed!"})
	var le *launchError
	if !errors.As(err, &le) || le.status != http.StatusBadRequest {
		t.Fatalf("want 400 launchError, got %v", err)
	}
	if fl.launchCount() != 0 {
		t.Errorf("invalid seed must not launch a process")
	}
}

func TestGetOrLaunchReuseFirstLaunchWins(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())

	a, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1", proxy: "http://ignored:1"})
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Errorf("second call should return the same running instance")
	}
	if fl.launchCount() != 1 {
		t.Errorf("launchCount=%d want 1 (first-launch wins)", fl.launchCount())
	}
	if a.proxy != "" {
		t.Errorf("first launch had no proxy; later proxy must be ignored, got %q", a.proxy)
	}
}

func TestProxyForLog(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"http://u:p@h.example:8080":                  "http://h.example:8080",
		"socks5://u:p@h.example:1080":                "socks5://h.example:1080",
		"http://h.example:8080":                      "http://h.example:8080",
		"http://u:p@h.example:bad":                   "<redacted>",
		"u:p@h.example:8080":                         "http://h.example:8080",
		"h.example:8080:u:p":                         "<redacted>",
		"http://user-region.us%3Bttl.10:p@h.ex:823/": "http://h.ex:823",
		"":                               "",
		"http://h.example:8080/?token=p": "http://h.example:8080",
	} {
		if got := proxyForLog(in); got != want {
			t.Errorf("proxyForLog(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultSeedAutoRelaunch(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{}) // reserved default seed
	if err != nil {
		t.Fatal(err)
	}
	if fl.launchCount() != 1 {
		t.Fatalf("launchCount=%d want 1", fl.launchCount())
	}

	// Chrome dies on its own; the pool did not initiate it, so the default seed
	// must self-heal.
	inst.process.(*fakeProcess).crash()

	var cur *chromeInstance
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pool.mu.Lock()
		cur = pool.processes[reservedSeed]
		pool.mu.Unlock()
		if cur != nil && cur != inst {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if cur == nil || cur == inst {
		t.Fatalf("default browser was not auto-relaunched (launchCount=%d)", fl.launchCount())
	}
}

// TestDefaultSeedRelaunchKeepsDownloads proves a browser death does not take the
// session's downloads with it. `cuttle pw` writes its --filename output into the
// default seed's download dir for `cuttle downloads` to pull, and the self-heal
// relaunch must reuse that profile dir instead of recreating an empty one.
func TestDefaultSeedRelaunchKeepsDownloads(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{})
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(downloadsDir(inst), "shot.png")
	if err = os.WriteFile(marker, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}

	inst.process.(*fakeProcess).crash()

	var cur *chromeInstance
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pool.mu.Lock()
		cur = pool.processes[reservedSeed]
		pool.mu.Unlock()
		if cur != nil && cur != inst {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if cur == nil || cur == inst {
		t.Fatalf("default browser was not relaunched (launchCount=%d)", fl.launchCount())
	}
	if cur.userDataDir != inst.userDataDir {
		t.Fatalf("relaunch moved the profile dir: %q -> %q", inst.userDataDir, cur.userDataDir)
	}
	if _, err = os.Stat(marker); err != nil {
		t.Fatalf("a download written before the browser died must survive the relaunch: %v", err)
	}
}

func TestNamedSeedNoAutoRelaunch(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	inst.process.(*fakeProcess).crash()

	time.Sleep(100 * time.Millisecond)
	if fl.launchCount() != 1 {
		t.Fatalf("named agent seed must not auto-relaunch (launchCount=%d)", fl.launchCount())
	}
}

// The session browser is shared, so a person closing its last tab is not allowed
// to take it away from the agents (or from themselves): the pool relaunches it,
// which is what turns "closed the last tab" into a fresh blank tab. Attached or
// not makes no difference - the proxy already keeps drivers from exiting it.
func TestCleanExitRelaunchesWhetherOrNotAClientIsAttached(t *testing.T) {
	t.Parallel()
	for _, attached := range []bool{false, true} {
		fl := &fakeLauncher{port: 5100}
		pool := newTestPool(t, serveConfig{mode: modeSession}, fl.toLauncher())

		inst, err := pool.getOrLaunch(context.Background(), connectRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if attached {
			pool.connect(reservedSeed)
		}
		inst.process.(*fakeProcess).closeLastTab()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && fl.launchCount() < 2 {
			time.Sleep(5 * time.Millisecond)
		}
		if fl.launchCount() != 2 {
			t.Fatalf("attached=%v: a hand-closed session browser must come back (launchCount=%d)", attached, fl.launchCount())
		}
	}
}

func TestDefaultSeedNoRelaunchOnShutdown(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession}, fl.toLauncher())

	if _, err := pool.getOrLaunch(context.Background(), connectRequest{}); err != nil {
		t.Fatal(err)
	}
	pool.shutdown() // intentional teardown terminates the default; it must NOT self-heal

	time.Sleep(100 * time.Millisecond)
	if fl.launchCount() != 1 {
		t.Fatalf("shutdown must not trigger auto-relaunch (launchCount=%d)", fl.launchCount())
	}
}

func TestIdleReap(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{idleTimeout: 30 * time.Millisecond}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	fp := inst.process.(*fakeProcess)

	pool.connect("s1")
	pool.disconnect("s1")

	// Reap removes the seed from the pool and SIGTERMs its process on separate,
	// non-atomic steps, so the terminate can lag the map removal under load.
	// Wait for BOTH before asserting, or the terminate check races the reap.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pool.mu.Lock()
		_, present := pool.processes["s1"]
		pool.mu.Unlock()
		if !present && fp.terminated() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	pool.mu.Lock()
	_, present := pool.processes["s1"]
	pool.mu.Unlock()
	if present {
		t.Fatal("idle process was not reaped")
	}
	if !fp.terminated() {
		t.Error("reaped process was not terminated (SIGTERM)")
	}
}

// TestIdleReapWithoutAnyClient covers a seed launched by HTTP discovery alone
// (GET /json/version?fingerprint=X) whose WebSocket never opens: no disconnect
// ever arms its timer, so it used to run - a whole Chrome - until shutdown.
func TestIdleReapWithoutAnyClient(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{idleTimeout: 30 * time.Millisecond}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	fp := inst.process.(*fakeProcess)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !fp.terminated() {
		time.Sleep(5 * time.Millisecond)
	}
	if !fp.terminated() {
		t.Fatal("a seed no client ever connected to was never reaped")
	}
}

// TestLaunchTimerWaitsOutTheReinject: the launch-time idle timer must not be
// running while the launch re-injects the seed's snapshot - a reap there would
// kill the browser under the inject and hand the caller a dead instance.
func TestLaunchTimerWaitsOutTheReinject(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{idleTimeout: 20 * time.Millisecond}, fl.toLauncher())
	if _, _, err := pool.store.put("s1", cookieState("c", "snap"), false, ""); err != nil {
		t.Fatal(err)
	}
	ops := pool.state
	ops.inject = func(context.Context, string, *cdp.StorageState, cdp.InjectOptions) error {
		time.Sleep(150 * time.Millisecond)
		return nil
	}
	pool.state = ops

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if inst.process.(*fakeProcess).terminated() {
		t.Fatal("the idle timer reaped the browser while its launch was still re-injecting")
	}
}

// TestLaunchTimerYieldsToAClient: the timer a fresh launch arms must not reap a
// browser a client connected to in the meantime.
func TestLaunchTimerYieldsToAClient(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	// Long enough that a descheduled test cannot lose the race to connect.
	pool := newTestPool(t, serveConfig{idleTimeout: 500 * time.Millisecond}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	pool.connect("s1")
	time.Sleep(time.Second)
	if inst.process.(*fakeProcess).terminated() {
		t.Fatal("the launch-time idle timer reaped a browser with a client attached")
	}
}

// TestRelaunchWaitsOutTheReap: a relaunch of a seed being reaped reuses its
// stable profile path, so it must wait for the reap to finish deleting that dir
// rather than start a browser inside it and have it deleted under it.
func TestRelaunchWaitsOutTheReap(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{idleTimeout: 100 * time.Millisecond}, fl.toLauncher())
	capturing := make(chan struct{}, 1)
	ops := pool.state
	ops.extract = func(context.Context, string, []string) (*cdp.StorageState, []string, error) {
		select {
		case capturing <- struct{}{}:
		default:
		}
		time.Sleep(300 * time.Millisecond)
		return cookieState("c", "v"), nil, nil
	}
	pool.state = ops

	if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"}); err != nil {
		t.Fatal(err)
	}
	<-capturing
	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	pool.connect("s1")
	time.Sleep(600 * time.Millisecond) // past the reap's delete
	if _, err := os.Stat(inst.userDataDir); err != nil {
		t.Fatalf("the relaunched seed's live profile dir was deleted by the reap before it: %v", err)
	}
}

// TestStaleReapSparesAHandedOutBrowser: an idle timer that fires while a launch
// holds the seed lock queues behind it. Once the launch re-arms the timer and
// hands the browser out, that queued reap must not tear it down before the
// client gets to connect.
func TestStaleReapSparesAHandedOutBrowser(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{idleTimeout: 150 * time.Millisecond}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	lock := pool.lockSeed("s1") // a getOrLaunch mid-flight
	time.Sleep(300 * time.Millisecond)
	pool.mu.Lock()
	pool.scheduleIdleLocked("s1") // what getOrLaunch's running path does before handing out
	pool.mu.Unlock()
	lock.Unlock()

	time.Sleep(50 * time.Millisecond) // well inside the re-armed timer
	if inst.process.(*fakeProcess).terminated() {
		t.Fatal("a reap queued behind the launch killed the browser it handed out")
	}
}

func TestNoReapWhenIdleTimeoutZero(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{idleTimeout: 0}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	pool.connect("s1")
	pool.disconnect("s1")

	time.Sleep(60 * time.Millisecond)
	pool.mu.Lock()
	_, present := pool.processes["s1"]
	pool.mu.Unlock()
	if !present {
		t.Fatal("process must not be reaped when idle-timeout is 0")
	}
	if inst.process.(*fakeProcess).terminated() {
		t.Error("process must stay alive with idle-timeout 0")
	}
}

func TestShutdownTerminatesAll(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())

	for _, seed := range []string{"a", "b", "c"} {
		if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: seed}); err != nil {
			t.Fatal(err)
		}
	}
	pool.shutdown()
	fl.mu.Lock()
	procs := slices.Clone(fl.procs)
	fl.mu.Unlock()
	for _, p := range procs {
		if !p.terminated() {
			t.Error("shutdown left a process running")
		}
	}
	pool.mu.Lock()
	n := len(pool.processes)
	pool.mu.Unlock()
	if n != 0 {
		t.Errorf("processes not cleared: %d", n)
	}
}

func TestEphemeralProfileDir(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{ephemeral: true}, fl.toLauncher())

	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	// Ephemeral dir is a fresh scratch under dataDir, not the stable seed path.
	if inst.userDataDir == pool.dataDir+"/s1" {
		t.Errorf("ephemeral dir should be a scratch path, got %q", inst.userDataDir)
	}
	if !strings.HasPrefix(inst.userDataDir, pool.dataDir) {
		t.Errorf("ephemeral dir %q not under dataDir %q", inst.userDataDir, pool.dataDir)
	}

	// A relaunch keeps a stable profile dir (see TestDefaultSeedRelaunchKeepsDownloads),
	// but an ephemeral one mints a fresh scratch dir, so the dead browser's must be
	// deleted or every crash leaks one.
	inst.process.(*fakeProcess).crash()
	next, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if next.userDataDir == inst.userDataDir {
		t.Fatalf("ephemeral relaunch reused the scratch dir %q", inst.userDataDir)
	}
	if _, err = os.Stat(inst.userDataDir); !os.IsNotExist(err) {
		t.Errorf("ephemeral scratch dir %q outlived its browser (err=%v)", inst.userDataDir, err)
	}
}

// ---------------------------------------------------------------------------
// HTTP endpoints against a fake CDP backend
// ---------------------------------------------------------------------------

// The Chrome passthrough is appended past BuildArgs' dedupe, so this is the only
// guard that keeps a VNC-mode --start-maximized from overriding the seed's
// coherent window size.
func TestDropMaximizeIfSized(t *testing.T) {
	t.Parallel()
	maximized := []string{"about:blank", "--start-maximized", "--test-type"}

	t.Run("dropped when the seed pins a window size", func(t *testing.T) {
		t.Parallel()
		got, dropped := dropMaximizeIfSized([]string{"--window-size=1366,720"}, maximized)
		if !dropped {
			t.Error("want dropped=true")
		}
		if slices.Contains(got, "--start-maximized") {
			t.Errorf("--start-maximized survived: %q", got)
		}
		if !slices.Contains(got, "--test-type") || !slices.Contains(got, "about:blank") {
			t.Errorf("unrelated passthrough args must survive: %q", got)
		}
	})

	t.Run("kept when no window size is pinned", func(t *testing.T) {
		t.Parallel()
		got, dropped := dropMaximizeIfSized([]string{"--fingerprint=abc"}, maximized)
		if dropped {
			t.Error("want dropped=false")
		}
		if !slices.Contains(got, "--start-maximized") {
			t.Errorf("--start-maximized must survive: %q", got)
		}
	})

	t.Run("caller slice not mutated", func(t *testing.T) {
		t.Parallel()
		global := slices.Clone(maximized)
		dropMaximizeIfSized([]string{"--window-size=800,600"}, global)
		if !slices.Equal(global, maximized) {
			t.Errorf("input mutated: %q", global)
		}
	})
}

type fakeCDP struct {
	server *httptest.Server
	port   int
}

func newFakeCDP(t *testing.T) *fakeCDP {
	t.Helper()
	f := &fakeCDP{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /json/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Browser":"Chrome/148","webSocketDebuggerUrl":"ws://127.0.0.1:` +
			strconv.Itoa(f.port) + `/devtools/browser/GUID123"}`))
	})
	mux.HandleFunc("GET /json/list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"page","webSocketDebuggerUrl":"ws://127.0.0.1:` +
			strconv.Itoa(f.port) + `/devtools/page/PAGE9","devtoolsFrontendUrl":"/devtools/inspector.html?ws=127.0.0.1:` +
			strconv.Itoa(f.port) + `/devtools/page/PAGE9"}]`))
	})
	mux.HandleFunc("GET /devtools/{path...}", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		c.SetReadLimit(-1)
		ctx := r.Context()
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"method":"CDP.greeting"}`))
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			// Answer the launch-path keep-alive tab creation like real Chrome; echo
			// everything else so the piping test can assert round-trips.
			var m struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(data, &m) == nil && m.Method == "Target.createTarget" {
				ack, _ := json.Marshal(map[string]any{"id": m.ID, "result": map[string]any{"targetId": "KEEPALIVE"}})
				_ = c.Write(ctx, websocket.MessageText, ack)
				continue
			}
			_ = c.Write(ctx, typ, append([]byte("echo:"), data...))
		}
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	u, err := url.Parse(f.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.port, _ = strconv.Atoi(u.Port())
	return f
}

func TestHandleJSONVersionHostRewrite(t *testing.T) {
	t.Parallel()
	cdp := newFakeCDP(t)
	fl := &fakeLauncher{port: cdp.port}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())
	m := &multiplexer{pool: pool, port: 9222}

	tests := []struct {
		name    string
		target  string
		host    string
		headers map[string]string
		want    string
	}{
		{
			name:   "seed rewrites to request host",
			target: "/json/version?fingerprint=seedX",
			host:   "myhost:1234",
			want:   "ws://myhost:1234/fingerprint/seedX/devtools/browser/GUID123",
		},
		{
			name:    "x-forwarded-host and https -> wss",
			target:  "/json/version?fingerprint=seedX",
			host:    "internal:9222",
			headers: map[string]string{"X-Forwarded-Host": "public.example", "X-Forwarded-Proto": "https"},
			want:    "wss://public.example/fingerprint/seedX/devtools/browser/GUID123",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			m.handleJSONVersion(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"webSocketDebuggerUrl":"`+tc.want+`"`) {
				t.Errorf("body=%s\nwant ws url %q", rec.Body.String(), tc.want)
			}
		})
	}

	t.Run("session mode: no seed uses default devtools path", func(t *testing.T) {
		sp := newTestPool(t, serveConfig{mode: modeSession}, (&fakeLauncher{port: cdp.port}).toLauncher())
		sm := &multiplexer{pool: sp, port: 9222}
		req := httptest.NewRequest(http.MethodGet, "/json/version", nil)
		req.Host = "10.1.2.3:9222"
		rec := httptest.NewRecorder()
		sm.handleJSONVersion(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if want := "ws://10.1.2.3:9222/devtools/browser/GUID123"; !strings.Contains(rec.Body.String(), `"webSocketDebuggerUrl":"`+want+`"`) {
			t.Errorf("body=%s\nwant ws url %q", rec.Body.String(), want)
		}
	})
}

func TestHandleJSONListHostRewrite(t *testing.T) {
	t.Parallel()
	cdp := newFakeCDP(t)
	fl := &fakeLauncher{port: cdp.port}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())
	m := &multiplexer{pool: pool, port: 9222}

	req := httptest.NewRequest(http.MethodGet, "/json/list?fingerprint=seedX", nil)
	req.Host = "myhost:1234"
	rec := httptest.NewRecorder()
	m.handleJSONList(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	want := "ws://myhost:1234/fingerprint/seedX/devtools/page/PAGE9"
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("body=%s\nwant %q", rec.Body.String(), want)
	}
}

// An unseeded connection must be refcounted under the key the POOL gives it, not
// under a guess. In pool mode with an operator default seed the instance lives
// under that seed, so counting the client against the reserved key left the idle
// reaper free to tear down a browser with a live driver attached.
func TestUnseededConnectionRefcountsTheSeedThePoolChose(t *testing.T) {
	t.Parallel()
	cdp := newFakeCDP(t)
	fl := &fakeLauncher{port: cdp.port}
	pool := newTestPool(t, serveConfig{mode: modePool, defaultSeed: "ops"}, fl.toLauncher())
	m := &multiplexer{pool: pool, port: 9222}

	front := httptest.NewServer(m.routes())
	t.Cleanup(front.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/devtools/browser/GUID123", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = client.Close(websocket.StatusNormalClosure, "") }()
	if _, _, rerr := client.Read(ctx); rerr != nil { // the fake backend's greeting: we are piped through
		t.Fatalf("read greeting: %v", rerr)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pool.mu.Lock()
		counted := pool.conns["ops"]
		reserved := pool.conns[reservedSeed]
		pool.mu.Unlock()
		if counted == 1 && reserved == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	t.Fatalf("conns = %v, want the client counted under \"ops\"", pool.conns)
}

// ---------------------------------------------------------------------------
// Bidirectional WebSocket frame piping through the multiplexer
// ---------------------------------------------------------------------------

func TestWSFramePipingBothWays(t *testing.T) {
	t.Parallel()
	cdp := newFakeCDP(t)
	fl := &fakeLauncher{port: cdp.port}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())
	m := &multiplexer{pool: pool, port: 9222}

	front := httptest.NewServer(m.routes())
	t.Cleanup(front.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http") + "/fingerprint/s1/devtools/browser/GUID123"
	client, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = client.Close(websocket.StatusNormalClosure, "") }()

	// cdp -> client: the fake backend pushes a greeting on connect.
	typ, data, err := client.Read(ctx)
	if err != nil {
		t.Fatalf("read greeting: %v", err)
	}
	if typ != websocket.MessageText || string(data) != `{"method":"CDP.greeting"}` {
		t.Fatalf("unexpected greeting: %q", data)
	}

	// client -> cdp -> client: our frame reaches Chrome and its reply comes back.
	if werr := client.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Browser.getVersion"}`)); werr != nil {
		t.Fatalf("write: %v", werr)
	}
	_, echo, err := client.Read(ctx)
	if err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(echo) != `echo:{"id":1,"method":"Browser.getVersion"}` {
		t.Errorf("echo=%q", echo)
	}

	// The live session is refcounted on the seed.
	pool.mu.Lock()
	conns := pool.conns["s1"]
	pool.mu.Unlock()
	if conns != 1 {
		t.Errorf("connections=%d want 1", conns)
	}
}

// TestSessionModeRefusesSeed is the one-browser-per-container invariant: in
// session mode a seeded connect is a 400, never a second Chrome.
func TestSessionModeRefusesSeed(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession}, fl.toLauncher())

	if _, err := pool.getOrLaunch(context.Background(), connectRequest{}); err != nil {
		t.Fatalf("unseeded connect in session mode: %v", err)
	}
	_, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "linkedin"})
	var le *launchError
	if !errors.As(err, &le) || le.status != http.StatusBadRequest || le.msg != msgSeedInSession {
		t.Fatalf("seeded connect in session mode: want 400 %q, got %v", msgSeedInSession, err)
	}
	if fl.launchCount() != 1 {
		t.Fatalf("session mode launched %d Chromes, want exactly 1", fl.launchCount())
	}
}

// TestPoolModeRequiresSeed closes the discovery leak: an unseeded request in
// pool mode is a 400 and never spawns the direct-egress reserved default.
func TestPoolModeRequiresSeed(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modePool}, fl.toLauncher())

	_, err := pool.getOrLaunch(context.Background(), connectRequest{})
	var le *launchError
	if !errors.As(err, &le) || le.status != http.StatusBadRequest || le.msg != msgSeedRequired {
		t.Fatalf("unseeded connect in pool mode: want 400 %q, got %v", msgSeedRequired, err)
	}
	if fl.launchCount() != 0 {
		t.Fatalf("unseeded pool-mode request launched a Chrome")
	}
	if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1"}); err != nil {
		t.Fatalf("seeded connect in pool mode: %v", err)
	}
	if pool.runningInstance(reservedSeed) != nil {
		t.Fatal("pool mode must never run the reserved default seed")
	}
}

// TestPoolModeOperatorDefaultSeed keeps --fingerprint meaningful in pool mode:
// an unseeded connect lands on the operator's named default, not the reserved one.
func TestPoolModeOperatorDefaultSeed(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modePool, defaultSeed: "ops"}, fl.toLauncher())
	if _, err := pool.getOrLaunch(context.Background(), connectRequest{}); err != nil {
		t.Fatal(err)
	}
	if pool.runningInstance("ops") == nil || pool.runningInstance(reservedSeed) != nil {
		t.Fatal("unseeded connect must key to the operator default seed")
	}
}

// readCookieControlsMode returns profile.cookie_controls_mode from a seeded
// profile, or -1 when the pref is absent.
func readCookieControlsMode(t *testing.T, userDataDir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(userDataDir, "Default", "Preferences"))
	if err != nil {
		t.Fatalf("read Preferences: %v", err)
	}
	var prefs struct {
		Profile struct {
			CookieControlsMode *int `json:"cookie_controls_mode"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(b, &prefs); err != nil {
		t.Fatalf("unmarshal Preferences: %v", err)
	}
	if prefs.Profile.CookieControlsMode == nil {
		return -1
	}
	return *prefs.Profile.CookieControlsMode
}

// The default has to be stock Chrome's kIncognitoOnly, because ungoogled's
// modify-default-prefs patch otherwise leaves every profile blocking third-party
// cookies - which breaks embedded SSO and silent token refresh.
func TestSeedProfileDefaultsCookieControlsMode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block bool
		want  int
	}{
		{"default allows third-party cookies", false, cookieControlsIncognitoOnly},
		{"flag blocks third-party cookies", true, cookieControlsBlockThirdParty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh := t.TempDir()
			seedProfileDefaults(fresh, tc.block)
			if got := readCookieControlsMode(t, fresh); got != tc.want {
				t.Errorf("fresh profile: cookie_controls_mode=%d, want %d", got, tc.want)
			}
		})
	}
}

// An existing profile must be reconciled on every launch (not only seeded once),
// and the merge must leave Chrome's own keys under "profile" alone - exit_type in
// particular, since clobbering it fakes a crash and pops session restore.
func TestSeedProfileDefaultsReconcilesExistingProfile(t *testing.T) {
	dir := t.TempDir()
	def := filepath.Join(dir, "Default")
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	prior := `{"profile":{"name":"keep me","exit_type":"Normal"}}`
	if err := os.WriteFile(filepath.Join(def, "Preferences"), []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}

	seedProfileDefaults(dir, false)
	if got := readCookieControlsMode(t, dir); got != cookieControlsIncognitoOnly {
		t.Errorf("existing profile: cookie_controls_mode=%d, want %d", got, cookieControlsIncognitoOnly)
	}
	b, _ := os.ReadFile(filepath.Join(def, "Preferences"))
	if !strings.Contains(string(b), "keep me") || !strings.Contains(string(b), "exit_type") {
		t.Errorf("sibling profile keys clobbered: %s", b)
	}

	// Flipping the flag on a profile that already carries the pref must update it.
	seedProfileDefaults(dir, true)
	if got := readCookieControlsMode(t, dir); got != cookieControlsBlockThirdParty {
		t.Errorf("after flag flip: cookie_controls_mode=%d, want %d", got, cookieControlsBlockThirdParty)
	}
}

// A profile already on the wanted mode must not be rewritten, so the daemon does
// not churn Preferences on every launch.
func TestSetCookieControlsModeIdempotent(t *testing.T) {
	prefs := map[string]any{}
	if !setCookieControlsMode(prefs, false) {
		t.Fatal("first write reported no change")
	}
	// Round-trip through JSON: the live path reads numbers back as float64.
	b, _ := json.Marshal(prefs)
	var roundTripped map[string]any
	if err := json.Unmarshal(b, &roundTripped); err != nil {
		t.Fatal(err)
	}
	if setCookieControlsMode(roundTripped, false) {
		t.Error("unchanged mode reported a rewrite")
	}
	// Same map, no round trip: the value is still the int the first call wrote.
	if setCookieControlsMode(prefs, false) {
		t.Error("unchanged mode reported a rewrite on an in-memory profile")
	}
}

// Ungoogled re-registers these defaults away from stock Chrome, so a cuttle
// profile writes stock values - into a fresh profile and into an existing one
// that lacks them - while a value set in the browser (here the bookmark bar
// turned on, next to a sibling key) survives untouched.
func TestSeedProfileDefaultsStockChromePrefs(t *testing.T) {
	want := `{"autofill":{"credit_card_enabled":true},` +
		`"bookmark_bar":{"show_on_all_tabs":false},` +
		`"credentials_enable_autosignin":true,"credentials_enable_service":true,` +
		`"enable_a_ping":true,` +
		`"payments":{"can_make_payment_enabled":true}}`
	read := func(dir string) map[string]any {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "Default", "Preferences"))
		if err != nil {
			t.Fatalf("read Preferences: %v", err)
		}
		var prefs map[string]any
		if err := json.Unmarshal(b, &prefs); err != nil {
			t.Fatal(err)
		}
		return prefs
	}
	pick := func(prefs map[string]any) string {
		out := map[string]any{}
		for _, k := range []string{"autofill", "bookmark_bar", "credentials_enable_autosignin", "credentials_enable_service", "enable_a_ping", "payments"} {
			out[k] = prefs[k]
		}
		b, _ := json.Marshal(out)
		return string(b)
	}

	fresh := t.TempDir()
	seedProfileDefaults(fresh, false)
	if got := pick(read(fresh)); got != want {
		t.Errorf("fresh profile:\n got %s\nwant %s", got, want)
	}

	existing := t.TempDir()
	def := filepath.Join(existing, "Default")
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	prior := `{"bookmark_bar":{"show_on_all_tabs":true,"keep":1}}`
	if err := os.WriteFile(filepath.Join(def, "Preferences"), []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	seedProfileDefaults(existing, false)
	got := read(existing)
	bar, _ := got["bookmark_bar"].(map[string]any)
	if bar["show_on_all_tabs"] != true || bar["keep"] != float64(1) {
		t.Errorf("user-set bookmark_bar overridden: %v", bar)
	}
	if got["credentials_enable_service"] != true {
		t.Errorf("existing profile missing stock prefs: %v", got)
	}
	if setStockChromePrefs(got) {
		t.Error("a fully seeded profile reported a rewrite")
	}
}

var updatePrefs = flag.Bool("update", false, "regenerate testdata/fresh-profile-prefs.json")

// testdata/fresh-profile-prefs.json is the Preferences seedProfileDefaults writes
// into a new profile, minus the path-bound download pin. The detect harness
// (packages/browser/benches/detect.py) seeds its throwaway profile from it, so it
// measures the prefs the daemon launches with instead of ungoogled's defaults.
// Regenerate with `just parity-golden`.
func TestFreshProfilePrefsSnapshot(t *testing.T) {
	dir := t.TempDir()
	seedProfileDefaults(dir, false)
	b, err := os.ReadFile(filepath.Join(dir, "Default", "Preferences"))
	if err != nil {
		t.Fatal(err)
	}
	var prefs map[string]any
	if err = json.Unmarshal(b, &prefs); err != nil {
		t.Fatal(err)
	}
	delete(prefs, "download")
	delete(prefs, "savefile")
	got, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "fresh-profile-prefs.json")
	if *updatePrefs {
		if err = os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v - run `just parity-golden`", err)
	}
	if string(got) != string(want) {
		t.Errorf("fresh-profile Preferences drifted from %s - run `just parity-golden` and review:\n got %s\nwant %s", path, got, want)
	}
}

// A Preferences that exists but cannot be read must never fall through to the
// fresh-profile branch: that would replace a real Chrome profile with the
// defaults document, dropping exit_type and every site permission with it. The
// write is atomic (temp file + rename), and rename only needs the directory to be
// writable - so an unreadable Preferences really is reachable by the clobber.
func TestSeedProfileDefaultsLeavesUnreadablePreferences(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the permission bits this test relies on")
	}
	dir := t.TempDir()
	def := filepath.Join(dir, "Default")
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	prefsPath := filepath.Join(def, "Preferences")
	prior := `{"profile":{"name":"keep me","exit_type":"Normal"}}`
	if err := os.WriteFile(prefsPath, []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(prefsPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(prefsPath, 0o600) })

	seedProfileDefaults(dir, false)

	if err := os.Chmod(prefsPath, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatalf("read Preferences: %v", err)
	}
	if string(got) != prior {
		t.Fatalf("unreadable Preferences was overwritten: %s", got)
	}
}

// TestColdLaunchesAreBounded: a burst of distinct seeds must not cold-start
// every Chrome at once - unbounded, they starved each other past the readiness
// wait and most of the burst came back "Chrome failed to start".
func TestColdLaunchesAreBounded(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	l := fl.toLauncher()
	var mu sync.Mutex
	inFlight, peak := 0, 0
	l.waitReady = func(context.Context, int) bool {
		mu.Lock()
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		return true
	}
	pool := newTestPool(t, serveConfig{}, l)
	limit := cap(pool.launchSlots)

	var wg sync.WaitGroup
	for i := range limit * 3 {
		wg.Go(func() {
			if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "burst" + strconv.Itoa(i)}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if peak > limit {
		t.Fatalf("%d Chromes cold-started at once, want at most %d", peak, limit)
	}
	if fl.launchCount() != limit*3 {
		t.Fatalf("launched %d, want every one of the %d queued seeds", fl.launchCount(), limit*3)
	}
}

// TestReadinessWaitEndsWhenChromeExits: the long readiness deadline is only safe
// because a Chrome that dies during startup ends the wait at once.
func TestReadinessWaitEndsWhenChromeExits(t *testing.T) {
	t.Parallel()
	fl := &fakeLauncher{port: 5100}
	l := fl.toLauncher()
	start := l.start
	l.start = func(bin string, args []string) (processHandle, error) {
		h, err := start(bin, args)
		go h.(*fakeProcess).crash()
		return h, err
	}
	l.waitReady = func(ctx context.Context, _ int) bool {
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
		return false
	}
	pool := newTestPool(t, serveConfig{}, l)
	began := time.Now()
	if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "dies"}); err == nil {
		t.Fatal("a Chrome that exited during startup must fail the launch")
	}
	if waited := time.Since(began); waited > 2*time.Second {
		t.Fatalf("launch waited %s on a Chrome that had already exited", waited)
	}
}

// TestStartChromeSetsPersonaEnv: the process startChrome spawns sees the persona's
// TZ, LANGUAGE and LANG exactly once each, over the values the daemon inherited.
func TestStartChromeSetsPersonaEnv(t *testing.T) {
	t.Setenv("TZ", "UTC")
	t.Setenv("LANGUAGE", "fr")
	t.Setenv("LANG", "C.UTF-8")
	dump := filepath.Join(t.TempDir(), "env")
	// The "browser" writes its environment to $0; the persona flags ride after it.
	h, err := startChrome("/bin/sh", []string{
		"-c", `env > "$0"`, dump,
		"--fingerprint-timezone=Europe/Berlin", "--fingerprint-locale=de-DE",
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.waitExit():
	case <-time.After(10 * time.Second):
		t.Fatal("exit never reported")
	}
	out, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(out), "\n")
	for _, want := range []string{"TZ=Europe/Berlin", "LANGUAGE=de-DE", "LANG=de_DE.UTF-8"} {
		key, _, _ := strings.Cut(want, "=")
		got := slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.HasPrefix(l, key+"=") })
		if !slices.Equal(got, []string{want}) {
			t.Errorf("browser saw %s entries %v, want exactly %s", key, got, want)
		}
	}
}

// TestChromeExitWaitsForItsHelpers: a Chrome counts as exited only once its whole
// process group is gone. A helper still flushing into the profile after the
// browser process exited recreated Default/ behind the reap's delete.
func TestChromeExitWaitsForItsHelpers(t *testing.T) {
	t.Parallel()
	// The "browser" exits at once and leaves a helper behind in its group.
	h, err := startChrome("/bin/sh", []string{"-c", "sleep 30 & exit 0"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.waitExit():
	case <-time.After(10 * time.Second):
		t.Fatal("exit never reported")
	}
	if err := syscall.Kill(-h.pid(), 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("exit reported while the process group still has members (kill -0 = %v)", err)
	}
}

func TestBoundSessionSeeds(t *testing.T) {
	pool := newTestPool(t, serveConfig{mode: modeSession}, (&fakeLauncher{port: 5100}).toLauncher())
	names := map[string]bool{"alpha": true, "main": true, "state": true, "logs": true, "../bad": true, "disabled": false}
	pool.SetBoundSeeds(names)
	delete(names, "alpha")
	for _, name := range []string{"", "main", "alpha"} {
		key, err := pool.seedKeyFor(name)
		want := reservedSeed
		if name == "alpha" {
			want = name
		}
		if err != nil || key != want {
			t.Fatalf("%q: %q, %v", name, key, err)
		}
	}
	for _, name := range []string{"state", "logs", "../bad", "disabled", "__default__", "other"} {
		if _, err := pool.seedKeyFor(name); err == nil {
			t.Fatalf("admitted %q", name)
		}
	}
	pool.SetBoundSeeds(nil)
	if _, err := pool.seedKeyFor("alpha"); err == nil {
		t.Fatal("removed seed admitted")
	}
}

func TestBoundSeedLifecycle(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(strconv.FormatBool(shutdown), func(t *testing.T) {
			fl := &fakeLauncher{port: 5100}
			pool := newTestPool(t, serveConfig{mode: modeSession, keepProfile: true, idleTimeout: time.Hour}, fl.toLauncher())
			pool.SetBoundSeeds(map[string]bool{"alpha": true})
			ops := &fakeStateOps{result: cookieState("login", "sample")}
			pool.state = ops.toStateOps()
			calls := 0
			pool.afterLaunch = func(key string) {
				if key != "alpha" {
					t.Errorf("hook key %s", key)
				}
				calls++
			}
			inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha"})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatal("launch hook missing")
			}
			seed, err := os.ReadFile(filepath.Join(pool.dataDir, "alpha.seed"))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(fl.lastArgs(), "--fingerprint="+strings.TrimSpace(string(seed))) {
				t.Fatal("persisted fingerprint not used")
			}
			if shutdown {
				pool.shutdown()
			} else {
				reapBoundSeed(t, pool)
			}
			if inst.process.running() {
				t.Fatal("seed survived teardown")
			}
			if !pool.store.isSupervised("alpha") {
				t.Fatal("capture lacks supervised mark")
			}
			pool.SetBoundSeeds(nil)
			if !pool.supervised("alpha") {
				t.Fatal("unbound capture lost supervision")
			}
			reloaded := newStateStore(pool.dataDir)
			if !reloaded.isSupervised("alpha") {
				t.Fatal("supervised mark not persisted")
			}
			if !shutdown {
				pool.SetBoundSeeds(map[string]bool{"alpha": true})
				if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha"}); err != nil {
					t.Fatal(err)
				}
				if ops.injectCount() != 1 {
					t.Fatal("capture not restored")
				}
				if !slices.Contains(fl.lastArgs(), "--fingerprint="+strings.TrimSpace(string(seed))) {
					t.Fatal("fingerprint changed")
				}
				pool.shutdown()
			}
		})
	}
}

func reapBoundSeed(t *testing.T, pool *chromePool) {
	t.Helper()
	const key = "alpha"
	pool.mu.Lock()
	timer := pool.idleTimers[key]
	if timer != nil {
		timer.Stop()
	}
	pool.mu.Unlock()
	if timer == nil {
		t.Fatal("missing idle timer")
	}
	pool.idleReap(key, &timer)
}

func TestBoundSeedIdlePins(t *testing.T) {
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession, idleTimeout: time.Hour}, fl.toLauncher())
	defer pool.shutdown()
	pool.SetBoundSeeds(map[string]bool{"alpha": true})
	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	pool.SetBusyCheck(func(key string) bool { return pool.runningInstance(key) != nil })
	reapBoundSeed(t, pool)
	if !inst.process.running() {
		t.Fatal("busy seed reaped")
	}
	pool.SetBusyCheck(func(key string) bool {
		if _, leaseErr := pool.leases.acquire(key, "test", ""); leaseErr != nil {
			t.Error(leaseErr)
		}
		return false
	})
	reapBoundSeed(t, pool)
	if !inst.process.running() {
		t.Fatal("lease acquired during busy check ignored")
	}
	pool.leases.forceRelease("alpha", "test")
	pool.SetBusyCheck(nil)
	held, err := pool.leases.acquire("alpha", "test", "")
	if err != nil {
		t.Fatal(err)
	}
	reapBoundSeed(t, pool)
	if !inst.process.running() {
		t.Fatal("leased seed reaped")
	}
	pool.leases.release("alpha", held.token)
	pool.SetBusyCheck(func(key string) bool { pool.connect(key); return false })
	reapBoundSeed(t, pool)
	if !inst.process.running() {
		t.Fatal("connection during busy check ignored")
	}
	pool.SetBusyCheck(nil)
	pool.disconnect("alpha")
	reapBoundSeed(t, pool)
	if inst.process.running() {
		t.Fatal("unpinned seed not reaped")
	}
	if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "main"}); err != nil {
		t.Fatal(err)
	}
	pool.mu.Lock()
	pending := pool.idleTimers[reservedSeed] != nil
	pool.mu.Unlock()
	if pending {
		t.Fatal("main got idle timer")
	}
}

func TestBoundCaptureUnbindBeforeExtract(t *testing.T) {
	pool := newTestPool(t, serveConfig{mode: modeSession, keepProfile: true, idleTimeout: time.Hour}, (&fakeLauncher{port: 5100}).toLauncher())
	defer pool.shutdown()
	pool.SetBoundSeeds(map[string]bool{"alpha": true})
	pool.state = (&fakeStateOps{result: cookieState("login", "sample")}).toStateOps()
	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	mu := pool.captureMu("alpha")
	mu.Lock()
	done := make(chan struct{})
	go func() { reapBoundSeed(t, pool); close(done) }()
	// Removal from the process table precedes the capture lock, after supervision is selected.
	deadline := time.Now().Add(2 * time.Second)
	for pool.runningInstance("alpha") != nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	selected := pool.runningInstance("alpha") == nil
	pool.SetBoundSeeds(nil)
	mu.Unlock()
	<-done
	if !selected {
		t.Fatal("reaper did not reach capture")
	}
	if inst.process.running() || !pool.supervised("alpha") {
		t.Fatal("unbinding before capture lost supervision")
	}
	if !newStateStore(pool.dataDir).isSupervised("alpha") {
		t.Fatal("supervised mark not persisted")
	}
}

func TestBoundCaptureUnbindDuringExtract(t *testing.T) {
	pool := newTestPool(t, serveConfig{mode: modeSession, keepProfile: true}, (&fakeLauncher{port: 5100}).toLauncher())
	pool.SetBoundSeeds(map[string]bool{"alpha": true})
	inst, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	pool.state.extract = func(context.Context, string, []string) (*cdp.StorageState, []string, error) {
		pool.SetBoundSeeds(nil)
		return cookieState("login", "sample"), nil, nil
	}
	pool.shutdown()
	if inst.process.running() || !pool.store.isSupervised("alpha") {
		t.Fatal("unbinding during capture lost supervision")
	}
}

func TestBoundConcurrentLaunchAndReap(t *testing.T) {
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession, idleTimeout: time.Hour, defaultTimezone: "UTC", defaultLocale: "en-US"}, fl.toLauncher())
	defer pool.shutdown()
	pool.SetBoundSeeds(map[string]bool{"alpha": true})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha", timezone: "Europe/Paris", locale: "fr-FR", extraArgs: []string{"--fingerprint=override"}})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if fl.launchCount() != 1 {
		t.Fatal("concurrent first use launched multiple browsers")
	}
	inst := pool.runningInstance("alpha")
	if inst.timezone != "UTC" || inst.locale != "en-US" || slices.Contains(fl.lastArgs(), "--fingerprint=override") {
		t.Fatal("session settings overridden")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	pool.SetBusyCheck(func(string) bool { close(entered); <-release; return false })
	reaped := make(chan struct{})
	go func() { reapBoundSeed(t, pool); close(reaped) }()
	<-entered
	launched := make(chan *chromeInstance)
	go func() {
		next, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "alpha"})
		if err != nil {
			t.Error(err)
		}
		launched <- next
	}()
	close(release)
	<-reaped
	next := <-launched
	pool.SetBusyCheck(nil)
	if next == nil || next == inst || !next.process.running() || inst.process.running() {
		t.Fatal("launch/reap did not serialize")
	}
	if fl.launchCount() != 2 {
		t.Fatal("unexpected relaunch count")
	}
}

// Seeds left main alone: its first launch still takes the connection's params.
func TestSessionMainKeepsConnectionParams(t *testing.T) {
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{mode: modeSession, defaultTimezone: "UTC", defaultLocale: "en-US"}, fl.toLauncher())
	defer pool.shutdown()
	inst, err := pool.getOrLaunch(context.Background(), connectRequest{timezone: "Europe/Paris", locale: "fr-FR"})
	if err != nil {
		t.Fatal(err)
	}
	if inst.timezone != "Europe/Paris" || inst.locale != "fr-FR" {
		t.Fatalf("main dropped its params: tz=%q locale=%q", inst.timezone, inst.locale)
	}
}

// TestChromeEnvSetsPersonaTZAndLocale: Chrome runs with TZ set to the zone its
// --fingerprint-timezone names and LANGUAGE/LANG to the locale its
// --fingerprint-locale names (the last of each, as Chrome reads them), overriding
// any inherited value, so libc-formatted local times agree with the persona's Date
// and Intl and validationMessage follow the persona's language.
func TestChromeEnvSetsPersonaTZAndLocale(t *testing.T) {
	base := []string{"PATH=/usr/bin", "TZ=UTC", "LANG=C.UTF-8", "LANGUAGE=fr", "LC_ALL=C.UTF-8", "HOME=/root"}
	baseCopy := slices.Clone(base)
	args := []string{
		"--no-first-run",
		"--fingerprint-timezone=Europe/Paris", "--fingerprint-locale=de-DE",
		"--lang=en-AU", "--fingerprint-timezone=America/New_York", "--fingerprint-locale=en-AU",
	}
	env := chromeEnv(base, args)
	// os/exec passes only the last entry of a repeated key (see TestStartChromeSetsPersonaEnv).
	effective := func(key string) string {
		var last string
		for _, kv := range env {
			if strings.HasPrefix(kv, key+"=") {
				last = kv
			}
		}
		return last
	}
	for key, want := range map[string]string{
		"TZ":       "TZ=America/New_York",
		"LANGUAGE": "LANGUAGE=en-AU",
		"LANG":     "LANG=en_AU.UTF-8",
		// Chrome reads LANGUAGE ahead of LC_ALL, so libc keeps what it inherited.
		"LC_ALL": "LC_ALL=C.UTF-8",
	} {
		if got := effective(key); got != want {
			t.Errorf("%s resolves to %q, want %s", key, got, want)
		}
	}
	if !slices.Contains(env, "PATH=/usr/bin") || !slices.Contains(env, "HOME=/root") {
		t.Fatalf("env lost the inherited entries: %v", env)
	}
	if !slices.Equal(base, baseCopy) {
		t.Fatalf("chromeEnv modified its base: %v", base)
	}
	if got := chromeEnv(base, []string{"--no-first-run", "--lang=de-DE"}); !slices.Equal(got, base) {
		t.Fatalf("env without persona zone or locale flags = %v, want the base unchanged", got)
	}
}

// The launch argv carries the connection's zone and locale in the flags chromeEnv
// reads, so a renamed flag cannot silently drop the persona's environment.
func TestLaunchArgsFeedChromeEnv(t *testing.T) {
	fl := &fakeLauncher{port: 5100}
	pool := newTestPool(t, serveConfig{}, fl.toLauncher())
	defer pool.shutdown()
	if _, err := pool.getOrLaunch(context.Background(), connectRequest{seed: "s1", timezone: "Europe/Berlin", locale: "de-DE"}); err != nil {
		t.Fatal(err)
	}
	env := chromeEnv(nil, fl.lastArgs())
	for _, want := range []string{"TZ=Europe/Berlin", "LANGUAGE=de-DE", "LANG=de_DE.UTF-8"} {
		if !slices.Contains(env, want) {
			t.Errorf("env %v lacks %s", env, want)
		}
	}
}
