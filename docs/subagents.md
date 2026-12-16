# SessionMan MCP ExternalSubagents

SessionMan exposes `StartExternalSubagent`, `SendExternalSubagentMessage`, `StopExternalSubagent`, `ListExternalSubagentSessions`, and `TrimExternalSubagent` over stdio MCP.

The first task message starts with `[sm:subagent]` on its own line. The marker stays
in the native transcript so ordinary and recent session lists hide the session by
default, even after the MCP connection ends. Use `--include-subagents` to include
discovered child sessions. Unmarked historical sessions retain their native classification.

These are explicitly SessionMan tools, not official Claude subagents. The selected
native agent executes directly, without a Claude relay inference call. Claude chooses
the combination and any orchestration; SessionMan imposes no review/voting workflow.

## Presets: one collection for `sm` and MCP

A preset is a named, user-confirmed choice of agent, model and effort plus a
description of when to use it. The same collection serves the bare `sm` home
screen and the `ExternalSubagent` choices; there is no separate MCP list.

```text
~/.sessionman/presets/
  deep-review/
    PRESET.md
  daily/
    PRESET.md
```

The directory name is the preset name (an ASCII letter or digit, then letters,
digits, `_` or `-`, at most 64 characters). `PRESET.md` holds a front matter
block and the description:

```markdown
---
agent: codex
model: gpt-5.6-luna
effort: low
---

Read-only research and code review. Not for large refactors.
```

- `agent`: `agy`, `claude`, `codex` or `pi`.
  Native ExternalSubagent adapters exist for `agy`, `claude`, `codex` and `pi`.
- `model`: the exact native model ID, passed unchanged to `--model`. Pi needs
  `provider/model`. No fallback model is ever used.
- `effort` (optional): omitted means the agent's native default and is shown as
  "native default". Explicit levels: Codex `none`, `minimal`, `low`, `medium`,
  `high`, `xhigh`, `max`, `ultra` (the creation flow offers only the levels Codex
  lists for the chosen model; a manually entered model shows them as
  unverified); Pi `low`, `medium`, `high`, `xhigh`, `max` (`--thinking`);
  agy and Claude `low`, `medium`, `high`, `xhigh`, `max` (`--effort`; per-model support
  unverified). Pi `off` and
  `minimal` are rejected: for Codex-backed models Pi sends no effort for `off`
  (the server default, medium for gpt-5.6-luna, applies) and sends `low` for
  `minimal`. ExternalSubagent reports compare explicit effort with available
  native evidence; agy provider effort remains unverified (see
  [Effort verification](#effort-verification)); interactive launch passes the
  level but cannot check it.
- `optimal_context_tokens` (optional): integer optimal working context token
  threshold for ExternalSubagent context monitoring. Defaults to `25000` when
  omitted; set `0` to disable context threshold notifications.
- The description is the Markdown body. `name` and `description` keys in the
  front matter and unknown keys are rejected, so there is one authority.

`SM_SUBAGENT_HOME` replaces `~` for both the collection and the SessionMan MCP
configuration/state in isolated environments; it does not change native
credentials.

### Create and manage from `sm`

Running `sm` with no arguments shows **New session · Presets** first, with
`+ Create preset…` as its last entry, then recent sessions for the current
workspace and globally. Enter on a preset starts a new native session in the
current directory with exactly that agent, model and effort; Enter on a recent
session continues it as before. `sm <agent>` direct launch is unchanged.

`+ Create preset…` asks for the agent, the model (listed when the agent exposes
a reliable list; otherwise the limitation is shown and the exact ID is typed),
the effort, a name and a description, then shows a summary with
`Save and start`, `Save`, `Back` (change any entry) and `Cancel`. Saving writes
the directory atomically and runs no inference; listing models only reads model
metadata. Duplicate or invalid names are rejected with the other entries kept.
Cancelling leaves nothing behind.

Press `m` on the home screen to manage the highlighted preset (or choose one):
View (configuration and availability status separately), Edit, Rename,
Duplicate (an independent copy, no inheritance), Delete (asks for the named
preset; never touches sessions, native agents, credentials or running work) and
Start new session. Invalid entries are listed with their error and file
location, can be repaired or deleted, and never hide other presets or recent
sessions. Hand edits to `PRESET.md` appear on the next screen or MCP request.

If a native agent is missing at start, SessionMan shows the reason and offers to edit
the preset or go back; it never substitutes another agent, model or effort.
Native rejection of a model or effort is the native agent's error.

### Presets and the SessionMan server

The presets collection (`~/.sessionman/presets/`) is the whole configuration. There is no SessionMan switch or
permission file. Agents launched through `sm` (`sm claude`, `sm codex`) get the
SessionMan MCP server and the ExternalSubagent tools automatically. A plain `claude` started without `sm` gets them only if you register the server yourself: `claude mcp add --scope user sessionman -- "$(command -v sm)" mcp serve`.

```sh
sm preset list
sm preset show codex-review
sm claude
```

- `sm preset list` shows the collection with static readiness, limits and
  invalid entries; `sm preset show <name>` shows a single preset's detail.
  Static checks do not verify login or model access; those are established per
  execution. No native-default model or automatic fallback is used.

New work reads the current collection. Existing ExternalSubagents retain their
original combination: an edited, renamed or deleted preset rejects
continuation and queued work instead of rebinding it, and running work is never
stopped or switched by a change.

### Migrating from `subagents.json`

`~/.config/sessionman/subagents.json` (its `enabled` switch, the earlier
`default`/`options` keys and the later `grants`) is no longer read. SessionMan
ignores the file if it exists and never rewrites it; you can delete it. To
migrate:

- Move each former option into its own preset once (a former option with
  several `efforts` becomes one preset per effort you use; a former
  `enabled: false` option is simply not moved):

  ```sh
  mkdir -p ~/.sessionman/presets/codex-review ~/.sessionman/presets/pi-review
  printf -- '---\nagent: codex\nmodel: gpt-5.6-luna\neffort: low\n---\n\nResearch and code review using native Codex.\n' > ~/.sessionman/presets/codex-review/PRESET.md
  printf -- '---\nagent: pi\nmodel: openai-codex/gpt-5.6-luna\n---\n\nIndependent research and code review using Pi.\n' > ~/.sessionman/presets/pi-review/PRESET.md
  rm ~/.config/sessionman/subagents.json
  ```

- A former `enabled: true` needs no replacement: `sm claude` and `sm codex`
  attach SessionMan; the earlier `enable`/`disable` subcommands no longer exist.
- A former grant's `bounded-write` with `writable_roots` has no replacement:
  what an agent may write is decided by its own native configuration, or
  bypassed per call with `mode: "yolo"`; see
  [Permission mode and isolation](#permission-mode-and-isolation).
  Its `approval` has no replacement because `never` was the only value.
- A former grant's `auth.path` becomes the native agent's own variable
  (`CODEX_HOME`, `PI_CODING_AGENT_DIR`) in the environment SessionMan runs in, or
  nothing when it was the default directory.

## Permission mode and isolation

Permissions belong to the native agent, not to SessionMan. Each `ExternalSubagent`
call picks one `mode`, fixed for that ExternalSubagent:
`SendExternalSubagentMessage` and queued work reuse it and cannot change it.

| `mode` | Claude | Codex | Pi | agy |
| --- | --- | --- | --- | --- |
| `normal` | No permission flags: Claude's own settings decide | Native approval and sandbox configuration | Native tools with `--no-approve` | Native configuration, no bypass flag |
| `yolo` | `--dangerously-skip-permissions` | Thread `sandbox: "danger-full-access"` and `approvalPolicy: "never"` | No additional permission flags | `--dangerously-skip-permissions` |

- `normal` uses the native agent's configuration. Codex app-server receives no
  approval or sandbox override; approval requests that need a human are denied
  because this channel is headless. Claude refuses tools its settings do not allow.
- `yolo` bypasses the agent's permission checks and sandbox entirely. Use it
  only where the agent may do anything the user could.
- Pi has no tool sandbox to bypass, so `yolo` adds no permission flags. Its
  headless transports retain `--no-approve`, which ignores project-local files;
  this is a project trust option, not an instruction to approve tool calls.
- `isolation` is independent of `mode`: it only chooses where the agent works.
  See [Isolation](#isolation).

Preset flags apply to the native streaming process. Codex `user_config: false`
is rejected before execution: app-server loads its `CODEX_HOME` configuration
and cannot honor the exec-only `--ignore-user-config` behavior. There is no
exec fallback. Pi `user_config: false` disables skills and prompt templates. Claude excludes
user settings via `--setting-sources project,local`; agy ACP disables default
customizations. These are the supported native customization controls, not an
isolated credential or configuration store. All transports use the same logical
request and per-agent mappings in `internal/agentparams`.

For interactive Codex launch/resume, `user_config: false` is also unsupported;
Codex headless exec supports it through `--ignore-user-config`. Ordinary agy
CLI launch/continue cannot disable user customizations through the verified ACP
option and rejects `user_config: false`.

### Authentication

agy uses native keyring credential resolution without an identity override. It
does not use the Codex/Pi file-source discovery described below, and has no
authoritative account-status query.

Authentication is discovered, not configured. Before every turn SessionMan selects
the native agent's own credential directory, which is `CODEX_HOME` or
`PI_CODING_AGENT_DIR` from its environment, otherwise `~/.codex` or
`~/.pi/agent` (`SM_SUBAGENT_HOME` never changes it), and pins the native
process to it through that variable. Each report carries an
`Auth source for this turn:` line with the variable and directory. SessionMan runs
no login or readiness check of its own: whether the directory can serve the
preset's model is decided by the runtime, which resolves models and credentials
with its own rules and reports a failure in its native stream. A relative
`CODEX_HOME` or `PI_CODING_AGENT_DIR` fails before any work starts.

Inherited environment variables whose names look like credentials (`*KEY*`,
`*TOKEN*`, `*SECRET*`, `*PASSWORD*`, `*CREDENTIAL*`, `*AUTH*`, `*COOKIE*`,
`AWS_PROFILE`) are removed from the native process. Without this, Pi would
silently use an inherited `OPENAI_API_KEY` when the directory has no login.
SessionMan never copies credentials between runtimes. Identity means the directory;
the login method, provider and account inside it are not checked.

## Claude discovery and background delivery

MCP initialization includes a preset DATA catalog read from the collection:
names, execution agents, exact models, effort, the user's descriptions, whether
each preset is callable as ExternalSubagent, its mode and auth behavior,
static prerequisites, and invalid entries with their
location. The same collection supplies the selectable `model` values (callable
presets only). `ExternalSubagent` tool metadata
carries only a compact index (one line per preset: agent, model,
effort, callability, description) because hosts truncate tool descriptions
(Claude Code keeps 4096 characters); limits are only in
the initialization data. With no presets the catalog says so and that the user
creates them in `sm`; none are generated. Static checks do not verify login or
model access. Session listing reports created objects, not presets.
A call result notes when presets changed since initialization.
Initialization instructions are a connection snapshot. After saving, renaming or
deleting a preset, `sm` says whether running SessionMan MCP connections still show
the old list and to reconnect (`/mcp`) or restart Claude. New calls always use the saved preset; a call
result notes when the collection changed since the connection initialized. A
fresh `tools/list` reads the current collection.

Restart or reconnect the host for tool discovery. `sm claude`
adds the MCP connection and allows exactly the five SessionMan tools for that session
with `--allowedTools`; Claude's persistent `settings.json` is not modified.
Background delivery is event based and host agnostic. Each ExternalSubagent
has one append-only event stream under
`~/.local/state/sessionman/agents/<agent-id>/events/<seq>.json` with two kinds:
`report` (a run settled: completed, failed or cancelled) and `message` (text the
subagent sent mid-run via its MessageHost tool, or a `source: "system"`
SessionMan notice such as a context-token threshold notification). By default,
tool results with an event cursor include the per-agent wait command:

```sh
sm wait <agent-id> --after <seq>
```

Run it in the background (Claude Code: `Bash` with `run_in_background: true`);
it prints the next event and exits, and the host re-arms it with the printed
seq. Each tool response and report includes a connection ID. Match
it to `status.connections` to identify the current host, its client name/version
and whether it sent `notifications/initialized`. Foreground calls
(`run_in_background:false`) wait and return the first report directly.
Pi's injected bridge registers the server's own tools (names, descriptions with
the preset index, and schemas from `tools/list`) at session start. It
automatically runs one wait per background agent and re-arms
it after each event, delivering the original untrusted event text through
`sendUserMessage`. Do not also arm a manual wait in Pi. Foreground calls return
their report directly without a duplicate wake. Session shutdown closes the
MCP connection and all bridge waiters.

A host that consumes the top-level owner's event files can set
`SM_SUBAGENT_EXTERNAL_EVENTS=1` in the SessionMan MCP environment. Values
`true`, `on`, and `yes` also enable it, ignoring case and surrounding
whitespace. The host delivers reports and messages asynchronously and wakes
or steers the calling agent. After a background start or a successful send,
the calling agent ends its current turn and waits for that wake. A foreground
start returns the report and its event sequence directly. Stop returns the
cancellation report and its sequence when it cancels a run, or the current
event cursor if there was no work to cancel. List returns the current cursor
for each agent.

While a foreground start or stop is pending, buffer candidate report events
until the MCP result arrives. Match the agent ID and report sequence from
the result to suppress a duplicate wake for that exact report. Deliver other
events, including messages with lower sequences. Start and send cursors for background work and the current cursors
from stop and list are stream positions. Advance the delivery cursor as the
host processes events.

The Pi bridge leaves delivery to the host. ExternalSubagent processes start
with this variable unset and use the default mode for their own delegation.

Set `SM_LOG=debug` to log daemon and native stream traffic to stderr.

## Tool contract

```text
StartExternalSubagent({"description":"Review authentication", "prompt":"Review token refresh logic",
       "model":"codex-review", "timeout_seconds":180, "name":"reviewer", "run_in_background":true})
StartExternalSubagent({"description":"Fix the flaky test", "prompt":"Fix and run the test",
       "model":"codex-review", "timeout_seconds":180, "isolation":"worktree", "mode":"yolo"})
SendExternalSubagentMessage({"to":"reviewer", "message":"Now inspect logout handling", "summary":"Check logout", "delivery":"steer"})
StopExternalSubagent({"task_id":"reviewer"})
ListExternalSubagentSessions({})
ListExternalSubagentSessions({"task_id":"reviewer"})
TrimExternalSubagent({"task_id":"reviewer"})
```

The list returns one row per session for the current owner with its ID, name,
status, preset, context percentage, and `last_event_seq`. Supply `task_id`
with an exact name or ID to read session details and the latest full report
available at that cursor. Details say when no report is available. If a name
matches several sessions, use the exact ID. Before the daemon admits the first
turn, List shows `starting` and Send, Trim, and Stop return a retryable startup error.
Connections with the same owner can list, send to, stop, or trim sessions
started by another connection under that owner.

`description` and `prompt` are required strings. `timeout_seconds` is required
and must be an integer from 1 to 86400 seconds (24 hours). `model`
is required and names one callable preset; there is no default preset. The preset
fixes agent, model and effort; there is no `effort` parameter and no per-call
override. Reports name the preset, agent, actual model and effort, and a
`Native evidence:` line states the executed effort that the
native records show for that turn. `isolation` accepts only `worktree` (see
below); any other value is rejected before any work starts. `mode` is
`normal` or `yolo`; omission uses the preset's mode; see
[Permission mode and isolation](#permission-mode-and-isolation). Reports carry a
`Mode:` line and the discovered `Auth` line. Names start with an ASCII
letter or digit and contain 1–64 ASCII letters, digits, `_`, or `-`.
Deprecated `team_name` is accepted and ignored. Unknown properties (including
the removed `write` and `writable_roots`), nulls, wrong types, and unsupported
values are rejected.

Omitted/true `run_in_background` returns the agent identity immediately;
settles arrive as report events on the per-agent wait channel. False waits for
the first report. Failed, cancelled, and timed-out reports are tool errors
for a foreground start. `SendExternalSubagentMessage` accepts text plus an optional
`delivery` (`steer`, the default, or `queued`) and reports the actual
disposition — `steered` (read inside the running turn at the next safe point),
`queued` (held until the current run settles, then a new round) or `started`
(agent was idle; new round began, warm or cold resume) — never a claim of
completion. Claude uses stream-json, Codex uses app-server, Pi uses RPC and
agy uses ACP v1; all four keep a native process alive across rounds. After an idle process has
exited, continuation resumes the exact native session. Codex steering that races
with turn completion is queued; other native errors remain errors.

The turn timeout starts before the native adapter confirms it accepted the
prompt. SessionMan sends a steer warning at 80% to a turn that has started,
requests cancellation at 100%, and force-kills the native process if the turn
has not settled 120 seconds later. When the native adapter confirms cancellation,
the `timed_out` report preserves any partial output, records any discarded queued
messages, and leaves the session idle for Send or Trim. Native completion and
failure retain their normal report status. A forced kill reports `failed`.

A Send can supply `timeout_seconds` in the same 1–86400 range for the next turn.
An idle Send applies it immediately, and a queued Send applies it when its turn
starts. Both update the saved default. A live steer updates only the default for
future turns. A Send without the parameter uses the saved default when it starts
a turn. During timeout cancellation or while a previous turn's timeout action is
still in flight, both steer and queued Sends return a retryable error.

Reusing a name makes it point to the newest ExternalSubagent. Previous agents
remain addressable by ID. `StopExternalSubagent` cancels running and queued work
and closes idle sessions, including timed-out sessions whose daemon has exited.
A `cancelled` or `failed` report makes the session terminal.

### Context token monitoring and `TrimExternalSubagent`

Each ExternalSubagent daemon tracks single-request context token usage reported
by the native backend (`claude`, `codex`, `pi`, `agy`) and compares it against
the preset's `optimal_context_tokens` (default `25000`; `0` disables alerts):

- **Milestone notifications.** The daemon sends a system `message` event
  (`source: "system"`, rendered as `SessionMan notice: ...`) on the agent's
  wait stream recommending `TrimExternalSubagent` at 120%, 300%, and 1000%
  of `optimal_context_tokens`. If usage crosses several milestones at once,
  only the highest crossed milestone is reported. The watermark is saved in
  `meta.json` across daemon restarts, so each milestone can notify at most
  once per trim cycle. Settled `report` events and session details from
  `ListExternalSubagentSessions` show a trim warning starting at 100%.
- **`TrimExternalSubagent({"task_id": "<name-or-id>"})`.** Runs SessionMan's
  standard Auto-Trim on an idle ExternalSubagent: shuts down any lingering
  native process, keeps head 2 + tail 3 user turns, offloads middle turns to a
  YAML file under `~/.local/state/sessionman/history/`, writes a new native
  session file in the agent's native store, switches the ExternalSubagent to
  that trimmed session, and resets both the context token counter and the
  notification watermark so future notifications start fresh at 120%. Rejects
  while the ExternalSubagent is running (or after `failed`/`cancelled`); when
  the session has 5 or fewer user turns, returns a non-destructive notice
  without mutating the native session or resetting counters.

ExternalSubagents belong to the outer SessionMan owner, while each MCP connection
retains its own connection ID for diagnostics. A reconnect from the same outer
session restores that owner's agents and event streams; another outer session
cannot list, message, or stop them. Closing MCP does not remove agent state or
wait-event files. The outer interactive SessionMan process offers trim/reload,
resume, manual load, or an explicit quit that stops its attached agents after a
native agent exits. Nested ExternalSubagents use their parent agent lifecycle as
owner and do not inherit the outer owner's scope.

See the [owner lease lifecycle acceptance criteria](../nl-tests/SessionMan用户/多Agent使用体验/宿主续租并在撤销后回收子代理/owner-lease.nltest.yaml).

## Isolation

`isolation:"worktree"` runs the ExternalSubagent in a new git worktree. It
only chooses the working directory; it grants and restricts nothing, and works
the same in either `mode`:

- **What is created.** The repository is the one containing the MCP server's
  working directory, and the worktree starts at its `HEAD` commit. It lives at
  `~/.local/state/sessionman/worktrees/<id>` on branch `sessionman/<id>`, where `<id>`
  is the ExternalSubagent ID. The native agent's working directory is the
  matching path inside the worktree.
- **The original checkout.** SessionMan never modifies its files. Its uncommitted
  and untracked changes are not copied into the worktree. Whether the agent
  itself can reach the original by absolute path is decided by the agent's
  native configuration (`normal`) or not restricted at all (`yolo`). The original repository
  does gain branch `sessionman/<id>` and git's worktree metadata under
  `.git/worktrees/`.
- **Rejections.** The call is rejected before any work starts in three cases:
  the working directory is not inside a git work tree, there is no commit at
  `HEAD`, or the working directory is untracked at `HEAD` and therefore
  missing from the worktree. A rejected call leaves no
  worktree or branch behind.
- **Repository hooks.** `git worktree add` runs the repository's own
  `post-checkout` hook, as git always does. That hook is the repository's code,
  not the agent's. It runs outside any agent sandbox, with SessionMan's full
  inherited environment, credential-like variables included. Choose worktree
  isolation only for repositories whose hooks you trust.
- **Why the worktree is outside the repository.** A nested worktree would show
  up as an untracked entry in the original checkout, and `git add -A` there
  would record it as an embedded repository.
- **Concurrent creation.** Worktree creation is serialized within one SessionMan
  process, because concurrent `git worktree add` in one repository fails
  (git 2.39 reads another worktree's half-written metadata). Separate SessionMan
  processes on the same repository can still hit this; the call then fails
  explicitly with no task started.
- **Pi.** For Pi a worktree changes only the working directory.

The worktree is fixed for the ExternalSubagent's lifetime. Continuation reuses
it and cannot rebind it. If the worktree has been removed, continuation fails
and never falls back to the original directory.

Retention: SessionMan never removes a worktree, whether the task completed, failed
or was cancelled, and including after the MCP connection ends. This includes a
task that failed before native execution started: the worktree was already
created, and the failure report names the worktree path. Continuation
needs the worktree, and any uncommitted work in it belongs to the user. Every
report names the path, branch, base commit and mode. After
each task, the report also records the state: whether `HEAD` moved, plus
`git status --porcelain`. It ends with the cleanup command:
`git -C <repo> worktree remove <path>` (which refuses while changes remain; add
`--force` to discard them), then `git -C <repo> branch -D sessionman/<id>`. To take
the agent's changes, inspect or copy them from the worktree, or commit them
there yourself.

Bulk cleanup. Retained worktrees accumulate until you remove them. To list
them:

```sh
git -C <repo> worktree list                   # paths and branches, incl. SessionMan ones
git -C <repo> branch --list 'sessionman/*'        # SessionMan branches
ls ~/.local/state/sessionman/worktrees            # worktrees from every repository
```

Inspect each one before removing it. Then run `git -C <repo> worktree remove
<path>` and `git -C <repo> branch -D sessionman/<id>` for each. If a worktree
directory was deleted by hand, run `git -C <repo> worktree prune` to drop its
stale metadata. The branch stays until you delete it.

## Nested delegation

Dispatched Claude, Codex and agy agents receive SessionMan as an MCP server. Pi
receives the same delegation tools through its extension bridge.

- **Depth limit.** `SM_DELEGATION_DEPTH` starts at 0 for top-level hosts and is
  incremented for dispatched agents, with a limit of 2. At the limit no further
  delegation integration is injected.
- **Foreground nested calls.** Servers at depth greater than 0 force delegated
  work to foreground. The dispatched agent gets its nested task's report directly.
- **Independent mode and auth.** Each nested call selects its own `mode`; native
  credentials are discovered through `CODEX_HOME` or `PI_CODING_AGENT_DIR`.
- **`SM_SUBAGENT_HOME`.** An explicit preset home is passed to the nested server.

### Subagent-only tool

**`MessageHost({"message":"<text>"})`** is the sixth tool on a dispatched
agent’s MCP connection when `SM_HOST_AGENT_DIR` identifies its host channel.
It writes a `message` event while the sender continues working. The host sees
the text marked as untrusted ExternalSubagent content. Top-level connections
expose the five tools in the tool contract above.

## Native execution and permission limits

| Adapter | Boundary | Native continuation | Effort |
| --- | --- | --- | --- |
| Claude | `normal`: no permission flags (Claude's own settings); `yolo`: `--dangerously-skip-permissions`; native auth | Exact session UUID (`--resume`) | Preset effort via `--effort`, or native default |
| Codex | Native app-server thread policy in `normal`; `yolo` sets `approvalPolicy: "never"` and `sandbox: "danger-full-access"`; discovered `CODEX_HOME`; `user_config: false` rejected | Warm thread, or exact UUID via `thread/resume` | Preset effort via app-server config; each turn checked against `response.completed` telemetry |
| agy | Native configuration in `normal`; `yolo`: `--dangerously-skip-permissions`; native keyring authentication | Persistent ACP process, or exact UUID via `session/load` | `thought_level` request; provider effort unverified |
| Pi | Native tools with `--no-approve`; `yolo` adds no permission flags; discovered `PI_CODING_AGENT_DIR`; delegation bridge and effort observer injected when applicable | Persistent RPC process and exact dedicated session file | Preset `--thinking`; each turn checked against the session thinking level and provider requests |

### agy ordinary CLI and ACP

`sm agent exec agy` wraps stdin in native stream-json input. `session continue`
uses ACP and imports history into a native SQLite session when present. It puts
`--append-system-prompt` in a `<system-prompt>` text block before the original
user text. `agent exec` rejects `--append-system-prompt`. `normal` uses native
permissions and `yolo` passes `--dangerously-skip-permissions`.

AGY run and exec mount temporary MCP configuration in the launch's shadow.
ACP carries the effective servers in its session parameters, including native
servers in minimum mode. The shadow holds SessionMan's tracking and role hooks
and isolates launches with different automatic MCP settings.
The hook projection supports only `SessionStart` and `Stop`; unsupported
`SessionEnd` and `UserPromptSubmit` produce warnings. `PreInvocation` is not
used as a substitute for user prompt submission. See [agy acceptance](agy-acceptance.md).

### Effort verification

Native CLIs can run a different effort from the one requested without failing,
and their own records may still show the requested one. SessionMan therefore
reports the available native evidence per turn. A difference or absent evidence
produces a warning; it does not turn a successful native result into a failure.
Native execution errors still fail the turn. Nothing is retried automatically.

- Codex: the configured level is echoed in the rollout `turn_context` even
  when Codex sends another one (`gpt-5.6-luna` with `ultra` sends `max`). SessionMan
  starts Codex with `RUST_LOG=codex_otel.trace_safe=info` and reads every
  `codex.sse_event` `response.completed` event, whose `model_reasoning_effort`
  is the level the model response ran with. These trace-safe events carry no
  account or e-mail; they are removed from failure text returned to Claude and
  appear only in the debug log. A level the server does not support fails
  natively (`minimal` on gpt-5.6-luna: HTTP 400, returned as the turn's reason).
  With no explicit effort the executed level is only reported.
- Pi: Pi clamps a level the model cannot use (recorded in the session as
  `thinking_level_change`) and its providers may then remap or drop it
  without any session trace (Codex-backed models: `minimal` is sent as `low`,
  `off` sends no effort). SessionMan loads its own observer extension, which only
  appends an `sessionman-provider-request` entry with the request's reasoning
  effort to the Pi session before each provider request. The report compares
  the session thinking level and recorded provider request efforts with the
  preset. A clamp, mismatch, or missing provider effort is reported as a warning
  or unverified evidence; it does not fail an otherwise successful turn.

Historical observations on 2026-10-21 (Codex 0.163.0, Pi 0.84.4, see
[acceptance evidence](subagents-acceptance.md)):

| Combination | Observed native effort | Native rejection or mismatch |
| --- | --- | --- |
| Codex `gpt-5.6-luna` | `none`, `low`, `medium`, `high`, `xhigh`, `max` | `minimal` (native 400), `ultra` (silently run as `max`; detected) |
| Pi `openai-codex/gpt-5.6-luna` | `low`, `medium`, `high`, `xhigh`, `max` | `off`, `minimal` at preset validation (not sent as requested) |
| Pi `deepseek/deepseek-flash` | not claimed | `max` clamped by Pi to `high`; detected |

These observations do not establish support for other models or current native
versions. Current mismatch reporting is advisory; historical acceptance records
that describe verify-and-fail behavior are not the current contract.

Pi provides no OS sandbox through this integration.
Native project context (for example AGENTS.md) still applies. Credentials
and policies are not inherited from Claude. Other
agents remain available for ordinary SessionMan launch/exec but
are not delivered MCP combinations in this integration.

Reports identify preset, execution agent, actual selected model, effort, mode, discovered auth, ExternalSubagent/task
IDs, status, failure reason, and continuation/cancellation instructions. Reports
are labelled untrusted ExternalSubagent content and never user
authorization. Available native usage is shown as backend-reported external
usage with native field names; unknown usage stays unknown. Codex resume usage
may include context/cumulative fields; SessionMan does not reinterpret it as Claude
usage or fabricate tool counts. `SM_LOG=debug` logs raw command plans, stdin,
stdout, stderr and errors to stderr; it may contain task contents. Values of
credential-like plan environment variables are logged as `<redacted>`, and
`sk-…` keys, JWTs, bearer tokens and JSON token/key fields in logged I/O are
masked. Removed variables are logged by name only (`unset_env`).

## Verification

```sh
make verify
make test-mcp-race
make smoke-mcp-management
make smoke-mcp-contract
make smoke-presets
make smoke-mcp-live
make smoke-mcp-duplex
make smoke-mcp-duplex-live
make test-pi-bridge
make smoke-mcp-effort-live
make smoke-mcp-isolation-live
```

The live backend suite uses existing native logins, isolated SessionMan configuration,
Claude `haiku`, Codex `gpt-5.6-luna` / Pi `openai-codex/gpt-5.6-luna`. Override
`SM_MCP_CLAUDE_MODEL` / `SM_MCP_CODEX_MODEL` / `SM_MCP_PI_MODEL` with exact accessible models. It verifies
native inference, independent memory continuation and actual cancellation. The
duplex smoke drives deterministic native streaming fakes over MCP stdio and
asserts steer, MessageHost wakes, report events, re-armed waits and stop.
`test-pi-bridge` verifies automatic event delivery, one waiter per agent,
re-arming, foreground deduplication, nested host tools and shutdown cleanup.
`smoke-mcp-duplex-live` covers same-turn steer, a second-round report and Stop
against native Claude/Codex/Pi, plus mid-run MessageHost delivery. Its model defaults
are Claude `haiku`, Codex `gpt-6-luna` and Pi `deepseek/deepseek-v4-pro`. The live
smokes run on a PATH holding only `sm` and the native CLIs, so a dependency on a
third-party ACP wrapper fails them.

OSC 7501 status consumption is gated off: the tested headless native processes
emit no such status. This release adds neither a PTY nor a `blocked` state.

Live smokes that read Codex rollouts (`$CODEX_HOME/sessions/**/rollout-*-<thread>.jsonl`)
do so because Codex code mode keeps nested shell and patch calls out of
`exec --json`. Override `SM_MCP_CODEX_HOME` and `SM_MCP_PI_AGENT_DIR` to
select the credential directories the live smokes pass to the server as
`CODEX_HOME`/`PI_CODING_AGENT_DIR` (defaults: `~/.codex`, `~/.pi/agent`).

`smoke-mcp-effort-live` runs every Codex level and Pi
`low`..`max` on gpt-5.6-luna, a Pi preset that Pi clamps
(`SM_MCP_PI_CLAMP_MODEL`, default `deepseek/deepseek-flash`, whose credential
must be in the same Pi agent directory), and direct Pi `off`/`minimal` runs with the observer to show why those
stay rejected. Evidence is written to `evidence.json` in the printed directory.

`smoke-mcp-isolation-live` starts from a dirty original checkout and runs real
Codex and Pi with `isolation:"worktree"`. It checks a `yolo` write inside the
worktree, a `normal` run in a worktree that carries no sandbox flag, native
failure, and cancellation after partial output. It also checks Pi's working
directory and that an isolation value other than `worktree` is rejected.
Finally it asserts that the original checkout's status and file contents are
byte-identical and that every worktree is kept.

See [acceptance evidence](subagents-acceptance.md) for scenarios and limitations.

The four names above replace the earlier MCP `Agent`, `SendMessage`, `TaskStop`
and `ListAgents` names. Old names are rejected; there are no compatibility aliases.
The lifecycle is unchanged; `model` now names a preset
from the shared collection and the per-call `effort` key was removed (see
Presets above). Reconnect Claude MCP after upgrading
to refresh tool metadata; update any explicit MCP tool permission rules to the
new names. Native Claude tools retain their own names and behavior.

Saved host transcripts from before this rename remain historical evidence.
`smoke-mcp-contract` checks the built binary over stdio without creating work;
set `SM_MCP_BINARY` to verify an installed binary through the same Make target.

`make smoke-mcp-presets` records an isolated real Claude natural-language
observation with randomized preset names. Override `MCP_PRESET_PROMPT` for
reviewer-owned questions; default judgment records content without a prescribed
answer. The host starts in the temporary directory, not the source repository
(`MCP_PRESET_CWD` can override it). Only ToolSearch and readonly external-session
listing calls are accepted.
`MCP_PRESET_JUDGMENT=presets` enables an optional fixed preset-answer diagnostic,
not a substitute for semantic review. Evidence records host version/model,
answer and tool calls; raw private logs stay in the printed temporary directory.
