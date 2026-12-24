// Package serve implements `cuttle serve`, the in-container CDP multiplexer:
// one stealth Chrome process per fingerprint seed, all fronted on one port,
// with per-connection fingerprint routing. It is a faithful port of the Python
// cuttle serve daemon plus a server-level default proxy and ephemeral profile
// dirs.
package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/glim-sh/cuttle/internal/cli"
	"github.com/glim-sh/cuttle/internal/fingerprint"
)

func init() { cli.AddCommand(newServeCmd()) }

// logger is the daemon's structured logger: a one-line human-readable TextHandler
// on stderr. The logInfo/logWarn/logError shims keep the daemon's many
// printf-style, fully-formatted call sites terse while slog owns the level prefix
// and timestamp (replacing the old hand-rolled "INFO "+format prefixing).
var logger = slog.New(newLogHandler(slog.NewTextHandler(os.Stderr, nil)))

func logInfo(format string, args ...any)  { logger.Info(fmt.Sprintf(format, args...)) } //nolint:gosec // TextHandler quotes newlines
func logWarn(format string, args ...any)  { logger.Warn(fmt.Sprintf(format, args...)) } //nolint:gosec // TextHandler quotes newlines
func logError(format string, args ...any) { logger.Error(fmt.Sprintf(format, args...)) }

const (
	defaultPort    = 9222
	basePort       = 5100
	terminateGrace = 5 * time.Second
	// The stop path runs these two in sequence, so they are budgeted against ONE
	// ceiling: the grace the runtimes give us before SIGKILL (`cuttle down` uses
	// docker stop -t 15; k8s defaults to 30s). Their sum must stay under the
	// smaller of those, with room for the SIGTERM-then-grace teardown of the
	// browsers themselves.
	//
	// shutdownGrace lets in-flight HTTP requests finish. Short on purpose: the
	// long-lived CDP sockets are hijacked, so http.Server.Shutdown does not wait
	// on them, and what is left is a handful of sub-second JSON handlers.
	shutdownGrace = 3 * time.Second
	// shutdownCaptureBudget bounds the final state capture across ALL seeds
	// together (they run concurrently). Cancelling it aborts the in-flight
	// extracts; each browser is still stopped with SIGTERM and its own grace.
	shutdownCaptureBudget = 8 * time.Second
	// After a failed launch a seed enters a cooldown before it will be respawned,
	// so a browser that cannot start (a broken image, no display) throttles to one
	// attempt per backoff window instead of respawning on every inbound poll. The
	// window grows per consecutive failure up to launchBackoffMax.
	launchBackoffStep = 2 * time.Second
	launchBackoffMax  = 30 * time.Second
	reservedSeed      = fingerprint.ReservedSeed
	proxyEnv          = "CUTTLE_PROXY"
	ephemeralEnv      = "CUTTLE_EPHEMERAL"
	idleTimeoutEnv    = "CUTTLE_IDLE_TIMEOUT"
	hostEnv           = "CUTTLE_HOST"
	modeEnv           = "CUTTLE_MODE"
	keepProfileEnv    = "CUTTLE_KEEP_PROFILE"
	screenEnv         = "CUTTLE_SCREEN"
	dataDirEnv        = "CUTTLE_DATA_DIR"
	readHeaderLimit   = 10 * time.Second
)

// Session mode defaults to main and admits principal-bound seeds. Pool mode
// requires a seed or configured default, preventing accidental direct-egress launches.
type serveMode string

const (
	modeSession serveMode = "session"
	modePool    serveMode = "pool"
)

var (
	errIdleTimeoutNegative = errors.New("--idle-timeout must be greater than or equal to 0")
	errInvalidDefaultSeed  = errors.New("invalid --fingerprint seed")
	errInvalidMode         = errors.New(`--mode must be "session" or "pool"`)
	errSessionDefaultSeed  = errors.New("--fingerprint needs --mode=pool: session mode always runs the reserved default seed")
)

func validSeed(seed string) bool {
	return fingerprint.ValidSeed(seed)
}

// serveConfig holds the parsed cuttle serve flags.
type serveConfig struct {
	remote          remoteConfig
	mode            serveMode
	port            int
	headless        bool
	dataDir         string
	defaultSeed     string
	defaultLocale   string
	defaultTimezone string
	idleTimeout     time.Duration
	screen          string // "WxH" from the persona table; "" = per seed
	keepProfile     bool
	proxy           string
	ephemeral       bool
	humanize        bool
	allowContexts   bool

	allowOnionSelfSigned bool

	// blockThirdPartyCookies re-blocks third-party cookies. Off by default: a
	// cuttle profile matches stock Chrome, which allows them outside incognito.
	blockThirdPartyCookies bool
}

// serveEnv maps a serve flag to its CUTTLE_* env fallback (flag > env > default).
// --headless is intentionally absent: the image always passes it explicitly, so
// it has no env override.
var serveEnv = map[string]string{
	"allow-onion-self-signed":   "CUTTLE_ALLOW_ONION_SELF_SIGNED",
	"remote-listen":             "CUTTLE_REMOTE_LISTEN",
	"public-url":                "CUTTLE_PUBLIC_URL",
	"principals-file":           "CUTTLE_PRINCIPALS_FILE",
	"viewer-upstream":           "CUTTLE_VIEWER_UPSTREAM",
	"trust-network-peers":       "CUTTLE_TRUST_NETWORK_PEERS",
	"mode":                      modeEnv,
	"port":                      "CUTTLE_PORT",
	"data-dir":                  dataDirEnv,
	"idle-timeout":              idleTimeoutEnv,
	"screen":                    screenEnv,
	"proxy":                     proxyEnv,
	"ephemeral":                 ephemeralEnv,
	"keep-profile":              keepProfileEnv,
	"humanize":                  "CUTTLE_HUMANIZE",
	"allow-context-creation":    "CUTTLE_ALLOW_CONTEXT_CREATION",
	"block-third-party-cookies": "CUTTLE_BLOCK_THIRD_PARTY_COOKIES",
	keyFingerprint:              "CUTTLE_FINGERPRINT",
	"fingerprint-locale":        "CUTTLE_FINGERPRINT_LOCALE",
	"fingerprint-timezone":      "CUTTLE_FINGERPRINT_TIMEZONE",
}

func newServeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "serve [flags] [-- chrome-flags...]",
		Short:  "Run the in-container CDP multiplexer (image entrypoint)",
		Hidden: true, // the image entrypoint, not a user verb
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, passthrough, err := parseServe(cmd, args)
			if err != nil {
				return err
			}
			return run(cmd.Context(), cfg, passthrough)
		},
	}
	f := cmd.Flags()
	f.String("remote-listen", "", "authenticated remote HTTP listen address (disabled when empty)")
	f.String("public-url", "", "public HTTPS origin for remote links")
	f.String("principals-file", "", "file of principal names and SHA-256 bearer hashes")
	f.String("viewer-upstream", "unix:/tmp/cuttle-viewer/viewer.sock", "the viewer the remote listener serves at /: unix:/socket/path or a loopback http://host:port")
	f.Bool("trust-network-peers", false, "on the remote listener, serve the viewer and raw CDP (/json, /devtools) without a credential to any peer outside the pod; only safe when the remote port is reachable solely through an authenticated ingress")
	f.String("mode", string(modeSession), `"session" (default): main browser plus principal-bound ?fingerprint= seeds; "pool": one browser per ?fingerprint= seed, which every connection must carry`)
	f.Int("port", defaultPort, "CDP listen port")
	f.String("data-dir", "", "per-seed profile storage dir (default: /data in a container, else the XDG data dir)")
	f.String("idle-timeout", "", `seconds before an idle seed closes (session default: 900, main stays up; pool default: off); "0" = off`)
	f.String("screen", "", "screen size the browser claims and is sized to, WxH from the persona's table ("+strings.Join(fingerprint.ScreenOptions(), ", ")+"); session mode defaults to the largest, pool mode to one per seed")
	f.String("proxy", "", "default proxy URL applied to every seed")
	f.Bool("ephemeral", false, "use a fresh scratch profile dir per session (nothing persists)")
	f.Bool("keep-profile", false, "preserve per-seed profile dirs across sessions")
	f.Bool("allow-onion-self-signed", false, "accept TLS certificate errors only for .onion hosts (requires trusted Tor routing)")
	f.Bool("humanize", true, "rewrite CDP Input events into human-like motion (curved, Fitts-timed mouse; skewed timing) so interactions defeat behavioral detection; on by default, disable with --humanize=false or CUTTLE_HUMANIZE=0")
	f.Bool("allow-context-creation", false, "let drivers call Target.createBrowserContext instead of rejecting it; for stacks whose browser.newContext() is not optional. Identity is a launch flag, so every context still inherits the seed's fingerprint/proxy/geo")
	f.Bool("block-third-party-cookies", false, "block third-party cookies. Off by default so a seed matches stock Chrome, which allows them outside incognito; embedded SSO, silent token refresh and some payment/captcha challenges need them. Turn on for a privacy-hardened profile, accepting that those flows may load but never finish")
	f.String(keyFingerprint, "", "default fingerprint seed when a connection omits ?fingerprint=")
	f.String("fingerprint-locale", "", "default locale for the default seed")
	f.String("fingerprint-timezone", "", "default timezone for the default seed")
	// Config only, never forwarded to Chrome: Chrome reads any --headless=<x>,
	// including --headless=false, as a request for headless mode, which silently
	// turned the image's headed-on-Xvfb launch windowless.
	f.Bool("headless", true, "run Chrome headless (the image runs headed on Xvfb via --headless=false)")
	return cmd
}

// parseServe resolves the daemon config from flags (with CUTTLE_* env fallback)
// and splits off the Chrome passthrough, which is strictly whatever follows `--`.
func parseServe(cmd *cobra.Command, args []string) (serveConfig, []string, error) {
	passthrough := []string{}
	if n := cmd.ArgsLenAtDash(); n >= 0 {
		passthrough = args[n:]
	}
	cfg, err := serveConfigFromFlags(cmd.Flags())
	if err != nil {
		return serveConfig{}, nil, err
	}
	return cfg, passthrough, nil
}

// applyEnvFallback fills each flag not set on the command line from its CUTTLE_*
// env var, giving flag > env > default precedence without a config framework. A
// bool env keeps the historical lenient forms (1/true/yes/on).
func applyEnvFallback(fs *pflag.FlagSet) error {
	for name, env := range serveEnv {
		f := fs.Lookup(name)
		if f == nil || f.Changed {
			continue
		}
		v, ok := os.LookupEnv(env)
		if !ok || v == "" {
			continue
		}
		if f.Value.Type() == "bool" {
			v = strconv.FormatBool(parseBoolEnv(v))
		}
		if err := fs.Set(name, v); err != nil {
			return fmt.Errorf("env %s: %w", env, err)
		}
	}
	return nil
}

func serveConfigFromFlags(fs *pflag.FlagSet) (serveConfig, error) {
	if err := applyEnvFallback(fs); err != nil {
		return serveConfig{}, err
	}
	var remote remoteConfig
	remote.listen, _ = fs.GetString("remote-listen")
	remote.publicURL, _ = fs.GetString("public-url")
	remote.principalsFile, _ = fs.GetString("principals-file")
	remote.viewerUpstream, _ = fs.GetString("viewer-upstream")
	remote.trustNetworkPeers, _ = fs.GetBool("trust-network-peers")
	modeStr, _ := fs.GetString("mode")
	mode := serveMode(modeStr)
	if mode != modeSession && mode != modePool {
		return serveConfig{}, errInvalidMode
	}
	if err := remote.validate(mode); err != nil {
		return serveConfig{}, err
	}
	port, _ := fs.GetInt("port")
	headless, _ := fs.GetBool("headless")
	dataDir, _ := fs.GetString("data-dir")
	proxy, _ := fs.GetString("proxy")
	ephemeral, _ := fs.GetBool("ephemeral")
	humanize, _ := fs.GetBool("humanize")
	allowOnionSelfSigned, _ := fs.GetBool("allow-onion-self-signed")
	allowContexts, _ := fs.GetBool("allow-context-creation")
	blockThirdPartyCookies, _ := fs.GetBool("block-third-party-cookies")
	keepProfile, _ := fs.GetBool("keep-profile")
	seed, _ := fs.GetString(keyFingerprint)
	if seed != "" && mode == modeSession {
		return serveConfig{}, errSessionDefaultSeed
	}
	locale, _ := fs.GetString("fingerprint-locale")
	timezone, _ := fs.GetString("fingerprint-timezone")

	idle := time.Duration(0)
	if mode == modeSession {
		idle = 15 * time.Minute
	}
	if idleStr, _ := fs.GetString("idle-timeout"); idleStr != "" {
		d, err := parseIdleTimeout(idleStr)
		if err != nil {
			return serveConfig{}, err
		}
		idle = d
	}
	if dataDir == "" {
		dataDir = defaultDataDir(defaultEnvProbe())
	}
	screen, _ := fs.GetString("screen")
	if screen != "" {
		if err := fingerprint.ValidScreen(screen); err != nil {
			return serveConfig{}, fmt.Errorf("--screen: %w", err)
		}
	} else if mode == modeSession {
		screen = fingerprint.LargestScreen()
	}
	return serveConfig{
		remote:          remote,
		screen:          screen,
		mode:            mode,
		port:            port,
		headless:        headless,
		dataDir:         dataDir,
		defaultSeed:     seed,
		defaultLocale:   locale,
		defaultTimezone: timezone,
		idleTimeout:     idle,
		keepProfile:     keepProfile,
		proxy:           proxy,
		ephemeral:       ephemeral,
		humanize:        humanize,
		allowContexts:   allowContexts,

		allowOnionSelfSigned:   allowOnionSelfSigned,
		blockThirdPartyCookies: blockThirdPartyCookies,
	}, nil
}

func run(ctx context.Context, cfg serveConfig, passthrough []string) error {
	binary, err := fingerprint.EnsureBinary()
	if err != nil {
		return err
	}

	if cfg.defaultSeed != "" && !validSeed(cfg.defaultSeed) {
		return errInvalidDefaultSeed
	}

	closeLog := startFileLogging(cfg)
	defer closeLog()

	// An unseeded `cuttle pw` execs the bundled driver with this dir as its cwd. The exec
	// creates it too when missing, but `cuttle downloads` lists it from here on.
	_ = os.MkdirAll(driverDownloadsDir(cfg.dataDir), 0o700)

	pool := newChromePool(cfg, binary, passthrough, defaultLauncher(), fingerprint.NewGeoResolver())
	m := &multiplexer{
		pool: pool, port: cfg.port,
		humanize: cfg.humanize, allowContexts: cfg.allowContexts,
	}

	host := bindHost(defaultEnvProbe())
	if cfg.remote.listen != "" {
		host = "127.0.0.1"
	}
	httpServer := &http.Server{
		Addr:              net.JoinHostPort(host, strconv.Itoa(cfg.port)),
		Handler:           m.routes(),
		ReadHeaderTimeout: readHeaderLimit,
	}

	var rem *remote
	upstreamHost := "cuttle-" + newLeaseToken()
	if cfg.remote.listen != "" {
		rem, err = newRemote(m, cfg.remote, "http://127.0.0.1:"+strconv.Itoa(playwrightMCPPort)+"/mcp", upstreamHost, cdpBrowser{pool: pool})
		if err != nil {
			return err
		}
		defer rem.close()
		httpServer.Handler = refuseBrowserRequests(httpServer.Handler)
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	pool.baseCtx = ctx
	if rem != nil {
		wireSeeds(ctx, cfg, pool, rem)
		defer rem.mcp.children.close()
	}
	pool.startSupervisor(ctx)

	logInfo("CDP multiplexer starting on %s:%d", host, cfg.port)
	logSessionIdentity(cfg)
	warnWideBind(host, cfg.port)
	warnSmallShm(defaultEnvProbe())
	serveErr := make(chan error, 2)
	listen := func(srv *http.Server) {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}
	go listen(httpServer)
	var remoteServer *http.Server
	if rem != nil {
		remoteServer = rem.server()
		go rem.principals.watch(ctx, cfg.remote.principalsFile, rem.revoke)
		logInfo("remote listener starting on %s for %s", cfg.remote.listen, cfg.remote.publicURL)
		go listen(remoteServer)
	}

	select {
	case err := <-serveErr:
		pool.shutdown()
		return err
	case <-ctx.Done():
	}

	// Fail readiness first so a load balancer stops routing new attaches here
	// while the in-flight ones are allowed to finish; then close the listener.
	m.draining.Store(true)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	if remoteServer != nil {
		_ = remoteServer.Shutdown(shutdownCtx)
	}
	pool.shutdown()
	return nil
}

// wireSeeds connects the principal-bound seeds to the pool, the per-seed MCP
// children and the window handover. It runs before either listener accepts, so
// the first request already sees the bound seeds.
func wireSeeds(ctx context.Context, cfg serveConfig, pool *chromePool, rem *remote) {
	children := newChildTable(ctx, cfg.dataDir, cfg.port, pool.launch.allocPort)
	rem.mcp.children = children
	rem.principals.bindSeeds = pool.SetBoundSeeds
	pool.SetBoundSeeds(rem.principals.seeds())
	// One display shows every seed's window, so an open viewer pins whichever
	// seed is in front or holds the focus, not only the seed it was minted for.
	pool.SetBusyCheck(func(k string) bool {
		return rem.seedBusy(k) || children.busy(k) || (rem.viewing() && pool.onDisplay(k))
	})
	rem.raiseSeed = pool.raiseSeed
	// Must not run under pool.mu: getOrLaunch calls it after releasing it.
	pool.afterLaunch = func(_ string) { pool.restoreFrontSeed(ctx, "") }
	// A tab opened in front raises its seed's window too, over the one a person
	// may have been handed.
	pool.afterNewTab = func(seedKey string) { pool.restoreFrontSeed(ctx, seedKey) }
}

// logSessionIdentity states whether the session browser's identity outlives a
// relaunch, since a hand-written `docker run` that mounts a volume but omits
// CUTTLE_KEEP_PROFILE looks persistent and is not.
func logSessionIdentity(cfg serveConfig) {
	if cfg.mode != modeSession || cfg.ephemeral {
		return
	}
	if durableProfile(cfg.keepProfile, cfg.ephemeral) {
		logInfo("session profile is durable: the profile and its fingerprint seed persist in %s", cfg.dataDir)
		return
	}
	logInfo("session profile is disposable: each browser launch gets a new fingerprint seed under the same logins; "+
		"for a stable identity keep %s on a volume and set --keep-profile (CUTTLE_KEEP_PROFILE=1)", cfg.dataDir)
}

func parseBoolEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseIdleTimeout(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "0", "false", "off", "none", "disabled":
		return 0, nil
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, errors.New("invalid --idle-timeout value") //nolint:err113
	}
	if seconds < 0 {
		return 0, errIdleTimeoutNegative
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// envProbe abstracts the filesystem/env reads that drive container detection so
// they can be faked in tests.
type envProbe struct {
	stat     func(string) bool
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	homeDir  func() (string, error)
}

func defaultEnvProbe() envProbe {
	return envProbe{
		stat: func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		},
		getenv:   os.Getenv,
		readFile: os.ReadFile,
		homeDir:  os.UserHomeDir,
	}
}

// inContainer reports whether the process runs inside a container (docker,
// podman, or k8s/containerd). The plain-file markers /.dockerenv and
// /run/.containerenv are docker/podman-only and BOTH are absent under
// Kubernetes+containerd, which would silently pin the CDP listener to loopback
// and refuse every cross-pod client; the KUBERNETES_SERVICE_HOST env and the
// container cgroup close that gap.
func (e envProbe) inContainer() bool {
	if e.stat("/.dockerenv") || e.stat("/run/.containerenv") {
		return true
	}
	if e.getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	data, err := e.readFile("/proc/1/cgroup")
	if err != nil {
		return false
	}
	cgroup := string(data)
	for _, marker := range []string{"kubepods", "docker", "containerd", "crio"} {
		if strings.Contains(cgroup, marker) {
			return true
		}
	}
	return false
}

// bindHost binds 0.0.0.0 in a container so cross-pod/host clients can reach the
// multiplexer, and loopback-only on bare metal. CUTTLE_HOST overrides.
func bindHost(e envProbe) string {
	if h := e.getenv(hostEnv); h != "" {
		return h
	}
	if e.inContainer() {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

// warnWideBind surfaces what a non-loopback bind actually means, because the
// address alone does not say it. The CDP surface has NO authentication: /json/*
// answers any caller (and /json/version even launches a browser), and the
// WebSocket upgrade only screens browser Origins, which non-browser clients omit
// by design. So anything that can reach this port can drive the browser.
//
// The fix is deliberately NOT to bind loopback inside a container: Docker can
// only forward a published port to a process listening on 0.0.0.0 in the
// namespace, so that would break `docker run -p` outright. Constrain it on the
// host side instead, or override the bind with CUTTLE_HOST.
// Chrome needs a large /dev/shm or it dies under load. BaseChromeArgs carries
// --disable-dev-shm-usage so that never crashes us - Chrome falls back to /tmp -
// but in a container /tmp is usually the disk-backed overlay, so the fallback
// trades a crash for slow shared-memory I/O on every page. The Helm chart mounts
// a Memory emptyDir at /dev/shm and internal/backend/local.go passes
// --shm-size=2g precisely to avoid that; a hand-written `docker run` inherits
// Docker's 64MB default and gets neither.
//
// Say so at startup. The symptom otherwise shows up as unexplained slowness, or
// - for anything that launches Chrome WITHOUT our base args - as intermittent
// renderer death on heavy pages, which is a genuinely miserable thing to chase.
func warnSmallShm(e envProbe) {
	if !e.inContainer() {
		return
	}
	mounts, err := e.readFile("/proc/mounts")
	if err != nil {
		return
	}
	mb, ok := shmSizeMB(string(mounts))
	if !ok || mb >= 1024 {
		return
	}
	logWarn("/dev/shm is %dMB. cuttle passes --disable-dev-shm-usage so Chrome "+
		"will not crash, but shared memory falls back to /tmp, which is "+
		"disk-backed in most containers. Start the container with --shm-size=2g, "+
		"or mount an in-memory volume at /dev/shm.", mb)
}

// shmSizeMB reads the tmpfs size= option for /dev/shm out of /proc/mounts.
// Parsed rather than statfs'd so this stays pure Go and cross-compiles to
// Windows, where the file simply does not exist. Reports ok=false when the
// mount has no explicit size, which means the kernel default of half of RAM -
// not a value worth warning about.
func shmSizeMB(mounts string) (uint64, bool) {
	for line := range strings.SplitSeq(mounts, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "/dev/shm" {
			continue
		}
		for opt := range strings.SplitSeq(f[3], ",") {
			after, found := strings.CutPrefix(opt, "size=")
			if !found {
				continue
			}
			kb, err := strconv.ParseUint(strings.TrimSuffix(after, "k"), 10, 64)
			if err != nil {
				return 0, false
			}
			return kb / 1024, true
		}
	}
	return 0, false
}

func warnWideBind(host string, port int) {
	if isLoopbackHost(host) {
		return
	}
	logWarn("CDP is bound to %s:%d with no authentication - any client that can "+
		"reach this port can drive the browser. Publish it narrowly on the host "+
		"(-p 127.0.0.1:%d:%d), or set CUTTLE_HOST to bind elsewhere.",
		host, port, port, port)
}

func defaultDataDir(e envProbe) string {
	if e.inContainer() {
		return "/data"
	}
	if dir := e.getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "cuttle", "serve")
	}
	home, err := e.homeDir()
	if err != nil {
		return "/tmp/cuttle"
	}
	return filepath.Join(home, ".local", "share", "cuttle", "serve")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
