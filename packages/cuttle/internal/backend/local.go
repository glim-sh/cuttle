package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
)

const (
	containerCDPPort = "9222"
	containerVNCPort = "6080"
	// containerDataDir is the in-container profile dir (cuttle serve's default
	// data-dir in a container), shared with the k8s chart's dataDir so both docker
	// and k8s mount durable storage at the same path. The persistent named volume
	// mounts here so the default seed's Chrome profile outlives the container. It
	// must NOT be /tmp: the entrypoint touches /tmp/.X99-lock, which a volume there
	// would shadow.
	containerDataDir = "/data"
	shmSize          = "--shm-size=2g"
	stopGrace        = "15" // > cuttle serve's 5s Chrome drain, so the clean exit completes
	dockerRunSub     = "run"
	dockerNameFlag   = "--name"
	// portRangeSysctl matches the ephemeral range Windows and macOS bind from
	// (IANA 49152-65535): a page reads the port off every WebRTC ICE candidate,
	// and Linux's default 32768-60999 would give a desktop persona away.
	portRangeSysctl = "--sysctl=net.ipv4.ip_local_port_range=49152 65535"
	// runLabel marks a container with the `docker run` that created it, so a
	// failed run removes its own container and never another's by that name.
	runLabel = "cuttle.run"
)

// profileVolumeName is the stable, per-container Docker volume that backs the
// persistent profile. Deriving it from the container name keeps distinct
// contexts/containers from colliding, and reuses the SAME volume across
// up/recreate so the profile re-attaches. safeToken keeps it a valid volume name.
func profileVolumeName(containerName string) string {
	return "cuttle-" + safeToken(containerName) + "-profile"
}

// Local runs the browser in a docker container on this host. It is a faithful
// port of the Python cuttle CLI's docker lifecycle, so existing behavior does
// not regress when no config file is present.
type Local struct {
	runner  Runner
	name    string
	cdpPort int
	vncPort int
	image   string // resolved default image, used when StartOpts.Image is empty
	// portInUse probes whether a loopback host port is already bound; the real
	// backend wires hostPortInUse, tests leave it nil to skip the real bind.
	portInUse func(ctx context.Context, port int) error
}

func (l *Local) check() error {
	return requireExe(l.runner, dockerExe, "install Docker (or OrbStack) first.")
}

// dockerStatus returns the container's raw docker state ("running", "exited",
// "created", ...) or "" if the container does not exist.
func (l *Local) dockerStatus(ctx context.Context) (string, error) {
	return l.container().status(ctx)
}

// container wraps the docker argv to run it directly on this machine.
func (l *Local) container() containerHost {
	return containerHost{
		runner: l.runner,
		name:   l.name,
		label:  "docker",
		wrap:   func(args ...string) (string, []string) { return dockerExe, args },
	}
}

func (l *Local) State(ctx context.Context) (State, error) {
	if err := l.check(); err != nil {
		return "", err
	}
	status, err := l.dockerStatus(ctx)
	if err != nil {
		return "", err
	}
	// dockerStatus already folds a non-zero exit into an empty status.
	return dockerStatusState(status, 0), nil
}

// Start ensures the container is up, idempotently. A stopped container is
// restarted (profile preserved); a zombie (a run that died before a clean exit)
// is removed and re-run; --recreate forces a fresh container.
func (l *Local) Start(ctx context.Context, opts StartOpts) error {
	if err := l.check(); err != nil {
		return err
	}
	image := opts.Image
	if image == "" {
		image = l.image
	}
	if err := l.ensureHostPortsFree(ctx, opts.Recreate || opts.PurgeProfile); err != nil {
		return err
	}
	return l.container().start(ctx, l.cdpPort, l.vncPort, opts, image, l.portConflict)
}

// ensureHostPortsFree fails a (re)start whose published host ports are already
// held by a FOREIGN process. Docker Desktop rejects a colliding `-p` with "port
// already allocated" (handled downstream by portConflict), but OrbStack silently
// does NOT bind the port and does NOT error: the container starts, its CDP is
// unreachable on the host, and a probe of that port is answered by whatever else
// holds it - a stale cuttle, or another context's `ssh -L` tunnel - so `up` would
// falsely report ready against the wrong browser. Checking here catches both
// backends. A container already running legitimately owns its ports (idempotent
// up), so only a start that rebinds is checked. A rebuild of a running container
// checks every port but the ones that container holds itself, which its
// teardown frees - before that teardown, so a clash leaves it running.
func (l *Local) ensureHostPortsFree(ctx context.Context, rebuild bool) error {
	if l.portInUse == nil {
		return nil // not wired (a test literal); real backends set it in New
	}
	status, err := l.dockerStatus(ctx)
	if err != nil {
		return err
	}
	var held []int
	if status == string(StateRunning) {
		if !rebuild {
			return nil
		}
		if cdp, vnc, ok := discoverPorts(ctx, l.container()); ok {
			held = []int{cdp, vnc}
		}
	}
	for _, p := range []int{l.cdpPort, l.vncPort} {
		if slices.Contains(held, p) {
			continue
		}
		if perr := l.portInUse(ctx, p); perr != nil {
			return l.portConflict(perr)
		}
	}
	return nil
}

// hostPortInUse returns a non-nil error naming the port when it is already bound on
// loopback, so it cannot be published fresh.
func hostPortInUse(ctx context.Context, port int) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(loopbackHost, portStr(port)))
	if err != nil {
		return fmt.Errorf("port %d already bound: %w", port, err)
	}
	return ln.Close() //nolint:wrapcheck // close error on a probe listener is not actionable
}

// portConflict turns a host-port bind clash into an operator-facing remedy: the
// ports are this machine's, so --cdp-port/--vnc-port can dodge them. The holder is
// often not a container (an `ssh -L` tunnel for another cuttle context), so it
// points past `docker ps` too.
func (l *Local) portConflict(err error) error {
	return fmt.Errorf("host port %d (CDP) or %d (VNC) is already in use - another process holds it (another cuttle context's `ssh -L` tunnel, or a stale container). Stop it, switch context, or pass --cdp-port/--vnc-port to pick free ports\n%w",
		l.cdpPort, l.vncPort, err)
}

// containerHost drives the idempotent container state machine shared by the local
// and ssh backends. wrap maps a docker argv to the executable+argv that actually
// runs it - directly (`docker ...`) or over ssh (`ssh ... docker ...`) - and label
// prefixes error messages ("docker" / "remote docker").
type containerHost struct {
	runner Runner
	name   string
	label  string
	wrap   func(dockerArgs ...string) (string, []string)
}

// status returns the container's raw docker state ("running", "exited",
// "created", ...) or "" if the container does not exist.
func (h containerHost) status(ctx context.Context) (string, error) {
	name, full := h.wrap("inspect", "-f", "{{.State.Status}}", h.name)
	res, err := h.runner.Output(ctx, name, full...)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", nil
	}
	return strings.TrimSpace(res.Stdout), nil
}

// discoverPorts reads the container's CDP and VNC host ports, letting a caller
// target the instance without restating the ports chosen at `up`. A running
// container answers `docker port <name>` (every mapping in one call - one exec /
// one ssh round-trip). A stopped one publishes nothing, so its configured
// bindings are read instead: they are exactly what `docker start` rebinds. Both
// ports must resolve (cuttle always publishes both); ok=false otherwise.
func discoverPorts(ctx context.Context, h containerHost) (int, int, bool) {
	name, full := h.wrap("port", h.name)
	if res, err := h.runner.Output(ctx, name, full...); err == nil && res.Code == 0 {
		cdp, vnc := hostPortFor(res.Stdout, containerCDPPort), hostPortFor(res.Stdout, containerVNCPort)
		if cdp != 0 && vnc != 0 {
			return cdp, vnc, true
		}
	}
	name, full = h.wrap("inspect", "-f", "{{json .HostConfig.PortBindings}}", h.name)
	res, err := h.runner.Output(ctx, name, full...)
	if err != nil || res.Code != 0 {
		return 0, 0, false
	}
	var bindings map[string][]struct {
		HostPort string `json:"HostPort"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &bindings) != nil {
		return 0, 0, false
	}
	bound := func(containerPort string) int {
		for _, b := range bindings[containerPort+"/tcp"] {
			if p, err := strconv.Atoi(b.HostPort); err == nil && p > 0 {
				return p
			}
		}
		return 0
	}
	cdp, vnc := bound(containerCDPPort), bound(containerVNCPort)
	if cdp == 0 || vnc == 0 {
		return 0, 0, false
	}
	return cdp, vnc, true
}

// hostPortFor extracts the host port mapped to containerPort from `docker port`
// output, whose lines read "<cport>/tcp -> <host-ip>:<host-port>"; 0 if absent
// or unparseable.
func hostPortFor(dockerPortOutput, containerPort string) int {
	for line := range strings.SplitSeq(strings.TrimSpace(dockerPortOutput), "\n") {
		lhs, rhs, ok := strings.Cut(line, " -> ")
		if !ok || !strings.HasPrefix(strings.TrimSpace(lhs), containerPort+"/") {
			continue
		}
		rhs = strings.TrimSpace(rhs)
		if i := strings.LastIndexByte(rhs, ':'); i >= 0 {
			if p, err := strconv.Atoi(strings.TrimSpace(rhs[i+1:])); err == nil && p > 0 {
				return p
			}
		}
	}
	return 0
}

func (h containerHost) rm(ctx context.Context) {
	name, full := h.wrap("rm", "-f", h.name)
	_, _ = h.runner.Output(ctx, name, full...)
}

// stop gracefully stops a running container (`docker stop -t`), giving cuttle
// serve time to drain Chrome so the persistent profile (cookies, localStorage,
// IndexedDB) is flushed to the volume before the container is torn down. Used
// before a --recreate/--purge-profile teardown; a plain `docker rm -f` would
// SIGKILL Chrome and lose unflushed state. Best-effort.
func (h containerHost) stop(ctx context.Context) {
	name, full := h.wrap("stop", "-t", stopGrace, h.name)
	_, _ = h.runner.Output(ctx, name, full...)
}

// teardown gracefully stops a running container, then removes it. status is the
// container's current docker state so a non-running container skips the drain.
func (h containerHost) teardown(ctx context.Context, status string) {
	if status == string(StateRunning) {
		h.stop(ctx)
	}
	h.rm(ctx)
}

// volumeRm removes the persistent profile volume, best-effort. `docker volume rm`
// errors if the volume is still attached to a container, so callers remove the
// container first. A missing volume is not an error worth surfacing (the goal -
// no volume - already holds), so this ignores the exit code. No -f: podman's
// removes the containers using the volume first, which may be a concurrent up's.
func (h containerHost) volumeRm(ctx context.Context) {
	name, full := h.wrap("volume", "rm", profileVolumeName(h.name))
	_, _ = h.runner.Output(ctx, name, full...)
}

// docker runs a docker subcommand (its argv leads with the subcommand) and
// checks the exit code, labelling any failure with the host prefix.
func (h containerHost) docker(ctx context.Context, args ...string) error {
	name, full := h.wrap(args...)
	return runOK(ctx, h.runner, h.label+" "+args[0], name, full...)
}

// start is the state machine: running -> no-op; exited -> `docker start` (profile
// kept); a zombie ("created"/"dead" - no live host-port binding to restart into)
// -> rm + fresh run; --recreate -> rm + fresh run. A run that fails at network
// setup leaves a half-created container behind, so it is removed; a host-port
// clash is turned into the caller's remedy hint.
func (h containerHost) start(ctx context.Context, cdpPort, vncPort int, opts StartOpts, image string, conflict func(error) error) error {
	status, err := h.status(ctx)
	if err != nil {
		return err
	}
	// A rebuild's run would pull a missing image only after the teardown below,
	// so a pull that fails (offline, a mistyped --image) would leave nothing
	// running. Pulled first, it fails with the old container and profile intact.
	if opts.Recreate || opts.PurgeProfile {
		if err := h.ensureImage(ctx, image); err != nil {
			return err
		}
	}
	// --recreate (and --purge-profile, which implies it) tears the container down
	// and runs a fresh one. Stop it gracefully first so Chrome flushes the
	// persistent profile to the volume, then remove it. --purge-profile then drops
	// the volume so the fresh container starts on a clean profile.
	if (opts.Recreate || opts.PurgeProfile) && status != "" {
		h.teardown(ctx, status)
		status = ""
	}
	// Drop the profile volume when --purge-profile resets it, or when a --recreate
	// switches the container to a disposable (--ephemeral) profile: the old named
	// volume would otherwise linger unreferenced. A plain --recreate (still
	// persistent) keeps the volume so the profile re-attaches.
	if opts.PurgeProfile || (opts.Recreate && !opts.Persistent()) {
		h.volumeRm(ctx)
	}
	if status != "" && status != string(StateRunning) && status != "exited" {
		h.rm(ctx)
		status = ""
	}
	switch {
	case status == string(StateRunning):
		return nil
	case status != "": // exited -> restart, keeping the profile
		return h.docker(ctx, "start", h.name)
	}
	// A failed run is cleaned up only as far as this run created anything. Its
	// container is found by the label only this run set: by name it can be a
	// concurrent `up`'s, when this run failed first (a name conflict, a pull) and
	// created none. The volume goes only with a container this run created, and
	// `docker volume rm` refuses one a winner's container still uses.
	createsVolume := opts.Persistent() && h.volumeAbsent(ctx)
	runID := rand.Text()
	if err := h.docker(ctx, dockerRunArgs(h.name, runID, cdpPort, vncPort, opts, image)...); err != nil {
		if h.rmRun(ctx, runID) && createsVolume {
			h.volumeRm(ctx)
		}
		if isPortConflict(err) {
			return conflict(err)
		}
		return err
	}
	return nil
}

// volumeAbsent reports whether docker positively says the profile volume does
// not exist. A check that fails for any other reason counts as present, so a
// failed run can never take an existing profile with it.
func (h containerHost) volumeAbsent(ctx context.Context) bool {
	name, full := h.wrap("volume", "inspect", profileVolumeName(h.name))
	res, err := h.runner.Output(ctx, name, full...)
	return err == nil && res.Code != 0 && strings.Contains(strings.ToLower(res.Stderr+res.Stdout), "no such volume")
}

// inspectField reads one `docker inspect -f` field of the container, or "".
func (h containerHost) inspectField(ctx context.Context, format string) string {
	name, full := h.wrap("inspect", "-f", format, h.name)
	res, err := h.runner.Output(ctx, name, full...)
	if err != nil || res.Code != 0 {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// persistentProfile reports whether the container mounts its profile volume -
// the one mark an --ephemeral container lacks. The second result is false when
// docker cannot say.
func (h containerHost) persistentProfile(ctx context.Context) (bool, bool) {
	mounts := h.inspectField(ctx, "{{json .Mounts}}")
	if mounts == "" {
		return false, false
	}
	return strings.Contains(mounts, `"Name":"`+profileVolumeName(h.name)+`"`), true
}

// rmRun removes the container the `docker run` labelled runID created, and
// reports whether there was one.
func (h containerHost) rmRun(ctx context.Context, runID string) bool {
	name, full := h.wrap("ps", "-aq", "--filter", "label="+runLabel+"="+runID)
	res, err := h.runner.Output(ctx, name, full...)
	if err != nil || res.Code != 0 {
		return false
	}
	removed := false
	for id := range strings.FieldsSeq(res.Stdout) {
		name, full := h.wrap("rm", "-f", id)
		_, _ = h.runner.Output(ctx, name, full...)
		removed = true
	}
	return removed
}

// ensureImage makes sure image is present, pulling it only when it is missing -
// what `docker run` itself would do.
func (h containerHost) ensureImage(ctx context.Context, image string) error {
	name, full := h.wrap("image", "inspect", "-f", "{{.Id}}", image)
	if res, err := h.runner.Output(ctx, name, full...); err == nil && res.Code == 0 {
		return nil
	}
	return h.docker(ctx, "pull", image)
}

// isPortConflict reports whether a `docker run` failure was a host-port bind
// clash, so the caller can surface a targeted remedy instead of a raw docker
// error.
func isPortConflict(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "port is already allocated") ||
		strings.Contains(msg, "address already in use") ||
		strings.Contains(msg, "Bind for")
}

// dockerRunArgs builds the `docker run ...` argv (without the leading "docker")
// shared by the local and ssh backends. The container always binds host
// 127.0.0.1: locally that is this machine, over ssh it is the remote host that
// ssh -L then tunnels to. Per-invocation daemon settings are passed as CUTTLE_*
// envs, not trailing `cuttle serve` flags: env is the one channel serve reads, so
// this argv is decoupled from the daemon's flag surface.
func dockerRunArgs(name, runID string, cdpPort, vncPort int, opts StartOpts, image string) []string {
	args := []string{
		dockerRunSub, "-d",
		// No --platform pin: the image is a multi-arch manifest (amd64 = Windows
		// persona, arm64 = macOS persona), so docker selects each host's native
		// arch - a Mac runs arm64 natively (no emulation), an amd64 host or ssh
		// remote runs amd64.
		// --init runs tini as PID 1 so Chrome's orphaned helper processes (zygote,
		// crashpad, GPU) are reaped instead of piling up as <defunct> zombies.
		"--init",
		dockerNameFlag, name,
		"--label", runLabel + "=" + runID,
		"-p", loopbackHost + ":" + portStr(cdpPort) + ":" + containerCDPPort,
		shmSize,
		portRangeSysctl,
		"-p", loopbackHost + ":" + portStr(vncPort) + ":" + containerVNCPort,
		"-e", "CUTTLE_VNC=1",
	}
	if opts.Proxy != "" {
		args = append(args, "-e", "CUTTLE_PROXY="+opts.Proxy)
	}
	if opts.IdleTimeout != "" {
		args = append(args, "-e", "CUTTLE_IDLE_TIMEOUT="+opts.IdleTimeout)
	}
	if opts.Screen != "" {
		args = append(args, "-e", "CUTTLE_SCREEN="+opts.Screen)
	}
	// Humanization is on by the daemon default, so only an explicit opt-out needs an
	// env; the common (enabled) case passes nothing.
	if opts.Humanize != nil && !*opts.Humanize {
		args = append(args, "-e", "CUTTLE_HUMANIZE=0")
	}
	// Blocked by the daemon default, so only the opt-in needs an env.
	if opts.AllowContextCreation {
		args = append(args, "-e", "CUTTLE_ALLOW_CONTEXT_CREATION=1")
	}
	// Allowed by the daemon default (stock Chrome parity), so only the opt-in
	// needs an env.
	if opts.BlockThirdPartyCookies {
		args = append(args, "-e", "CUTTLE_BLOCK_THIRD_PARTY_COOKIES=1")
	}
	// The default (unnamed) profile is durable by default: a named Docker volume
	// mounted at the container's data dir outlives the container, so the full
	// Chrome profile (cookies + localStorage + IndexedDB + service workers)
	// survives `cuttle up` restarts, `cuttle up --recreate`, and image upgrades.
	// CUTTLE_KEEP_PROFILE=1 tells the daemon the profile dir is the durable source
	// of truth (a stable per-seed path, preserved on terminate) rather than a
	// scratch dir. --ephemeral (or the legacy --keep-profile=false) opts out for a
	// disposable session. The volume + env are baked at container creation, so an
	// existing container keeps whatever it was created with; changing this needs a
	// --recreate.
	if opts.Persistent() {
		args = append(
			args,
			"-v", profileVolumeName(name)+":"+containerDataDir,
			"-e", "CUTTLE_KEEP_PROFILE=1",
		)
	}
	// cuttle serve defaults to port 9222 and auto-binds 0.0.0.0 in a container, so
	// pass neither. This command overrides the image CMD, so the CMD's
	// --headless=false is not applied - harmless, because headed Chrome comes from
	// the container's X server (the entrypoint starts Xvfb), not a serve flag. The
	// command is a plain, shell-metacharacter-free argv so the ssh backend (which
	// re-parses the remote command through the login shell) forwards it intact;
	// the daemon clears any stale Chrome SingletonLock itself on launch.
	args = append(args, image, "cuttle", "serve")
	return args
}

func (l *Local) Stop(ctx context.Context, purge bool) error {
	if err := l.check(); err != nil {
		return err
	}
	status, err := l.dockerStatus(ctx)
	if err != nil {
		return err
	}
	// A plain stop on an absent container has nothing to do. On --purge we still
	// fall through: the profile volume can outlive the container (e.g. a `down
	// --purge` after a plain `down` removed the container earlier), so it must be
	// removed even when the container is already gone.
	if status == "" && !purge {
		return nil
	}
	if status == string(StateRunning) {
		if err := runOK(ctx, l.runner, "docker stop", dockerExe, "stop", "-t", stopGrace, l.name); err != nil {
			return err
		}
	}
	if purge {
		if status != "" {
			if err := runOK(ctx, l.runner, "docker rm", dockerExe, "rm", "-f", l.name); err != nil {
				return err
			}
		}
		// Full teardown: drop the persistent profile volume too (best-effort). A
		// plain `down` (purge=false) never touches it, so the profile survives.
		l.container().volumeRm(ctx)
	}
	return nil
}

// PurgeProfileVolume removes the persistent profile's named volume. The caller
// (`cuttle purge-profile`) removes the container first so the volume is detached.
func (l *Local) PurgeProfileVolume(ctx context.Context) error {
	if err := l.check(); err != nil {
		return err
	}
	l.container().volumeRm(ctx)
	return nil
}

// Image reports the image an existing container was created with, or "".
func (l *Local) Image(ctx context.Context) string {
	return l.container().inspectField(ctx, "{{.Config.Image}}")
}

// PersistentProfile reports whether an existing container keeps its profile in
// the named volume; the second result is false when that cannot be read.
func (l *Local) PersistentProfile(ctx context.Context) (bool, bool) {
	return l.container().persistentProfile(ctx)
}

// LogsCommand returns the docker argv that prints the container's logs.
func (l *Local) LogsCommand(follow bool) (string, []string) {
	return dockerExe, dockerLogsArgs(follow, l.name)
}

// ExecCommand returns the docker argv that runs argv inside the container with
// workdir as its working directory.
func (l *Local) ExecCommand(workdir string, argv []string) (string, []string) {
	return dockerExe, dockerExecArgs(workdir, l.name, argv)
}

// DiscoverPorts reads the container's CDP/VNC host ports, running or stopped.
func (l *Local) DiscoverPorts(ctx context.Context) (int, int, bool) {
	return discoverPorts(ctx, l.container())
}

// Diagnostics returns human-readable triage lines for an unhealthy container:
// the real host<-container port bindings and a log tail, so triage never needs a
// raw docker command. It is used by `status` via an optional interface.
func (l *Local) Diagnostics(ctx context.Context) []string {
	var lines []string
	if res, err := l.runner.Output(ctx, dockerExe, "port", l.name); err == nil && res.Code == 0 {
		if ports := strings.TrimSpace(res.Stdout); ports != "" {
			lines = append(lines, "actual port bindings (start `up` with THESE ports, do not --recreate):")
			for line := range strings.SplitSeq(ports, "\n") {
				lines = append(lines, "  "+line)
			}
		}
	}
	if res, err := l.runner.Output(ctx, dockerExe, "logs", "--tail", "20", l.name); err == nil {
		out := strings.TrimSpace(res.Stdout + res.Stderr)
		if out != "" {
			lines = append(lines, "last 20 log lines:")
			for line := range strings.SplitSeq(out, "\n") {
				lines = append(lines, "  "+line)
			}
		}
	}
	return lines
}

// Reach for local is a direct endpoint on the host-mapped ports; no tunnel, so
// release is a no-op. The host is the address the container actually publishes
// each port on, so a container created outside cuttle (compose) that binds, say,
// the docker bridge gateway instead of loopback is still reachable.
func (l *Local) Reach(ctx context.Context, _, _ int) (Endpoint, func(), error) {
	ports := l.container().inspectField(ctx, "{{json .NetworkSettings.Ports}}")
	return Endpoint{
		CDPHost: publishedHost(ports, containerCDPPort, l.cdpPort), CDPPort: l.cdpPort,
		VNCHost: publishedHost(ports, containerVNCPort, l.vncPort), VNCPort: l.vncPort,
	}, func() {}, nil
}

// publishedHost picks the host address to dial for hostPort from the container's
// `docker inspect` NetworkSettings.Ports JSON: a loopback or wildcard binding
// wins (dialled as loopback), else the first specific address; loopback when
// nothing matches or the JSON is unreadable.
func publishedHost(portsJSON, containerPort string, hostPort int) string {
	var ports map[string][]struct {
		HostIP   string `json:"HostIp"`
		HostPort string `json:"HostPort"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(portsJSON)), &ports) != nil {
		return loopbackHost
	}
	other := ""
	for _, b := range ports[containerPort+"/tcp"] {
		if b.HostPort != portStr(hostPort) {
			continue
		}
		ip := net.ParseIP(b.HostIP)
		switch {
		case b.HostIP == "" || ip.IsUnspecified():
			return loopbackHost
		case ip.IsLoopback():
			return b.HostIP
		case other == "" && ip != nil:
			other = b.HostIP
		}
	}
	if other == "" {
		return loopbackHost
	}
	return other
}
