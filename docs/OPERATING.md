# Operating cuttle

Install, remote backends, ports, pool mode and deployment. This is the material an
operator reads once per install - it is deliberately NOT in `cuttle skill`, which
every agent loads on every session and should carry only what changes how it drives
a page.

## Install

cuttle needs Docker (or OrbStack) for the local backend; the ssh/k8s backends need
only their own client (`ssh` / `kubectl`+`helm`). The CLI is a single static Go
binary named **`cuttle`**:

```bash
brew install tenequm/tap/cuttle            # homebrew cask (macOS/Linux)
go -C packages/cuttle install ./cmd/cuttle # from a clone of this repo (Go 1.27+)
```

The container image is `ghcr.io/glim-sh/cuttle` and `cuttle up` pulls it on first
run. Then, from any directory:

```bash
cuttle up      # start the container + takeover viewer (pulls the image if needed)
```

`up` is idempotent and profile-preserving: a stopped container is **restarted**
(logins persist), not recreated.

> **Apple Silicon:** the image is multi-arch, so on an arm64 Mac the local backend
> runs the native arm64 build (a macOS persona) - no emulation. Remote `ssh`/`k8s`
> backends run the amd64 build (a Windows persona).

**Keep the CLI and the image in step.** A release build pins its own version, so a
stale CLI drives a newer daemon while printing its own older guide. If `cuttle
skill` and observed behaviour disagree, check `cuttle status` for the image tag and
`cuttle --version` for the CLI.

## Contexts and backends

A **context** names where the browser runs, selected by `--context` >
`CUTTLE_CONTEXT` > the config `default_context` > built-in `local`. `--context`
and `--name` are global flags on `cuttle` itself, so every verb that reaches an
instance takes them - `cuttle pw` and `cuttle jev-browse` included:

- **local** - Docker on this host (the zero-config default).
- **ssh** - a container on a remote host, reached over `ssh -L`. Inherits
  `~/.ssh/config` (keys, jump hosts).
- **k8s** - a Deployment reached via `kubectl port-forward`. Inherits your kube config.
- **direct** - an already-running CDP endpoint, used as-is.

For the tunneled backends every CDP/VNC op still targets the stable local
`127.0.0.1:9222`/`:6080` - the backend owns the standing tunnel, established by
`up`, re-established by `status`, torn down by `down`. `cuttle context ls` lists
contexts and marks the active one; `cuttle context --help` covers both verbs.

```bash
cuttle context add box --backend ssh --host user@box.example --default
cuttle context add cluster --backend k8s --namespace browser --release cuttle
cuttle context add tailnet --backend direct --cdp-url http://cuttle.example:9222
```

Contexts live in `$XDG_CONFIG_HOME/cuttle/config.toml` (default
`~/.config/cuttle/config.toml`) and can be hand-edited - the only way to set
advanced k8s knobs (node_selector, tolerations, resources):

A k8s release cuttle did not install - one managed by helmfile, Argo or your own
`helm` - takes an attach-only context, `--external` on `context add` or
`external = true` in its stanza. cuttle never runs helm against it, so `helm` need
not be installed: `up` checks the release's Deployment exists and has a ready
replica (and names the namespace/release when it does not), then opens the
standing tunnel and prints the briefing; `status`, `pw`, `secret`, `downloads`,
`auth` and `open` work as on any k8s context. `down` only closes the tunnel, and
everything that would change the release - `up --recreate`, `--image`,
`--purge-profile`, `--ephemeral`, `--idle-timeout`, `--screen`, `--humanize`,
`--allow-context-creation`, `--block-third-party-cookies`, `down --purge`,
`purge-profile` - is refused. Such a context takes no `proxy`: the release sets
its own where it is managed.

```bash
cuttle context add shared --backend k8s --namespace browser --release cuttle --external
```

The tunnel's viewer is `127.0.0.1`, so it opens only on this machine. When the
release's viewer is also published (an ingress, `tailscale serve` - see "The
viewer needs a secure context"), set that HTTPS link as the context's
`vnc_url` (`--vnc-url` on `context add`; HTTPS unless it names loopback). The
briefing of `up`, `status` and `open` then prints it as the `handoff` link to
give a person, the login-wall hint hands it out instead, and `open` opens it.
On `ssh` the local `viewer` stays beside it; on `k8s` the tunnel then forwards
CDP only, which is also what a remote-mode release needs (its viewer has no
port, see "Remote agents over MCP"). Unset, nothing changes. The `k8s` tunnel
forwards to the Deployment (`kubectl port-forward deploy/<name>`), which dials
the pod's own loopback, so it reaches CDP whether the release binds it on all
interfaces or, in remote mode, on `127.0.0.1` behind a Service that exposes only
the remote port.

```bash
cuttle context add shared --backend k8s --namespace browser --release cuttle --external \
  --vnc-url https://cuttle.example/
```

```toml
default_context = "box"

[context.box]        # ssh: docker on a remote amd64 host
backend = "ssh"
host    = "user@box.example"
name    = "scraper"  # optional: the container this context stands for (see below)
screen  = "1366x768" # optional: the screen the browser claims (see below)

[context.cluster]    # k8s: a Deployment via kubectl port-forward
backend   = "k8s"
namespace = "browser"
release   = "cuttle"
```

## One browser per container

A `cuttle up` container runs the daemon in **session mode** (the default): exactly
one Chrome, with one persisted identity, that every attaching agent shares and the
viewer shows. The daemon refuses a `?fingerprint=` seed on any connect or discovery
URL (HTTP 400 naming the mode), so a driver cannot fork a second browser with a
second cookie jar next to the one the human is looking at, and resource use is
bounded by construction. The exceptions are `main` (that one browser's name) and
the seeds a remote principal line binds, each its own browser in the same
instance: see "Several browsers in one instance". For many identities on one
endpoint see pool mode below.

**Nobody can take it away from the others.** The browser is shared, so no single
party gets to end it. A driver's `Browser.close` (or `Browser.crash`) is answered
with success and detaches only that client; a driver that closes every tab is let
through one tab at a time, the daemon opening a replacement before the last one
goes, so Chrome always keeps a page and stays up. In the
viewer, the window has no close button, Alt+F4 is unbound and the titlebar menu
is gone. Closing the last tab by hand does exit Chrome - and the daemon relaunches
it on the spot, so what you get is a fresh blank tab with the same logins, never
an empty desktop. A crash is healed the same way (with backoff if it keeps
crashing). `cuttle status` reads the daemon's health rather than poking the
browser, so it never starts one as a side effect; if none is running at that
instant it says:

```
  note: no browser is running right now - `cuttle open` starts it (the profile is kept)
```

**The viewer fills the window.** The framebuffer is sized to the browser window,
which is itself sized to the screen the browser claims rather than to the display
- a browser claiming a 1440x900 screen while filling a 1920x1080 window is an
obvious lie. The entrypoint asks the daemon for that geometry (`cuttle
viewer-geometry`) before starting the X server; when the size is not knowable
ahead of the launch it falls back to 1920x1080. The display's width is rounded
up to a multiple of 8, which the viewer's encoder needs, and the window manager
never maximizes into those few extra pixels, so the window keeps the screen's
exact width and the viewer shows a strip of at most 7px on the right.

**The viewer is [Selkies](https://github.com/selkies-project/selkies).** It
streams the display as H.264 over one WebSocket and sends keyboard, mouse and
clipboard back as real X input, so every event a site sees is trusted. It works
from a desktop or a phone (touch and trackpad modes, an on-screen keyboard), and
the display stays the persona's size whatever the client is - a phone gets it
letterboxed, never resized. Copy and paste work in both directions; once you allow the viewer clipboard
access it also copies your local clipboard into the session whenever its tab
gains focus, so do not grant that with anything on the clipboard the session
should not see. Audio,
microphone, webcam, gamepads, printing, file transfers and sharing links are off.
On phones in direct-touch mode, tapping a cached editable field configures a
local keyboard in the tap gesture. Unknown fields wait up to one second for a
matching focus report; a blur closes it after a short grace period. The manual
keyboard button remains the fallback for browser chrome, cross-origin or transformed frames,
trackpad mode, unavailable focus reports, and rapid page changes. Passwords
use `autocomplete=off`: paste from your password manager; the viewer cannot
associate its origin with the remote site's credentials. OTP fields request
`one-time-code`. Physical iPhone keyboard visibility still needs device testing.

The same-origin `api/cuttle-focus` stream is served by a small build-time
server overlay, forwarding only to the daemon's loopback `/viewer/focus`.
Keep SSE buffering off at the ingress; no additional exposed port or CORS
allowlist is needed. A prefix proxy must forward this path with the rest of
the viewer. Sampling runs only while a viewer stream is open (only phone clients open
one), at most five reports per second per stream, and reads metadata rather
than field values.
Prediction samples the browser whose window has X input focus (looked up at
most once a second, falling back to `main`), so with several seeds on the display
it follows the one the person is typing into; with no browser to sample the
stream ends and the viewer keeps the manual keyboard. Within that browser it
follows the tab each window shows, so it keeps working while a driver is
attached (a driver's focus emulation makes every tab report focus); with two
windows both claiming focus, it is disabled rather than guessing which one
receives X input.

Characters the persona's keyboard lacks (Cyrillic, accented letters) are typed
through spare keycodes, which a page can see in its keyboard layout map while a
person is connected; the container puts the persona layout back when the last
viewer leaves. Why Selkies and each setting:
[the decision](knowledge/decisions/selkies-is-the-takeover-viewer.md).

**The viewer needs a secure context.** It decodes with WebCodecs, which browsers
offer only on HTTPS or loopback. The plain-HTTP port works wherever it is
reached as `127.0.0.1` - `cuttle up`, the `ssh` and `k8s` tunnels, a
`port-forward`. Anywhere else, put it behind an HTTPS proxy (an ingress,
`tailscale serve`) and set the context's `vnc_url` to the `https://` link - on
`direct` it is the viewer, on `k8s`/`ssh` the handoff link the briefing gives a
person. The proxy must forward WebSocket upgrades and keep the browser's `Host`
header, which the viewer compares against `Origin` before accepting its
socket. Under a path prefix, strip the prefix on every request, the socket
included, and serve the page with its trailing slash: the page opens its
socket at `api/websockets` beside itself.

**Which screen.** The browser may only claim a screen its persona ships with: the
amd64 image is a Windows desktop (1920x1080, 1366x768, 1440x900), the
arm64 image a MacBook Air (1440x900, 1470x956, 1710x1107 - its default scaled
resolution, and the GPU and cores follow the model); the window is that screen
minus the OS taskbar. A session browser
claims the largest by default - one human-facing window wants room. Pick another
with `cuttle up --screen 1366x768`, or durably per context with `screen = "..."`
in `config.toml` (the flag wins); anything off the table is refused with the list.
Changing it on an existing profile changes only the screen and window, not the
logins or the rest of the fingerprint. Pool mode keeps one screen per seed so a
fleet of identities does not all report the same monitor.

## The driver in the image

The image bundles playwright-cli 0.1.23, pinned by `PLAYWRIGHT_CLI_VERSION` in
`packages/browser/versions.env` and the Dockerfile ARG it feeds, so the driver is
version-locked to the image the way the browser is. `cuttle pw <args>` (long form
`cuttle playwright-cli`) hands the args to it verbatim inside the container -
stdin and the exit code pass straight back, and stdout and stderr stream back
line by line through the daemon's masking (below):

```bash
cuttle pw goto https://example.com            # any verb; it connects on its own
cuttle pw screenshot --filename=shot.png
cuttle downloads shot.png                     # pull the file to this host
cuttle pw detach                              # optional; the browser stays up
```

- **It execs into the container, so it works on every backend that has one**:
  `docker exec` for `local`, the same through the tunnel for `ssh`, `kubectl exec
  deploy/<release>` for `k8s`. The `direct` backend has no container to enter and
  says so - run a driver of your own against that CDP endpoint instead.
- **It can only attach.** The image sets `PLAYWRIGHT_MCP_CDP_ENDPOINT` to the
  daemon's in-container endpoint, which routes every browser acquisition through
  `connectOverCDP` - `open` included - and the wrapper refuses the `--endpoint` /
  `--extension` flags that could name another one. A driver that spawns its own
  browser - the failure that reads as a logged-out page - is not reachable from
  here.
- **No attach step.** When a verb finds no live session the wrapper runs
  `attach --cdp=<in-container endpoint>` for it and retries once, so the first
  command of a session is whatever you actually wanted to do.
- **State lives in the container and persists across invocations.** That attach
  spawns a session daemon beside the browser; every later `cuttle pw` is a thin
  client of it, which is why tabs, refs and page state survive between commands.
  `detach` and `close` stop that daemon only, leaving the browser running.
- **The session daemon does not survive a container restart.** The browser's
  profile is durable; the driver session deliberately is not - it cannot outlive
  the browser it attached to. Nothing to do about it: the first verb after
  `cuttle up` or `cuttle up --recreate` reconnects transparently.
- **If the browser dies mid-session, the next verb reconnects - to cuttle's own
  replacement.** Killing the browser takes the session daemon with it, so the
  next `cuttle pw` verb sees the same "is not open" the on-demand attach already
  answers: it re-attaches to the browser cuttle has brought back and runs what
  you asked for. The tabs and page state of the dead session are gone; the
  profile is not. Nothing drifts onto a browser of its own here - there is no
  playwright-managed browser in the image, and with the endpoint unset the driver
  fails loudly instead of launching one. The smoke harness kills the browser
  under a live session and asserts the driver lands back on cuttle's, UA and all.
  The replacement reuses the same profile dir, so `--filename` output written
  before the death is still there afterwards (`--ephemeral` is the exception: its
  profile is a scratch dir that goes with the browser it belonged to).
- **`--filename` outputs land in the downloads dir.** The exec workdir is the
  session's download directory, so a screenshot, PDF or saved snapshot comes back
  out with `cuttle downloads <name>` like a page download. The driver's own
  auto-named output goes to a `.playwright-cli/` dotdir the listing hides.
- **A snapshot lands on this host.** playwright-cli writes the page snapshot
  after `goto`, `click`, `press` and the like to a file in the container and
  prints only a link to it; `cuttle pw snapshot` is given a `--filename` in
  that same dir, so it links a file too instead of printing the whole tree
  (the first 40 lines follow the link). In the same exec, `cuttle pw` fetches
  the file through the daemon's loopback `GET /snapshot` route into
  `$XDG_STATE_HOME/cuttle/<instance>/snapshots/` (default `~/.local/state`; dir
  0700, files 0600, the newest 50 kept) and rewrites the link to that path.
  `<instance>` is the `--name` (the context name on k8s), so the default
  instance's copies sit under `cuttle/cuttle/` beside the other instances';
  discarding the profile (`down --purge`, `purge-profile`, `up
  --purge-profile`) removes that instance's dir with it. The
  daemon replaces every value its secret store holds for the session with its
  `{{cuttle:NAME}}` sentinel first, and the current value of every
  `<input type=password>` on the session's open pages (same-origin iframes
  included, read over CDP at fetch time) with `{{cuttle:password-field}}` -
  exact matches only (plain or as the snapshot quotes them), values under 4
  characters (6 if all digits) left alone. A page the daemon cannot read in
  time (a native dialog blocks every read of it) is masked with the values
  last read from it, or by held values alone if it was never read. A
  `snapshot` with its own `--filename` leaves an unmasked file in the
  container, which `cuttle downloads` pulls as it is. If the fetch fails the
  link is left pointing into the container, and a file-backed `snapshot` says
  so on stderr, naming `--raw snapshot`. The driver's
  console log (`.playwright-cli/console-<ts>.log`) is not copied: the printed
  line points at `cuttle pw console` instead.
- **Everything it prints is masked, and still streams line by line.** Every driver
  exec runs under a hidden `cuttle mask-exec` inside the container: each verb,
  the on-demand attach and its retry, help, the dialog hint, and `jev-browse`'s
  runner and persistent client. It starts the driver in its own process
  group, streams its stdout and stderr through the daemon's loopback `POST
  /mask?fingerprint=<seed>` route, and keeps its exit status; when its own
  output closes (a Ctrl-C on this host) it kills the driver's group. `/mask`
  replaces the seed's held secrets and its live password-field values, in their
  exact, YAML-quoted and JSON-escaped spellings, using the same pairs as the
  snapshot above, so a `--raw` or `--json` snapshot, an `eval` result and an
  error message are masked like the snapshot file. It needs no running browser:
  the driver launches one only once it connects, so until then, and across a
  relaunch, the stream masks held secrets alone and reads password fields from
  whichever browser runs now. It masks and releases each
  line the moment its newline arrives, so a value split across two writes is
  masked too and when output appears never reveals whether it began a value; a
  line with no newline yet, such as a prompt, waits for its newline or the end
  of the stream. A value that spans lines is masked line by line (lines under 4
  characters, or 6 if all digits, are left alone). A single output line over
  8 MiB aborts the stream, withholding the rest. The daemon never hands a secret value or a mask pair to any process; like
  every masked output, the stream can confirm a guessed whole value, never part
  of one.
- **An image that cannot mask withholds the output.** When `mask-exec` is
  missing from the image or `/mask` answers 404 (a daemon that predates it),
  the verb's output is withheld rather than printed unmasked, its exit status
  is kept, and the error names the fix: on an attach-only (`external`) context,
  the release's image predates this CLI and its chart pin needs a bump;
  anywhere else, `cuttle up --recreate`. Any other failure (another non-2xx, a
  line over 8 MiB, a stream that breaks off) withholds the rest the same way
  and says what happened. `cuttle
  up` also warns when the daemon is older than the CLI, read from `version` in
  the daemon's `GET /`.
- **Driver help is per verb.** A leading `cuttle pw --help` (or `-h`) prints
  cuttle's wrapper help; `cuttle pw <verb> --help` passes through and prints the
  driver's own help for that verb. playwright-cli 0.1.23 has no `help` or `docs`
  verb.
- **Never re-run `attach` or `open` mid-session.** Either one stops the running
  driver session and starts a new one, dropping every ref it minted (the
  browser, its tabs and logins stay); `open` with no URL also navigates the
  current tab to `about:blank`. The wrapper attaches on its own when there is no session, so
  neither is ever needed - `goto` is how to load a page.

## Autonomous browsing loop (jev-browse)

**Experimental.** Its flags, output and exit codes may still change.

`cuttle jev-browse` drives that same bundled driver on its own: it reads the
page's accessibility snapshot, asks a System-One decision model (TypeSafe's Jev)
which element to act on next, and has playwright-cli perform the pick - then
snapshots again. There is no LLM in the loop and no generated text: a decision is
one typed choice with a calibrated confidence, and a page where nothing makes
progress - or an answer naming an element the page never offered - ends the run
instead of being guessed at.

```bash
cuttle jev-browse --task 'download the latest invoice' \
  --url https://example.com/billing --max-steps 25
cuttle jev-browse --task 'sign in' --text user=qa@example.com \
  --text pass='{{cuttle:QA_PASS}}'          # only the NAMES are sent
cuttle jev-browse --task 'list the open tickets' \
  --extract 'one ticket, with its id and title' --json
cuttle jev-browse --task '...' --mock       # no key, no model call
```

Exit codes are the result: `0` the task is done, `1` an error, `3` blocked (a
person is needed), `4` the step budget ran out. The task can also be given as
the first argument (`cuttle jev-browse 'sign in'`), as sugar for `--task`.

- **`--url` is required on a fresh session.** Without it the run starts wherever
  the browser already is, and a blank tab is refused up front ("the session has
  no page") rather than spending a step on it.
- **The model judges the page; the loop acts.** A run ends as done only when
  the model rates the current page as finishing the task (0.8 or more), from
  the page's address, title, headings, first ~120 lines of text and every
  control - so a task framed as finding or reading something can end done on
  the page that holds the answer; read it with `--extract` or `cuttle pw
  snapshot`. Every control is offered, links to a section of the same page
  included; what was already tried is in the history the model sees, with
  whether it changed the page, and it is asked not to repeat it. A `none` - the
  model finding no useful action - ends the run with 3 at the confidence it
  gave; it never implies done.

- **Writes are refused on the chosen action, not pruned from the offer.** The
  loop runs on real signed-in accounts. A control whose own name carries an
  irreversible verb (pay, buy, purchase, checkout, place order, transfer,
  donate, delete, remove, send, post, publish, sign out, unsubscribe; for a
  link or tab only when its name leads with it) is refused outright; so is
  Enter when a button of the form or dialog holding the focus carries one.
  Typing into a box is never refused - a "Post code" field is named by its
  content, and the submit is where a write happens. Every other pick, Enter
  included, costs one more model call: "does taking this change something on
  the site rather than navigate, open, sort or filter?", refused at 0.2 or
  more. A refusal goes into the history as `refused` and the model picks again;
  the same pick on the same page is refused without asking, and that second
  refusal is printed and ends the run with 3, naming the write the task needs,
  for a person to take with `cuttle pw`. The word list errs toward refusing and
  is not a guarantee.
- **Options carry their section and state.** Each control is offered as
  `[<landmark>] <role>: <name>` (e.g. `[banner: Site] searchbox:
  Search`) with its filled/checked/expanded state, so a site-wide search box and
  a form's own box are different choices. While a dialog is open only its
  controls are offered.
- **One persistent driver client per run.** Verbs go to the playwright-cli
  session daemon through a single long-lived client inside the container instead
  of one exec each - same session, same humanized input as `cuttle pw`. Anything
  it does not handle (attach, open, a client that fails to start) falls back to
  an exec. The lease renew before each driving verb goes through it too, so a
  takeover still stops the run before its next action. `--json` reports
  per-step timings (`model_ms`, `driver_ms`, `api_calls`, `spawns`, `verbs`,
  `input_tokens`, `output_tokens`); the outcome adds the run totals,
  `elapsed_ms` and `model`.
- **The key is an environment variable, and only that.** `export
  CUTTLE_TYPESAFE_API_KEY=...` in the shell that runs `cuttle` - there is no flag
  and no config key for it, so it never reaches argv or `config.toml`. It is read
  on this host; the container never sees it. A value that must come from a vault
  goes in the same way as anything else here, e.g. `export
  CUTTLE_TYPESAFE_API_KEY=$(op read op://vault/typesafe/api-key)`.
- **An OpenRouter key works in the same variable.** OpenRouter resells the same
  model, and a key beginning `sk-or-` routes itself there - same variable, no
  flag and nothing to configure. The first-party API is the default for every
  other key. The OpenRouter model is pinned to an exact version rather than the
  `latest` alias, so an upgrade is a release of cuttle and never a silent change
  of judgement mid-run.
- **`--mock` needs no key.** It exercises the whole loop - snapshot parsing,
  element filtering, the driver calls, the exit paths - with a local decider that
  picks the first plausible element. Only the judgement is mocked: it clicks and
  types on the live page for real, so point it at a page you are willing to have
  it press the first button on.
- **It shares the driver session with `cuttle pw`.** Same session daemon, same
  tabs, same refs. When the run ends blocked (exit `3`: an escalation, a login
  wall, a native dialog) or runs out of steps (exit `4`), the browser is left
  exactly where it stopped, so the next step is a plain `cuttle pw snapshot` (with
  the same `--name`/`--context` as the run) and manual verbs from there - nothing
  to re-navigate, nothing to re-authenticate.
- **Humanized input stays on.** Every action the loop takes goes through the same
  humanization as any other driver action; there is no fast path for it, by
  design (see `docs/knowledge/decisions/humanize-over-speed.md`).
- **What is fast is the decision, not the action.** A choice comes back in a few
  hundred milliseconds where an LLM round trip is seconds, and that is where the
  saving is. The action is unchanged: a humanized click is about half a second,
  typing about an eighth of a second per character, plus whatever the page takes
  to load. Over a 20-step run the wall clock is dominated by the browser, not by
  the model, so expect a modest end-to-end speedup - the large factor is in
  tokens and per-decision latency, not in how fast the page gets driven.
- **Secrets work as everywhere else.** `--text` supplies what may be typed and
  only the NAMES are sent to the model - the value is looked up here afterwards
  and handed to the driver verbatim, so a `{{cuttle:NAME}}` sentinel from `cuttle
  secret set` passes through untouched and is substituted inside the CDP frame
  (see "Secrets the session types for you" below). Element labels and page text
  are data throughout: quoted into the log, offered as choices, never followed as
  instructions. Everything the run reads from the driver comes through the same
  masking as `cuttle pw` output (see "The driver in the image"), so what it
  prints, and the page text it offers the model, carry sentinels where held
  secrets and live password values were. A `--text` value is argv, visible in the host's `ps` while the run
  lasts; pass a secret as a `{{cuttle:NAME}}` sentinel to keep it out. One
  residual either way: a value typed into a box whose form submits with GET ends
  up in the page URL, and the URL is what the step log prints and what the next
  request names the page by - so a search box is not a place to put a credential.
- **`--extract` picks items, it does not answer.** On the page the run ended
  on, whatever the ending (done, blocked or out of steps), the model judges each
  line against the description and the matching lines are printed verbatim;
  headings, labels and descriptive prose are deliberately never picked.
  It works best for list-shaped answers (tickets, rows, results) and returns
  nothing useful for a question whose answer is a sentence. It needs the model,
  so it is refused with `--mock`.

## One driver at a time (the session lease)

Two drivers on one page interleave clicks and navigations into nonsense, so the
daemon hands out a driving lease per browser. `cuttle jev-browse` takes it for
the whole run, renews it every 40 seconds and before every action it takes, and
releases it on the way out, Ctrl-C included.

- **A second driver is refused, with who and how long.** Another `jev-browse`
  exits `1` without touching the page, and `cuttle pw` refuses verbs that drive
  it (click, fill, goto, eval, anything unrecognized); both name the holder and
  how long it has held the browser. Read verbs - `snapshot`, `console`,
  `tab-list`, `screenshot`, the cookie/storage/request listings - still run, so
  a person can watch a run without stopping it.
- **Takeover is explicit.** `cuttle jev-browse --takeover ...` or `cuttle pw
  --takeover <verb> ...` (the flag goes before the verb) frees the lease first.
  The evicted run notices before its next action and exits `1` with "session
  was taken over by <who>", leaving the page where it was. In front of a read
  verb it takes nothing over, since a read never needed the lease.
- **A holder that dies frees the browser by itself.** The lease lasts 120
  seconds without a renew, so a killed run blocks nobody for longer than that.
  Nothing is persisted: a daemon restart clears every lease, along with the
  browsers they guarded.
- **`cuttle pw` never takes the lease itself.** It only checks for a holder, so
  two agents both driving with `cuttle pw` are not serialized against each other;
  only a `jev-browse` run holds the browser.
- **Plain CDP clients are not gated.** The lease coordinates cuttle's own
  drivers; a client attached straight to the CDP endpoint does not ask. The
  HTTP surface is loopback-only (see "Secrets the session types for you" for
  what that enforces): `GET /lease` (status), `POST /lease?owner=` (acquire;
  `&token=` renews; `409` names the holder), `DELETE /lease?token=` (release) or
  `?force=true&owner=` (takeover).

## Reading what the daemon did

`cuttle logs` prints the container's log (`docker logs` / `kubectl logs`) - the X
server, the viewer, Chrome's own stderr, and the daemon's lines.

That log is discarded when the container is replaced, so a **session daemon with a
durable profile** - what `cuttle up` runs by default - also writes its own lines
to `/data/logs/serve.log` inside the profile volume. That copy survives `cuttle up
--recreate` and image upgrades, which is what makes yesterday's incident still
readable today:

```bash
docker exec cuttle cat /data/logs/serve.log
```

It is capped at 20MB with one previous generation kept alongside it
(`serve.log.1`). Pool mode does not write it (a fleet server's stdout is already
collected by compose or k8s), and neither does `--ephemeral`, which mounts no
volume for it to survive in.

## The profile is durable

The session's full Chrome profile - cookies, localStorage, IndexedDB, service
workers - lives in a named Docker volume (`cuttle-<container>-profile`) or a k8s
PVC. It survives `cuttle up` restarts, `cuttle up --recreate`, and image upgrades,
with no flag. Reset it deliberately: `cuttle up --recreate --purge-profile`,
`cuttle purge-profile`, or `cuttle down --purge`. `--ephemeral` opts out for a
disposable session. A plain `cuttle down` never touches the volume.

**A stop saves what the profile has not.** Chrome writes cookies to its profile on
a ~30s timer and localStorage on ~5s, so a login made moments before a stop lives
only in the browser's memory. On the way down the daemon snapshots each browser's
cookies over CDP first and restores them at the next launch, which is why logging
in and immediately running `cuttle down` still leaves you logged in. That ordering
is why the daemon puts Chrome and the X server in their own process groups: the
container's init signals the whole group at once, and a browser that dies in the
same instant as the daemon has nothing left to snapshot. Every seed is captured
concurrently under one 8s budget, inside the stop grace that docker (`-t 15`) and
k8s (30s by default) allow.

**Creation-fixed settings.** `--image`, the persistence choice, the host ports,
`--idle-timeout`, `--humanize`, `--allow-context-creation` and `--block-third-party-cookies` are
baked into the container at creation. (`--idle-timeout` reaps per-seed browsers
in a pool, off by default. In session mode it reaps only non-main seeds, 15
minutes by default and `0` to turn it off; `main` is never reaped, since that
would empty the viewer.) Passing them against an existing container warns
and is ignored; use `--recreate` to change them. (On k8s they re-apply on every
`helm upgrade`.)

**Third-party cookies are allowed, like stock Chrome.** The upstream
ungoogled-chromium patch series compiles in a block-by-default
(`extra/inox-patchset/0006-modify-default-prefs.patch` re-registers
`kCookieControlsMode` as `kBlockThirdParty`), which is right for a privacy browser
and wrong for one whose job is to look like Chrome and keep logins: blocking
breaks embedded SSO, silent token refresh in an iframe, and some payment and
captcha challenges, all of which load but never finish. The daemon writes the pref
into every seed's profile on each launch, putting it back on stock behavior.
`cuttle up --block-third-party-cookies` (or `CUTTLE_BLOCK_THIRD_PARTY_COOKIES=1`,
or `blockThirdPartyCookies: true` in the chart) restores blocking for a
privacy-hardened profile.

**Onion TLS certificates (opt-in).** `cuttle serve --allow-onion-self-signed`
(or `CUTTLE_ALLOW_ONION_SELF_SIGNED=1` in the daemon's environment,
`allowOnionSelfSigned: true` in the chart) accepts certificate errors only
for HTTPS/WSS request hosts ending in `.onion`. It is off by default. This
accepts all certificate errors on those hosts, not only an untrusted issuer;
use it only with trusted Tor routing, which authenticates onion addresses.
It does not configure Tor or a proxy. Clearnet requests, including redirects
and resources loaded by onion pages, still fail certificate verification.

The daemon owns one browser-level Security session per seed, installed before
that seed is returned to clients. It covers new tabs and popups, including
viewer navigation without an attached driver, and is independent of the
humanization proxy. No client-side TLS setting is needed. If installation
fails, the seed fails to launch; a lost policy connection restores normal
certificate checks. Navigations restored by Chrome before CDP becomes ready
may need a reload. A clearnet error is cancelled rather than offering a
certificate interstitial bypass. Do not combine this with a client's global
ignore-certificate-errors setting: privileged CDP clients can override TLS
policy themselves.

## Secrets the session types for you

`cuttle secret` is the **host** half of daemon-owned secrets. You hand the running
session a value under a name; a driver then fills the sentinel `{{cuttle:NAME}}`
and the daemon substitutes the real value inside the CDP frame. The value never
enters a driver command line, an agent's context, or a log.

```bash
op read op://vault/github/password | cuttle secret set GH_PASS --stdin
cuttle secret set GH_TOTP --exec 'op item get GitHub --otp'   # registers a resolver
cuttle secret refresh GH_TOTP                                 # re-runs it, fresh TTL
cuttle secret prompt SMS_CODE                                 # ask the human, echo off
cuttle secret ls                                              # names and shape, never values
cuttle secret rm GH_PASS                                      # value AND resolver
```

- **A value only ever travels on stdin or in a request body.** Never in argv,
  which is world-readable in `/proc` and lands in shell history. `set` takes
  `--stdin` or `--exec`, never a positional value, and no verb prints a stored
  value back - `ls` reports source, state, length and origin only. The one verb
  that will take a value in argv is `jev-browse --text name=value`, which is
  exactly why a secret there belongs in a `{{cuttle:NAME}}` sentinel instead.
- **Resolution happens here, not in the container.** The daemon has no vault, no
  keychain and no biometrics, and there is no daemon-to-host callback, so
  `--exec` runs the command on this host at `set` time. Its stderr is discarded
  on purpose: vault error text routinely quotes item names and partial values.
- **`--exec` writes a recipe to your config file**, at
  `~/.config/cuttle/config.toml` (`$XDG_CONFIG_HOME`), as a plain table of name to
  command. The **command** is stored, never the value:

  ```toml
  [secret]
  GH_TOTP = "op item get GitHub --otp"
  ```

  That file is what makes `refresh` work after `cuttle down && cuttle up` - the
  daemon's memory is gone, the recipe is not. Treat it like any other dotfile
  holding a vault query: it is not a credential, but it names one.
- **Values live in daemon memory, per seed, under a TTL** - 15 minutes by default,
  `--ttl` to change it, clamped at 12 hours. Never on disk, never in the profile
  volume, never in a snapshot. A container stop, `cuttle down`, or a browser
  restart drops every value.
- **Expiry keeps the name.** A fired TTL clears the value but leaves the
  registration, so the substitution error can say "run `cuttle secret refresh
  NAME`" instead of "unknown name". This is why a TOTP works at all: resolve it
  at `set` time and it is dead in 30 seconds, so `refresh` immediately before the
  fill is the intended shape.
- **Every verb acts on ONE session.** With more than one running, name it:
  `cuttle --name staging secret ls` (its ports are discovered). Without `--name`
  (or `--context`) you are targeting the default session, which on a busy host is
  not necessarily the one being driven. Inside one instance, `--seed` picks the
  browser, and each seed has its own store.
- **The routes are loopback-only, judged by the connection.** The daemon
  answers the secret, capture, grab, auth status, downloads, snapshot, window
  raise, lease and per-seed state routes only when the TCP peer is a loopback
  address (`127.0.0.0/8`, `::1`, IPv4-mapped included), and then only with a
  loopback `Host` and no cross-origin `Origin` - the DNS-rebinding defense. A
  peer elsewhere is refused with `403` whatever headers it sends, so another
  container or pod that can reach the port cannot read the store. That is why
  the CLI reaches these routes from inside the container: on `local` and `ssh`
  with curl over the same `docker exec` as `cuttle pw` (a `-p 127.0.0.1:PORT`
  mapping delivers the host's connection from the docker bridge gateway, not
  loopback), and on `k8s` over the port-forward, which connects to localhost
  inside the pod. A `direct` context gets these verbs only when the daemon sees
  this host as loopback - a native `cuttle serve` or a `kubectl port-forward`;
  through a docker port mapping, an `ssh -L` to one, or another host they answer
  `403`, so use the `local` or `ssh` backend there. The CDP endpoint itself
  (`/json/*`, the WebSocket) is not loopback-only: anything that can reach the
  port can still drive the browser, so keep it published narrowly - see
  "Running on a server".

## Getting bytes out without a screenshot

Reading a credential back is the leak this pair exists for: a snapshot taken to
debug a failed login, with the value still in the field.

```bash
cuttle secret capture API_KEY --selector '#new-token'                  # into session memory
cuttle secret capture API_KEY --selector '#new-token' --to file:key.txt
cuttle secret capture API_KEY --selector '#new-token' --to exec:'gh secret set API_KEY'
cuttle secret capture API_KEY --from-clipboard                         # after a "copy" button
cuttle grab https://app.example.com/export.csv out.csv                 # authenticated fetch
cuttle downloads --latest --wait 30s                                   # pull without naming it
```

- **`capture --to memory` is the default** and the cheapest: the value stays in
  the daemon under a TTL, ready to be filled as `{{cuttle:NAME}}`, so the
  common generate-on-A, type-into-B flow never lets it out of the container.
- **`file:` writes 0600 and atomically**, and **refuses a path inside a git
  working tree** (`--force` overrides). `os.WriteFile`'s mode applies only on
  create, so writing over an existing scratch file would otherwise leave a
  credential world-readable. `exec:` puts the value on the command's **stdin**,
  never in its arguments.
- **`grab` is cookie auth only.** It fetches from inside the browser with that
  origin's cookies and no `Authorization` header, so a token-auth API is out of
  reach this way. With a destination it writes 0600 and prints the path instead
  of the body.
- **`cuttle auth status`** reports, per domain, how many cookies the profile
  holds and when the first expires - never names or values. Cookies are not proof
  of a valid session, so treat a hit as "probably still signed in, navigate and
  look". It is the cheap check that stops a session re-running a login it did not
  need, and every avoided login is a credential handling event avoided.
- **`cuttle open --wait` / `--until`** hold the terminal while a human finishes
  something in the viewer - a captcha, an SSO redirect, a device approval -
  instead of the caller polling. `--until` takes `url:<glob>`, `gone:<glob>`,
  `title:<substring>` or `js:<expression>`.

## Picking ports

The browser verbs take `--cdp-port` and `--vnc-port`. Use them when the defaults
are taken:

```bash
cuttle up --cdp-port 9444 --vnc-port 6099
```

- **Ports are pinned only when `up` creates the container.** Every later verb -
  `up` itself (a restart, an idempotent `up`, `--recreate`), `status`, `open`,
  `downloads`, `secret`, `auth` and `grab` - discovers the instance's own ports,
  running or stopped, so afterwards you target it with just `--name` (and
  `--context`). `status` and every verb that needs the live session refuse a
  stopped instance and name the `up` that resumes it; none falls back to the
  default ports, which may be another instance's. `pw` and `jev-browse` exec
  inside the container and use no host port at all.
- **Port-shadow gotcha:** `docker run` errors on a docker-vs-docker clash, but
  **not** when a *native* process already owns the host port. `cuttle up` then
  prints a mapping that is silently dead - your client hits the other process.
  Verify with `lsof -nP -iTCP:<port> -sTCP:LISTEN` (want OrbStack/Docker), or check
  `curl http://127.0.0.1:<port>/json/version` names the engine you expect.
- **Moving an instance's ports takes `--recreate`.** A restarted container keeps
  the ports it was *created* with, so `--cdp-port`/`--vnc-port` on a plain `up` of
  an existing one warn and are ignored; `up --recreate --cdp-port N --vnc-port M`
  rebuilds it on the new ones (the persistent profile survives).

**`--name` is the other axis.** It runs a **separate** docker (local/ssh) instance -
its own container, profile volume and tunnel - so unrelated persistent sessions can
sit side by side. Give each its own ports and pass the same `--name` to every verb.
Two logged-in sessions you want to keep at once (two accounts on one site, say) are
two `--name` containers. For many disposable *identities* driven by code, run pool
mode (below) instead of multiple containers.

**Selecting an instance, once.** `--context` and `--name` are flags on `cuttle`
itself, not on a particular verb, so everything that reaches an instance honors
them - `cuttle pw` and `cuttle jev-browse` as much as `up`/`status`/`secret`. Each
resolves flag > env var > config > built-in default:

| | flag | env | config | default |
|---|---|---|---|---|
| context | `--context` | `CUTTLE_CONTEXT` | `default_context` | `local` |
| container | `--name` | `CUTTLE_NAME` | the context's `name` | `cuttle` |
| browser in it | `--seed` | - | the context's `seed` | `main` |

`--seed` is accepted only by the browser verbs (`pw`, `jev-browse`, `secret`,
`downloads`, `auth`, `open`/`viewer`); an instance-wide verb such as `up`, `down`
or `status` refuses it. See "Several browsers in one instance".

```bash
cuttle --name scraper up --cdp-port 9444 --vnc-port 6099
cuttle --name scraper pw snapshot        # before the verb: see below
export CUTTLE_NAME=scraper               # or select it for the whole shell
cuttle status
```

`cuttle pw` passes every argument to the bundled driver verbatim, so cuttle's own
`--context`/`--name`/`--seed` have to come **first**, ahead of the driver's verb and any
driver flag (`cuttle --name scraper pw snapshot`); from the first driver arg on,
everything is the driver's. Every other verb takes them in any position. A
context that stands for one instance can carry the name instead (`name =
"scraper"` in its stanza), and then plain `cuttle --context box pw snapshot`
reaches it.

## Pool mode

For many isolated identities behind one endpoint - no CLI, no viewer - run the
container directly with `--mode=pool` and select a seed per connection:

```bash
docker run --rm -p 9222:9222 --sysctl 'net.ipv4.ip_local_port_range=49152 65535' \
  ghcr.io/glim-sh/cuttle:latest \
  cuttle serve --headless=false --mode=pool --idle-timeout=600
```

```
http://127.0.0.1:9222?fingerprint=12345
http://127.0.0.1:9222?fingerprint=12345&timezone=America/New_York&locale=en-US
```

Each distinct `fingerprint` seed gets its own isolated Chrome with a stable,
coherent identity; point one CDP client per seed at the seed-parameterized URL.
Pool mode **requires** the seed: an unseeded connect or `/json/version` is a 400,
so a probing client can never spawn a direct-egress default browser by accident.
`--fingerprint=<seed>` on the server names a seed for unseeded connections if you
want one. Nothing in pool mode bounds how many seeds run at once except
`--idle-timeout` (set it) and your client's own seed ring, so size the container's
memory for the number of seeds you actually cycle. The mode is `CUTTLE_MODE` as an
env var and, like `--idle-timeout`, is fixed for the life of the container.

**Proxy per seed:** pass an authenticated proxy on the connect URL - cuttle strips
the inline credentials and answers the proxy `407` over CDP, so fork binaries that
reject inline creds still work. A direct seed, a seed on the server default proxy
and a connection passing `geoip=true` get forced WebRTC unless the connection pins
its own WebRTC handling policy; a connection passing `webrtc-ip` (any value,
`auto` included) always does. Forced WebRTC shows what Chrome shows without a
camera grant - one UDP host candidate named `<uuid>.local` - bound to loopback,
with STUN, TURN over UDP and ICE-TCP off: the page gathers no srflx and no UDP
packet leaves the real interface, and a page's own STUN server sees no Binding
Request where stock Chrome sends some. Real-time media connects only through a
TURN server over TCP or TLS, which Chrome dials through the proxy. The browser
keys this on the presence of `--fingerprint-webrtc-ip` alone, so cuttle passes it
without a value and looks up no exit IP for it. A connection's own `?proxy=`
without `geoip` or `webrtc-ip` pins a WebRTC handling policy instead, so ICE
gathers nothing and WebRTC's own DNS lookups (a TURN hostname) fail rather than
reach the local resolver. A connection's own `?proxy=` keeps the server's default
timezone (`CUTTLE_FINGERPRINT_TIMEZONE`, else UTC) unless it also passes
`geoip=true` or `timezone` and `locale` - set them together so the identity is
coherent. `CUTTLE_PROXY` sets a server-level default for every seed, and its geo
follows it without `geoip`.

## Running on a server

The amd64 image runs native on any Linux server:

```bash
docker run -d --restart unless-stopped --name cuttle \
  -p 127.0.0.1:9222:9222 --shm-size=2g \
  --sysctl 'net.ipv4.ip_local_port_range=49152 65535' \
  -v cuttle-profile:/data -e CUTTLE_KEEP_PROFILE=1 \
  ghcr.io/glim-sh/cuttle:latest
```

Bind CDP to `127.0.0.1` and reach it over an SSH tunnel
(`ssh -L 9222:localhost:9222 user@server`) - the tunnel is the auth boundary, CDP
has none of its own. `--shm-size=2g` avoids Chrome crashes under load. The
`--sysctl` gives the container the ephemeral port range Windows and macOS bind
from (49152-65535): a page reads that port off every WebRTC candidate, and
Linux's 32768-60999 is a tell (`cuttle up` and the Helm chart set it; docker
refuses it under `--network host`). Add
`-p 127.0.0.1:6080:6080 -e CUTTLE_VNC=1` for the viewer. The `ssh` backend
automates exactly this from the CLI.

The tunnel reaches CDP, not the daemon's loopback-only routes (secrets,
downloads, snapshots, per-seed state, the lease): docker delivers a mapped
port's connection from the bridge gateway, which those routes refuse. The
`ssh` backend calls them over `docker exec` instead; a client of your own, in
pool mode too, calls them from inside the container's network namespace - an
exec (`docker exec cuttle curl -s 'http://127.0.0.1:9222/downloads?fingerprint=<seed>'`)
or a sidecar sharing the pod's network.

**Keep the volume AND `CUTTLE_KEEP_PROFILE=1` together.** The volume alone is not
a durable identity: without the env the daemon treats the profile as disposable,
so every browser launch gets a new fingerprint seed and the saved logins are
re-injected onto it - one account on a shifting device, which is what account
anti-fraud correlates. The startup log states which one you have (`session
profile is durable` / `disposable`), and `GET /` reports `durable_profile`.
`cuttle up` sets both; a hand-written `docker run` must too.

**A proxy for a signed-in account:**

- Set it with `-e CUTTLE_PROXY=http://user:pass@host:port`. Timezone and locale
  follow the proxy's exit IP on their own; pin them with
  `CUTTLE_FINGERPRINT_TIMEZONE` / `CUTTLE_FINGERPRINT_LOCALE` only when the exit
  does not geolocate where it really is. With both pinned, a launch makes no
  exit-IP lookup at all.
- Keep the exit sticky: one account, one exit region. A login that moves between
  regions reads as a takeover.
- Never route the browser through a TLS-intercepting proxy (an egress gateway
  that injects credentials by terminating HTTPS with its own CA). The site then
  sees the gateway's TLS handshake, often HTTP/1.1 only, under a Chrome user
  agent - a mismatch no fingerprint setting can repair. Give Chrome a plain
  `CONNECT` tunnel to the proxy; check `https://tls.peet.ws/api/all` from the
  browser if unsure.

**The viewer is loopback-only and unauthenticated.** It serves plain HTTP; the
`-p 127.0.0.1:PORT` mapping is the security boundary. Whoever reaches the port
drives the browser, and can also take screenshots, record the session and
disconnect other viewers through its API. Never bind it publicly; reach it from
elsewhere through a tunnel or an authenticated HTTPS proxy (see "The viewer
needs a secure context" above).

**Probes and metrics** live on the CDP port and never launch a browser:

- `GET /healthz` - liveness: 200 while the daemon serves HTTP and its pool lock
  can be taken; 503 `wedged` if the lock is stuck. Use it for `livenessProbe` and
  `docker --health-cmd`. Do not probe `/json/version`: that endpoint launches a
  browser on demand, and in pool mode refuses an unseeded request outright.
- `GET /readyz` - readiness: 200 when attaches will work; 503 with a `reason`
  while the daemon drains at shutdown, when a headed browser's X display is
  gone, when the data dir is not writable, or when the session browser has
  failed to launch 3 times in a row.
- `GET /metrics` - Prometheus text: `cuttle_browsers_active`,
  `cuttle_cdp_connections_active`, `cuttle_cdp_attaches_total`,
  `cuttle_browser_launches_total{result}`, `cuttle_browser_launch_seconds`,
  `cuttle_browser_exits_total{cause}`, `cuttle_state_captures_total{result}`,
  `cuttle_state_injects_total{result}`, `cuttle_state_inject_seconds`, plus the
  Go runtime and process collectors.
- `GET /` - the CLI's briefing JSON (live browsers and their connections, the
  daemon's `version` and its `data_dir`); it predates the probes and stays for
  `cuttle status`.

The helm chart wires both probes by default (`probes.*` in values.yaml).

## Remote agents over MCP

An agent in another container or on another host drives the session over one
authenticated HTTPS endpoint instead of raw CDP. `--remote-listen` opens a second
listener in the daemon; CDP, the loopback API and the viewer stay inside the
container (unless `--trust-network-peers` opens the viewer and CDP to your own
devices, below), and the agent never holds a long-lived cuttle credential when an
egress gateway injects its bearer. Session mode only. Nothing changes for a
daemon started without it.

| Flag | Env | Meaning |
|---|---|---|
| `--remote-listen` | `CUTTLE_REMOTE_LISTEN` | listen address, e.g. `:8080`; off when empty |
| `--public-url` | `CUTTLE_PUBLIC_URL` | the HTTPS origin people and agents reach that port at; links are built from it and browser `Origin`s are checked against it, never against forwarded headers |
| `--principals-file` | `CUTTLE_PRINCIPALS_FILE` | one `<name> sha256:<hex> [seed=<name>]` line per caller |
| `--viewer-upstream` | `CUTTLE_VIEWER_UPSTREAM` | the viewer served at `/`: `unix:/path` (default `unix:/tmp/cuttle-viewer/viewer.sock`) or a loopback `http://host:port` |
| `--trust-network-peers` | `CUTTLE_TRUST_NETWORK_PEERS` | serve the viewer and raw CDP to any caller outside the pod without a credential (see "One URL for your own devices"); off by default |

With it on, the CDP listener binds `127.0.0.1` whatever `CUTTLE_HOST` says, the
image's entrypoint moves the Selkies viewer off its port onto that Unix socket
(in a `0700` directory), and the daemon runs one bundled `playwright mcp` child
per seed in use (`main`'s on `127.0.0.1:8931`), attached through its own CDP mux,
so humanized input and `{{cuttle:NAME}}` substitution apply to every remote
action. A child starts with its seed's first MCP session and stops when the
last one ends. It runs with `--no-webmcp`, so a page cannot add tools of its
own, and is restarted with backoff like Chrome.

**Principals.** A principal is a caller (an agent group). Mint a token outside
cuttle and keep only its hash in the pod:

```bash
TOKEN=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')
printf 'hq sha256:%s\n' "$(printf %s "$TOKEN" | sha256sum | cut -d' ' -f1)" >> principals
```

A line may carry a third field, `seed=<name>`, naming the browser the principal
drives; `main` is the instance's original browser and the default, any other
name gives the principal a browser of its own (see "Several browsers in one
instance"), and an invalid or reserved name, any other third field or a fourth
fails the load. The file is re-read on `SIGHUP` and whenever its
size or mtime changes (a projected Secret update), and a missing or invalid
file refuses every bearer until it is valid again. Revoke a caller by deleting
its line: its outstanding links, viewer sessions (sockets included), file
handles, lease and browser session end with the reload. Moving a line to
another seed revokes the same way.

**Routes.** Each takes one kind of credential; only the viewer has two:

| Route | Credential | What |
|---|---|---|
| `POST /mcp` | `Authorization: Bearer` | the MCP endpoint, stateless (no session id) |
| `GET /files/{h}` | bearer, same principal | a download handle from `cuttle_download`, valid 1 h |
| `GET`/`POST /t/{ticket}` | the one-time link | the handoff page; GET never spends it, POST does |
| `/json`, `/json/*`, `/devtools/*` | trusted network peer only | raw CDP, the same handlers as the internal listener (see below) |
| `/fingerprint/<seed>/json...`, `/fingerprint/<seed>/devtools/*` | trusted network peer only | the same, for one seed (see "Several browsers in one instance") |
| `/` (every other path) | viewer cookie, or a trusted network peer | the viewer, proxied (any path, any WebSocket); `/v/...` is the same path without the prefix, so older links keep working |
| `GET /healthz`, `/readyz` | none | the probes |

A bearer never opens the viewer or CDP, and a viewer cookie never opens `/mcp`
or CDP. Without `--trust-network-peers`, CDP answers 403 here.

**One URL for your own devices.** With `--trust-network-peers` the public URL
is also the viewer and a CDP endpoint for any caller whose TCP peer address is
neither loopback nor one of the pod's own addresses (read from the interfaces
on every decision, so an address added later still counts as the pod's), and
whose `Host` is the public URL's host and port. No header decides it - not
`X-Forwarded-For`, not an ingress's identity headers. Since network position is
ambient, a request another site makes your browser send (`Sec-Fetch-Site`
`cross-site` or `same-site`) reaches the viewer only as a top-level GET
navigation (`Sec-Fetch-Dest: document`, so never in a frame), the line the
viewer cookie's `SameSite=Lax` draws, and every viewer response carries
`frame-ancestors 'self'`. CDP discovery refuses every request a page makes (any
`Sec-Fetch-Site` but `none`, a socket handshake included); a `/devtools/`
socket is the Origin rule's to judge, which admits DevTools' own
`devtools://` Origin.
A query string on `/json` is dropped: launch options (proxy, timezone,
fingerprint flags) come from the pod's configuration, never from the caller. Open
`https://<public-url>/` in a browser for the viewer, or attach a driver:

```bash
playwright-cli attach --cdp=https://<public-url>
# or chromium.connectOverCDP('https://<public-url>')
```

`/json/version` and `/json/list` advertise `wss://<public host>/devtools/...`
there (never a forwarded Host), and each tab's `devtoolsFrontendUrl` is a
`devtools://devtools/bundled/inspector.html?wss=...` link for your own Chrome's
address bar. The socket goes through the daemon's CDP mux exactly as on the
internal listener: humanized input, `{{cuttle:NAME}}` substitution, the Origin
rule (a page's WebSocket, the viewer's own origin included, is refused), and no
lease of its own - like an in-container CDP client that never asks for one, it
drives alongside whoever holds it.

This is **only safe when the remote port is reachable solely through an
authenticated ingress**: a NetworkPolicy that admits nothing but the ingress
proxy to the port (`ingressFrom` naming the proxy's pods, not a whole cluster -
an empty `namespaceSelector: {}` admits every pod), and an ingress that admits
only your devices (a tailnet ingress whose ACL lists only them, say). Then a
peer that is not the pod came through both, while the browser in the pod can
only originate from loopback or the pod's own address, so the agent's tab is
refused. Things that break that:

- a path to the port that skips the ingress: a NodePort, a `docker -p` mapping
  another host can reach, and the pod's own node - most CNIs admit the node
  (and any `hostNetwork` pod on it) to a local pod past NetworkPolicy, so
  anything running there is a trusted peer;
- a network that rewrites the pod's own connection to its Service or published
  port to another source (kube-proxy hairpin masquerade, a userland port proxy);
- an ingress the pod's own browser can reach.

Before relying on it, check from inside the pod that both the Service address
and `https://<public-url>/json/version` are refused.

**What an agent gets.** Every Playwright MCP tool except `browser_resize` (it
would break the persona's screen), `browser_install` and
`browser_run_code_unsafe` (code in the Playwright process, inside the pod), and
no tool a page offers over WebMCP, plus:

| Tool | Does |
|---|---|
| `cuttle_status` | signed-in domains (shape only), stored secrets (names, source, bound origin), the lease holder, every open tab |
| `cuttle_viewer_link` | a one-time viewer link, 1-30 min (default 15); minting it touches no tab |
| `cuttle_wait` | waits for `url:<glob>` (`*` is any run, all else literal), `gone:<glob>`, `title:<text>` or `secret:<NAME>` across all tabs, up to 15 min, with progress every 15 s; the current page's URL and title are read at the return and at most once per progress message, and not at all before the session has acted, so a wait never opens a tab or takes the lease |
| `cuttle_secret_capture` | stores a value from the session's current page (selector or clipboard) bound to that page's origin; answers only the name, sentinel, origin and length |
| `cuttle_request_secret` | a one-time form link that asks the person for a credential |
| `cuttle_download` | size, type, sha256 and a `/files/{h}` url for a download; text under 40 KB inline; a file written to in the last second is not served: `latest` answers "still downloading - retry" while the newest download is unsettled, and a named file gets the same answer until it settles |

The rules around them:

- **Shared tabs.** Every principal and the person share every tab of the
  browser: `browser_tabs` lists, selects and closes any of them, and nothing
  records who opened which. Each principal's Playwright session has a current
  tab of its own choosing. A new session - a principal's first call, the first
  call after the 30-minute idle close, the first after a restart - opens a
  fresh tab before it forwards that call, so it never starts on the tab the
  person is looking at. cuttle never closes a tab it opened; agents are told to
  close what they opened. Anyone can navigate or close a principal's current
  tab, and a close makes a neighbour current, which can be the person's tab;
  so the server's instructions tell agents to take a `browser_snapshot` before
  acting after `cuttle_wait`, a handoff or any pause.
  Two clients on one token share one current tab and one lease token, and their
  calls run one at a time. All principals on one seed share its cookies - on
  `main` that is the person's own browser. Agents that must not see each
  other's tabs go on separate seeds, and callers that must not reach each
  other's browsers at all go in separate instances.
- **The lease.** A driving call (any tool not marked read-only, with
  `browser_tabs` list the only read-only `browser_tabs` action; a capture; and
  the fresh tab a new session opens first) takes the session lease as
  `mcp:<principal>`; while `cuttle pw` or another principal holds it the call
  is refused with the holder's name and age, and read-only calls still pass.
  Free a stuck lease with `cuttle pw --takeover`: the evicted principal's
  driving calls are then refused for one lease lifetime (120 s) instead of
  taking it back.
- **Masking.** Every text result has each stored secret and each live password
  field's value replaced by its sentinel before it leaves the daemon. Images
  cannot be masked, so after any capture every `browser_take_screenshot` on
  that seed, on any tab and from any principal, is refused for 30 s. Allowed
  screenshots temporarily bring the session's current tab to front and restore
  the previous front tab afterwards, including when the screenshot fails. `cuttle_download` never
  serves Playwright's own
  snapshot and screenshot files, which hold page text unmasked. `browser_find`
  is answered by cuttle from the masked snapshot (Playwright's arguments and
  output, inline only - no `filename`; the regex runs as RE2, so lookarounds
  and backreferences are refused), so a search never matches on a masked
  value. A password field the page cannot be read for (a native dialog is
  open) stays masked with its last-read value. To learn the current page's
  origin, URL and title or a captured value, cuttle makes an internal
  `browser_evaluate` call in the page's main world - at a capture, a typed
  sentinel's origin check, and a wait's return and progress - whose result
  never reaches the agent; a page's own script can observe those reads.
  Masking keeps a value out of
  results by accident, not from an agent set on reading it: one that evaluates
  script in a page can read what is typed there.
- **Bindings.** A secret bound to an origin (`cuttle secret set --origin`, a
  capture, a request form) is typed only into that origin; an unbound one can be
  typed by any principal into any site. A `browser_type` or `browser_fill_form`
  whose `{{cuttle:NAME}}` is unknown, expired, embedded in other text, or bound
  to an origin other than the current page's (its `location.origin`, read just
  before; when that read fails this check is skipped) is refused before it
  reaches Playwright, naming the fix (`cuttle_request_secret`,
  `cuttle_secret_capture`). Either way the fill itself refuses a bound value in
  a frame of another origin, which covers a target that is not a ref in the
  page's own document (a child frame's `f<N>e<N>` ref, or a selector, which may
  enter a frame).
  `cuttle secret list` shows each one's binding. A capture may replace only an
  earlier capture bound to the same origin, never a secret set on the host or
  typed into a form.
- **Recovery.** When the Playwright session behind a principal is lost the agent
  is told its refs and tab selection are gone and the call may not have
  completed. A call that fails on a closed target is retried once, and only when
  Chrome was relaunched under it (the running browser changed); a call whose
  tab closed under it in the same browser is not replayed, since it may have
  done its work. An upstream session idle for 30 minutes is closed; the next
  call opens a new one, in a fresh tab.

**The browser is inside the boundary.** An agent steers a tab, and a page on
`127.0.0.1` would pass every loopback check the internal listener makes. So in
remote mode the internal listener refuses any request a browser makes to it
(one carrying `Sec-Fetch-Site`, or any Host that is not loopback, which is what
a DNS name for 127.0.0.1 sends), the Playwright MCP child accepts only a random
Host name the daemon generates per start, and the entrypoint installs a managed
`URLBlocklist` policy for `localhost`, `127.0.0.1`, `[::1]` and `0.0.0.0`. The
viewer has no authentication of its own, which is why it listens on a Unix
socket here: no page can reach one. Point `--viewer-upstream` at a loopback port
only for a viewer that authenticates itself, since a page reached through a DNS
name for 127.0.0.1 would load it, see the desktop and send input.

**The handoff.** `cuttle_viewer_link` answers a `https://<public-url>/t/<ticket>`
link for the agent to send; minting it brings no tab forward, so the person
sees whatever tab is in front of the principal's seed, whose window the redeem
starts if needed and raises. Opening it shows who asked and why with one button,
so a chat app's link preview cannot spend it; the button POST redeems it once,
sets a `__Host-` session cookie for the rest of the link's lifetime and lands on
the viewer at `/`. At expiry the daemon closes the viewer's socket and ends its streams. `cuttle_request_secret`
links to a form showing the principal, the name, the origin the value will be
bound to (editable) and the reason; the value goes to the session's secret store
(`source=human-form`) and is typed only into that origin. Links and viewer
sessions live in memory: a restart ends all of them.

**On Kubernetes**, set the chart's `remote.*` values:

```yaml
remote:
  enabled: true
  publicURL: https://cuttle.example.ts.net
  principalsSecret: cuttle-principals   # key `principals`
  ingressFrom:
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ingress}}
  trustNetworkPeers: false              # true: viewer + CDP at the public URL, see above
```

The Service then exposes only the remote port (named `remote`), the
NetworkPolicy admits `ingressFrom` to it and nothing else, and both probes move
to it. Point one TLS ingress at that port for every route; a gateway that
injects the bearer should do so on `/mcp` and `/files/` only, never on `/t/` or
the viewer, which a person opens in a browser. `trustNetworkPeers: true`
renders `CUTTLE_TRUST_NETWORK_PEERS=1` and refuses to render without
`ingressFrom`, since the NetworkPolicy is half of what makes it safe.
`metrics.podAnnotations` is ignored here: `/metrics` stays on the loopback CDP
port.

## Several browsers in one instance

A session-mode instance in remote mode can run more than one browser. Each one is a
**seed**, with its own Chrome, profile, cookies, fingerprint, session lease, secrets and
downloads. The browser every instance already had is the seed `main`: it is always on,
relaunches itself, and keeps its data where it always was, so an instance with no seeds
configured behaves exactly as before.

Everything else is the instance's, shared by every seed:

- the proxy, timezone, locale and screen; there are no per-seed settings;
- the one display and its viewer;
- the trust boundary. Every trusted network peer of the instance reaches every seed in
  it, and there is no per-seed authorization.

So keep callers that must not reach each other's browsers in separate instances, for
example one instance for the owner only and another shared with unattended agents.

**A principal line binds a seed.** The optional third field of a principal line names
its seed:

```
hq     sha256:<hex>                 # drives main
alice  sha256:<hex>  seed=main      # the same
bot    sha256:<hex>  seed=work      # drives its own browser, "work"
```

- **Names:** a lowercase letter, then up to 31 lowercase letters, digits or `_`
  (`^[a-z][a-z0-9_]{0,31}$`). `state` and `logs` are reserved, because they are
  directories of the data dir. An invalid or reserved name fails the load like any
  other bad line, and a failed load refuses every bearer until the file is valid again.
- **Only bound seeds exist.** The daemon accepts a non-main seed only while some
  principal line binds it; any other name is refused everywhere - on CDP, on the
  loopback routes and in the CLI. Principals are read only with `--remote-listen`, so
  seeds need remote mode. Several principals may bind the same seed, and then share
  its tabs and contend for its one lease, like principals on `main`. Unbinding a
  running seed refuses every new connection to it, but its Chrome and any CDP client
  already attached stay until that client leaves and the idle reap stops it.
- **The fingerprint is not the name.** Each seed draws a random fingerprint the first
  time it starts and keeps it in `<data_dir>/<seed>.seed`. Names recur across
  instances, and a fingerprint must not.
- **A rebind is a full revoke.** Moving a principal to another seed, or deleting its
  line, ends its outstanding links, viewer sessions, file handles, lease and browser
  session with the reload. A call admitted under the old binding cannot mint a link
  or file handle after the reload, and links minted under the new one survive it.

**Start on first use, stop when idle.** A non-main seed's Chrome launches the first
time something needs it: an MCP call from a principal bound to it, a `cuttle --seed`
verb, a CDP request on its route, or the redeem of a viewer link minted for it.
`--idle-timeout` reaps it, 15 minutes by default (`0` turns reaping off), but never
while it is busy, meaning while any of these holds:

- a CDP client is connected;
- its lease is live;
- a link minted for it has not expired;
- a viewer session for it is open;
- a file handle minted for it has not expired;
- a viewer is open while its window is in front or holds the focus;
- its Playwright MCP child is still running.

On reap the daemon captures the seed's cookies, stops Chrome and drops its secrets;
the next use starts it again and re-injects the capture (with `--keep-profile` the
profile dir itself is kept too). So cookies survive a reap and a pod restart, and
secrets survive neither. A seed's capture stays marked for re-inject even if its line
is removed, so binding the name again brings its logins back.

**What each seed gets over MCP:**

- **A Playwright MCP child of its own,** started with the seed's first session and
  stopped after its last. `main`'s stays on `127.0.0.1:8931`; another seed's takes a
  free port and attaches at `/fingerprint/<seed>`. Every child runs with
  `--no-webmcp` and accepts only its own random Host name.
- **Its own downloads.** A child writes to `<data_dir>/<key>/Downloads` (`main`'s key
  is `__default__`), so a principal's `cuttle_download` finds only its seed's files.
- **Nothing crosses seeds.** Two seeds hold two leases, two secret stores and two
  screenshot holds, and no value of one seed is a mask pair in another's results.
- **Capabilities carry the seed.** Links, viewer sessions and file handles each carry
  it, so a link opens the seed it was minted for, and a `cuttle_request_secret` form
  stores into that seed.

**One display, shared.** Every seed's window opens on the instance's one X display,
and the viewer shows whichever window is in front. Two fixes keep a handoff usable:

- **The phone keyboard follows X input.** The focus stream samples only the browser
  whose window has X focus (see "One browser per container").
- **No other seed's window stays in front.**
  - Redeeming a viewer link raises its seed's window, and that seed becomes the
    front seed.
  - A driver's new tab opens in front of its own window, as Chrome opens it, and
    raises that window. Once Chrome has answered the `Target.createTarget`, the
    daemon raises the front seed again, or `main` if the front seed is not running,
    so a new tab in another seed shows for a moment at most. The daemon never asks
    Chrome for a background tab: with a driver attached, one reads
    `outerHeight == innerHeight`, a window with no tab strip.
  - After any other non-main seed's Chrome launches, the daemon raises the front
    seed again, or `main` if the front seed is not running.

What stays shared is accepted: the person can see, click into and type into any
seed's window, and keyboard focus and the clipboard are one for all seeds. A
clipboard capture reads whatever the person last copied, for any seed. If that
matters, use separate instances.

**Raw CDP per seed.** Every seed has the root form's discovery and socket routes
under a prefix:

```
GET /fingerprint/<seed>/json/version   /json/list   /json
GET /fingerprint/<seed>/devtools/...
```

- **Where they are served:** on the internal listener, and on the remote listener only
  for trusted network peers, with the same handlers and rules as `/json` and
  `/devtools/` (see "One URL for your own devices"). A path seed wins over a
  `?fingerprint=` query.
- **The prefix carries through.** Discovery advertises the prefixed form in
  `webSocketDebuggerUrl` and in each tab's `devtoolsFrontendUrl`, so a client that
  follows discovery stays on its seed.
- **`main` keeps both forms.** `/fingerprint/main/` and the root form both name
  `main`, and count as the same browser for connection accounting.
- **Pages cannot use them.** An unbound name is refused, and in remote mode the
  internal listener refuses every request a browser makes, so a page cannot start
  or drive a seed through discovery.

```bash
playwright-cli attach --cdp=https://<public-url>/fingerprint/work
```

**The CLI's `--seed`.** A context can name a seed (`seed = "work"` in its stanza),
or a verb can take `--seed`, which wins. It goes before the driver's verb on `pw`,
like `--context` (see "Picking ports"):

```bash
cuttle --context box --seed work pw snapshot
```

- **`main`, or no seed, is unchanged byte for byte:** driver session `cuttle`, workdir
  `/data/__default__/Downloads`, the root CDP attach. An old CLI keeps working against
  `main`.
- **Any other seed** gets its own driver session `cuttle-<seed>`, an attach to
  `http://127.0.0.1:9222/fingerprint/<seed>`, the workdir
  `<data_dir>/<seed>/Downloads`, and `?fingerprint=<seed>` on every loopback call
  (the lease, the inline secret gate, `/snapshot`, `/mask`, `/window/raise`), so its
  lease, secrets, snapshots, masking and downloads are its own. The CLI starts the
  seed's browser first if it is not running.
- **Two contexts, one pod.** Two contexts can point at the same instance with
  different seeds and drive two browsers side by side.

**Rollout and rollback.** Roll the image out first, then the principal lines, then the
CLI; roll back in reverse.

- **Image before lines.** An older image accepts at most `seed=main`, and any other
  `seed=` there refuses every bearer. Write non-main lines only once a seed-aware
  image is live, and remove them before rolling the image back.
- **A removed seed's files stay on disk:** its dir `<data_dir>/<seed>/`,
  `<seed>.seed` and `state/<seed>.json`. They are never attached to `main` or to
  another seed; delete them by hand, or bind the same name again to pick them up.
- **A restart loses memory state:** links, viewer sessions, file handles and secrets,
  for every seed.
- **Old and new CLIs:** an old CLI reaches `main` unchanged. A new CLI with a non-main
  seed against an image without seeds is refused.

## Engine swap

The image bakes our stealth-Chromium build at `/opt/browser/chrome` and selects it
with `CUTTLE_BROWSER_BINARY`. Point that variable at another Chromium-family
binary present in the container to swap engines.

## Triage

- **"is running but CDP is not answering" / "started but CDP never came up."**
  Usually a stale container from a previous `cuttle up` that failed because the host
  port was taken. Current `cuttle up` auto-removes such zombies; on an older build
  run `cuttle up --recreate`. `cuttle status` prints a log tail with the real cause.
- **Graceful down matters.** `cuttle down` does `docker stop -t 15` so Chrome exits
  clean, which avoids crash-restore junk tabs. Never `docker rm -f` a running
  cuttle - the SIGKILL makes Chrome record a crash.
- **A crash on a `service_worker` target is a client bug, not detection.** Older
  `playwright-core` asserts on a service_worker target with no `browserContextId`.
  `cuttle serve` patches the shape so clients do not trip; with your own Playwright,
  pass `serviceWorkers: "block"` to `newContext`.
- **Chrome's container log noise is not a stealth failure.** `vkCreateInstance:
  Found no drivers`, `Automatic fallback to software WebGL`, dbus connect failures,
  `Failed to adjust OOM score` and `GPU stall due to ReadPixels` are expected on a
  headless host. Never add `--enable-unsafe-swiftshader`: it exposes the raw
  software renderer and makes the fingerprint worse.

### Phone keyboard smoke check

Install Playwright and its WebKit browser outside the image, then run against
a disposable viewer container (the script opens and closes its own test tab):

```sh
CUTTLE_PLAYWRIGHT_MODULE=/absolute/path/to/playwright/index.mjs \
CUTTLE_VIEWER_CDP_URL=http://127.0.0.1:9222 \
CUTTLE_VIEWER_URL=http://127.0.0.1:6080/ \
node packages/cuttle/test/smoke/phone-keyboard.mjs
```

On a physical iPhone, repeat field taps, ordinary text taps, password-manager
paste, SMS suggestions, composition, and remote blur. Check that the video
stays visible above the keyboard. DOM focus in WebKit emulation does not prove
that iOS displays the software keyboard.
