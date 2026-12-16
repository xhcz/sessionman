# Changelog

All notable changes to SessionMan are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and releases use [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.25.8] - 2026-12-07

### Fixed

- Write `sessionman-minimum` custom-agent metadata (`trajectory_metadata_blob` and `conversation_summaries.agent_name`) when synthesizing AGY sessions under `--minimum`, so `agy` honors `--minimum` on `session/resume`.

## [0.25.7] - 2026-12-07

### Added

- Opt-in lazy resident Codex keep-alive daemon (`sm session continue --keep-alive <duration> | SM_CONTINUE_KEEP_ALIVE`), off by default, that reuses a warm `codex app-server` thread per isolated environment/scope and exits automatically after the idle TTL or when the owner process exits.
- `TrimExternalSubagent`, optimal context token preset configuration, and stepped parent notifications for external subagents.

## [0.25.6] - 2026-12-04

### Changed

- `--minimum` now preserves native subagent capabilities across `claude`, `agy`, and `codex` so out-of-the-box deployments without user-side ExternalSubagent presets still have subagent support:
  - `claude`: includes `Agent` in `--tools` (`Bash,Read,Edit,Write,Glob,Grep,Agent`).
  - `agy`: includes `invoke_subagent`, `define_subagent`, `manage_subagents`, and `send_message` in `sessionman-minimum.md`.
  - `codex`: keeps `multi_agent` and `multi_agent_v2` enabled (still disables `web_search`, `apps`, `browser_use`, `computer_use`, `in_app_browser`, and `in_app_voice`).

## [0.25.5] - 2026-12-04

### Added

- Unified `--minimum` runtime flag across `sm session continue`, `sm agent run`, `agentparams.Request`, and the Go SDK to trim redundant built-in tools and default customizations while preserving core coding primitives and mounted skills/MCP:
  - `claude`: passes `--tools Bash,Read,Edit,Write,Glob,Grep` (without restricting `--setting-sources` / `--bare`).
  - `agy`: writes `config/agents/sessionman-minimum.md` into the shadow home with a minimal tool allowlist (`read_file`, `edit_file`, `write_file`, `run_command`, `manage_task`, `call_mcp_tool`, `list_resources`, `read_resource`) and passes `--include-default-customizations=false --agent sessionman-minimum` in ACP mode.
  - `pi`: passes `--tools read,bash,edit,write --no-themes --no-prompt-templates` while keeping skills and extensions.
  - `codex`: disables `web_search` and optional built-in features (`apps`, `browser_use`, `computer_use`, `in_app_browser`, `in_app_voice`, `multi_agent`, `multi_agent_v2`) across both CLI and app-server configs.
  - `dsh`: rejects `--minimum` as unsupported.

## [0.25.4] - 2026-12-04

### Fixed

- `sm last` no longer records or resumes Agy subagent sessions when a subagent fires `SessionStart` without `parentConversationId`: `agy` session discovery now reads `parent_conversation_id` and `nesting_depth` from `conversation_summaries.db`, `recordSessionStart` appends observed session IDs to `.history`, and `executeTrackedSession` resolves the latest non-subagent session via `HasTopLevelSession`.

## [0.25.3] - 2026-12-04

### Changed

- `sm last` (without `-t/--trim` or `-m/--manual`) now always prompts for session load mode (`[a] Auto offload`, `[k] Keep all`, `[m] Manual`) when the session has user turns, regardless of turn count.
- Interactive sessions started by `sm` now show the trim/reload/manual/quit menu on exit by default, even when no ExternalSubagents are attached.

## [0.25.2] - 2026-12-03

### Fixed

- Return from the attached-agent reload menu when `Esc` cancels, and suppress cancellation noise from sub-selectors.
- Clean up stale ExternalSubagent state directories during `StopOwnedAgents` when the control socket is missing or unreachable and the daemon process is no longer alive (while retaining state if a live daemon is unreachable).

## [0.25.1] - 2026-12-03

### Added

- AGY receives SessionMan role hooks when its native session configuration is mounted.
- `session resume` supports `--trim` (`-t`) to offload the source history, with `--dry-run` to preview the resume plan.
- Offload history cleanup protects files referenced by newer offloads and recent native sessions, including transitive offload chains.
- Direct SessionMan subagents and their event streams can be restored when the same owner reconnects. The attached-agent menu offers trim/reload, resume, manual load, and an explicit quit that stops attached agents; this requires a current owner-attached record.

### Fixed

- Preserve native session history and hooks when preparing resumed sessions; expose isolated session directories through the SDK.

### Limitations

- Offload reference scanning uses `filepath.Glob`, which can omit matches if reading a session directory fails. That can leave a reference undetected and allow an expired offload to be deleted. This limitation remains unresolved.

## [0.25.0] - 2026-12-03

### Added

- Model catalog guarantees for `agent models` and `agent show`: models gain `recommended`; exactly one model is recommended whenever the list is non-empty, and every model with `efforts` has a `default_effort` inside that list. Native defaults come first (Codex `isDefault` / `defaultReasoningEffort`, Claude's `default` model, Pi `settings.json` `defaultProvider`/`defaultModel`/`defaultThinkingLevel`, AGY `settings.json` `model`); otherwise SessionMan's per-agent default effort (Claude `low`, Codex/Pi/AGY `medium`) and the first model apply.
- Pi models report `efforts` when `pi --list-models` marks them as thinking-capable.
- `agent list` / `agent show` items carry `icon`: a `data:image/svg+xml;base64,...` monogram badge drawn by SessionMan (agent colour, white initial), shared with the TUI agent colours.
- `route` capability on agents that serve `sm session continue <agent> --stream` with `--model`/`--effort`/`--mode` (Claude, Codex, Pi, AGY; not DSH).
- Binary lookup falls back to `~/.claude/bin` and `~/.claude/local` for Claude, and `~/.antigravity/antigravity/bin` for AGY on macOS/Linux.

### Changed

- AGY models fold per-effort IDs (`gemini-4-neon-high` "Gemini 4 Neon (High)") into one model (`gemini-4-neon` "Gemini 4 Neon") with ordered `efforts`; the model and effort are passed to AGY separately.
- `agent list` returns agents in SessionMan's preference order: `agy`, `codex`, `claude`, `pi`, `dsh`.
- Every SessionMan-launched Codex process (`auth login`/`logout`/status, runs, `app-server` model, usage and config discovery) passes `-c cli_auth_credentials_store="file"`, so logins land in `auth.json` as session/config-dir isolation requires; `~/.codex/config.toml` is not modified.
- Pi transcripts keep s1 deltas in place: only constant/current s1 is lifted into Pi's system prompt, and s1 deltas are written as `custom_message` entries (`customType: "sessionman.s1"`, `display: false`) that Pi sends to the model as user-role messages, and read back as s1 deltas.

## [0.24.1] - 2026-12-03

### Fixed

- Unified `SessionStart` session tracking for `sm last` across Claude, Codex, Agy, and Pi using `SM_SESSION_REPORT`:
  - Agy mounts the `SessionStart` tracking hook in its native plugin (`hooks.json`) with file-lock-backed leases (Unix `flock` / Windows `LockFileEx`), replacing PID-signal liveness checks.
  - Pi reports its session ID directly from `sessionman_bridge.ts` on `session_start`, eliminating temporary `--extension` wrapper files.
  - Headless subagents and `sm continue` unset `SM_SESSION_REPORT` so child processes cannot clobber the interactive parent's last-closed session.
- `sm last` validates reported session IDs against on-disk session files (`HasSession`), preserves valid exits including `Ctrl-C` / non-zero exit codes while ignoring empty/failed-to-start runs, tolerates partial `*sessions.CatalogError` results with a warning, and stores the closed-session SQLite database under `SM_SESSION_DIR` (or `~/.local/state/sessionman/closed-sessions.db` with legacy `~/.sessionman/closed-sessions.db` read fallback) without polluting user config directories.

## [0.24.0] - 2026-12-01

### Changed

- Use native installers for Claude and Codex and on-demand Node provisioning for Pi (`#13`).

## [0.23.1] - 2026-11-30

### Changed

- Shadow homes are content-hashed: each is named after a hash of the plan written into it (agent, ConfigDir, links, generated-file contents). One launch builds it under an exclusive per-directory flock and writes a completion marker last; concurrent launches wait, see the marker and reuse it. A home without a matching marker is treated as partial and rebuilt.
- Links are created through one helper with a privilege-free Windows branch: directory junctions and file hardlinks instead of symlinks, so no Developer Mode or `SeCreateSymbolicLinkPrivilege` is needed. Managed CLI activation now switches a per-agent directory link `<root>/active/<agent>` instead of a file link at `<root>/bin/<agent>`.

### Fixed

- Concurrent launches sharing one config dir no longer race while preparing the shadow home ("directory not empty", dangling links).
- Reusing a built shadow home still validates directory conflicts and recreates config-dir entries under the lock, so a deleted entry (e.g. `C/pi/prompts`) is restored instead of leaving a dangling link.

## [0.23.0] - 2026-11-29

### Added

- `sdk/session`: persistent session handle with an `OnUsage` hook, and the process PID exposed on `Stream` and `Handle`.
- SDK `TurnRequest.ConfigDir` isolates config for one spawn through the child environment only.

### Changed

- The Pi bridge (`sessionman_bridge.ts`) now registers SessionMan's own MCP tools from `tools/list`, so a Pi host sees the same tool names, preset index and schemas as every other host. The Pi-only `delegate`, `delegate_send`, `delegate_stop` and `delegate_list` tools are replaced by `StartExternalSubagent`, `SendExternalSubagentMessage`, `StopExternalSubagent` and `ListExternalSubagentSessions`.
- Interactive startup walks session directories once and reads each session file once: 11.8 s to 0.99 s on a 2,415-file corpus (warm, median of 5), with identical home list, session list and paginated exports.
- Under `--config-dir`, Pi's `models.json` is linked from the native Pi root alongside `auth.json` and `mcp-auth.json`.

### Fixed

- Pi presets start from any host again: shadow homes from an earlier layout that still link Pi `models.json` from the config dir are re-pointed instead of failing with "symlink collision".
- A Pi connection that never delegated no longer injects a "connection exited" message.
- Codex rollout listing is scoped to one pass with no process-wide cache, so long-lived processes resolve ancestors that appear later.
- `codexrpc` no longer double-unlocks its mutex on `OnUsage`.

## [0.22.4] - 2026-11-29

### Fixed

- Restore complete Codex session history from paginated rollouts by following `history_base` references within their byte boundaries. Session turn counts, details, exports, and execution readback include referenced history while excluding unreferenced fork tails.

## [0.19.0] - 2026-11-25

### Added

- Unified subscription quota and rate-limit reporting via public agent interfaces (zero OS keychain prompts, zero dialogue token spend):
  - Added `runtime.CapabilityUsage`, `runtime.UsageDriver`, and `runtime.UsageReport` / `UsageGroup` / `UsageWindow` types.
  - Implemented `ClaudeUsage` (`claude -p --output-format json --max-turns 1 /usage`), `AGYUsage` (`agy -p=/usage --output-format json`), and `CodexUsage` (`codex app-server` `account/rateLimits/read` JSON-RPC).
  - Added `sm [--json|--yaml] auth usage [agent]` to query remaining quota concurrently across supported agents or for a specific agent.
  - Added `sm [--json|--yaml] status --usage` to attach live quota trees under ready agents in the status overview without slowing down default `sm status`.

## [0.18.0] - 2026-11-24

### Changed

- Claude and Codex headless execution (`sm session continue` and `ExternalSubagent`) now runs on their own native protocols: Claude on one long-lived `claude -p --input-format stream-json --output-format stream-json` process (`internal/claudestream`) and Codex on `codex app-server` (`internal/codexrpc`).
- Added the `internal/headless` `Session` contract (`Start`, `Turn`, `Steer`, `Cancel`) that the Claude, Codex, AGY (ACP v1) and Pi (RPC) clients all implement, with `internal/execution` opening the right one. `session continue` (including `--duplex`) and the ExternalSubagent daemon each run one code path over it instead of branching per agent.
- Claude turns settle only after the result, every background task and the follow-up turn the CLI opens by itself for a finished task. Codex hook trust is recorded through `hooks/list` and `config/batchWrite` because the app-server ignores `--dangerously-bypass-hook-trust`.

### Removed

- The `claude-agent-acp` and `codex-acp` wrapper dependencies and the `SM_CLAUDE_ACP_BIN`, `SM_CODEX_ACP_BIN`, `CODEX_PATH` and `INITIAL_AGENT_MODE` plumbing.
- The ACP v2 path in `internal/acp` (v2 turn backend, `type: "id"` config options, v2 MCP normalization, Codex hook trust over ACP). `internal/acp` is now ACP v1 for AGY only.

### Fixed

- Claude and Codex ExternalSubagents and `sm session continue` work with only `sm` and the native CLIs installed; Claude subagents run the user's installed `claude` instead of the CLI bundled with `claude-agent-acp`.
- Codex executed-effort evidence is readable again: the app-server process runs with `NO_COLOR=1` so its telemetry lines are not wrapped in ANSI codes.
- `make smoke-hooks-live` configures hooks through `SM_CONFIG_DIR`, and the live smokes run Claude and Codex (steer, cancel, resume and background-task cases) on a PATH without the ACP wrappers.
- Register AGY prompt requests before writing them so immediate responses cannot be lost and leave the turn waiting forever.
- Daemon shutdown no longer removes a replacement daemon's socket or PID file during cold resume.

## [0.17.0] - 2026-11-23

### Added

- Mid-turn **Steer** and **Cancel** support for `sm session continue --stream --duplex`:
  - Reads the initial canonical transcript from line 1 of stdin without waiting for EOF, then accepts NDJSON control frames (`{"type":"steer","id":"<reqId>","message":"<text>"}` and `{"type":"cancel"}`) while the turn runs; stdin EOF cleanly stops reading control frames without aborting the turn.
  - Emits mutex-serialized NDJSON `{"type":"steer_ack","id":"<reqId>","disposition":"steered"|"idle"|"unsupported","error":"..."}` events alongside `message` and terminal `result` events, with a terminal barrier preventing any post-`result` output.
  - Reuses the single shared execution clients (`internal/acp` `SteerActive`/`Cancel` across ACP v1 and v2 including background-wait windows, and `internal/pirpc` `Steer`/`Abort`/`RunTurnWithControl`) with race-safe settlement to `idle` and chronological canonical deltas for steered turns.

## [0.16.1] - 2026-11-23

### Changed

- Split `internal/acp` turn lifecycle into ACP v2 (`v2.go`) and ACP v1 (`v1.go`) sharing `acp.Client` transport and session negotiation:
  - Negotiate ACP v2 (`protocolVersion: 2`) for Claude (`claude-agent-acp`) and Codex (`codex-acp`), using standard `state_update` (`idle` + empty `background`) for turn and background-task completion with zero vendor-specific hacks, `type: "id"` on `session/set_config_option`, and `type: "stdio"` normalization on v2 `mcpServers`.
  - Keep ACP v1 (`protocolVersion: 1`) fallback for AGY (`agy acp`), waiting for in-progress non-daemon `tool_call`s and their post-`end_turn` reactive wakeup before closing the session.
- Simplified `internal/subagents/adapter_acp.go` to consume `acp.Client` `OnTurnEnd` uniformly across v1 and v2.

## [0.16.0] - 2026-11-22

### Changed

- Unified headless execution (`sm session continue` and `ExternalSubagent`) onto shared protocol clients:
  - Added `internal/acp` (`acp.Client`) and unified AGY (`agy acp --stdio`), Claude (`claude-agent-acp`), and Codex (`codex-acp`) onto one ACP execution path with capability negotiation (`session/resume`/`session/load`, standard `systemPrompt`, category-based `configOptions`, `_session/steering`, and Codex `_codex/hooks/trust`).
  - Added `internal/pirpc` (`pirpc.Client`) and unified Pi `session continue` and `ExternalSubagent` onto `pi --mode rpc --no-approve`.
  - Removed legacy `OneShot`, `Stream`, and `AppServer` headless execution transports, per-agent Claude/Codex subagent adapters, and OneShot stdout stream parsers; added `TestSingleHeadlessExecutionPathGuard`.
  - SessionMan owns native session preparation, S/C directory isolation, hook mounting, and canonical delta readback; ACP loads prepared native sessions directly.

### Fixed

- Prefix text-mode errors with `sm:` instead of the old `ax:` name.
- Pass `--dangerously-bypass-hook-trust` when mounting native Codex CLI hooks and support `_codex/hooks/trust` over ACP.

## [0.15.9] - 2026-11-20

### Added

- `tool.before` portable hook event (`PreToolUse`): runs before every tool
  call; a block decision or exit 2 denies the call with its reason. Mapped to
  Claude/Codex/Agy `PreToolUse` and Pi `tool_call`.

### Changed

- Portable hooks are read only from `<C>/hooks.json` and take effect only when
  a User Config directory (`--config-dir`/`SM_CONFIG_DIR`) is set.
- Hooks are mounted only through the composed native root; Agy hooks and the
  SessionMan MCP server are injected only with a User Config directory.

### Removed

- `~/.agents/hooks.json` and project `.agents/hooks.json` hook sources.
- Per-agent hook projection (`--plugin-dir`, `-c hooks.*`, `--extension`) and
  the Agy plugin written into the native `~/.gemini`.

## [0.15.8] - 2026-11-20

### Fixed

- Export Pi's effective appended instructions after section replacement or
  clearing, so superseded instructions do not return on the next resume.
- Keep streamed transcript messages stable while Pi updates prompt sections.

## [0.15.7] - 2026-11-20

### Fixed

- Resume imported Pi sessions with historical system instructions appended to
  the native prompt, preserving Pi's default tools. Export only Pi's appended
  instructions from structured system messages instead of its generated prompt
  and tool configuration.

## [0.15.6] - 2026-11-20

### Fixed

- Restore offloaded turns before session loading, turn counting, and manual
  selection. Keep discontinuous offload sections in separate files at their
  original positions, and show each file's line and turn counts in its reference.
- Move the Claude Code imported-thinking marker to the end of each text block
  and recognize the suffix when reading it back, preserving the original text.
- Drop Claude local command wrappers during session conversion.
- Exclude runtime notifications and exact interruption markers from session
  previews without changing transcript bodies, search, or turn counts.

## [0.15.5] - 2026-11-18

### Added

- `sm session continue agy` accepts `--append-system-prompt` and inserts it as
  a tagged text block before the original text in the user message.

## [0.15.3] - 2026-11-17

### Fixed

- Agent processes always get prepared native directories; centralize
  `nativedirs.Ready` into `ExecRunner` entry points so commands like
  `agent models` and `auth show` no longer create real dirs that shadow
  config symlinks.

## [0.15.2] - 2026-11-17

### Fixed

- Replace all user-facing `ax` references with `sm` in help, usage, and error
  strings; fix `sm status --help` printing `sm [--json|--yaml] list` instead of
  `sm [--json|--yaml] status`; rewrite `--session-dir`/`--config-dir` help text
  for clarity.

## [0.15.1] - 2026-11-17

### Changed

- Write foreign-agent reasoning to Claude Code sessions as a `※` text block
  instead of `<think>` tags, which triggered `reasoning_extraction` refusals
  on resume; the importer accepts both forms.

### Fixed

- Resolve native agent directories once at startup and use the same paths for
  session discovery, configuration, and subprocess environments.
- Restore the original native directory environment for nested invocations,
  and validate directory isolation before preparing only the target agent.
- Keep dry-run resume free of filesystem writes and create missing directory
  entries in custom configuration roots so configuration links remain usable.

## [0.15.0] - 2026-11-16

### Added

- Add `--session-dir` and `--config-dir`, with `SM_SESSION_DIR` and
  `SM_CONFIG_DIR` equivalents, for native agent directory isolation.

### Changed

- Clarify the interactive session selector hierarchy and show turn counts.
- Collect session turns and previews in one summary pass, removing duplicate
  counting reads.

### Fixed

- Omit thinking blocks when replaying unified transcripts into native agent
  sessions, while preserving them in the unified transcript.

## [0.14.5] - 2026-11-15

### Added

- Add `sm update` to check for and install the latest stable release immediately,
  bypassing the daily startup-check cache.

### Changed

- Organize CLI help around common session workflows, command groups, agent
  options, and diagnostics.

## [0.14.4] - 2026-11-15

### Fixed

- Fit interactive selectors to the current terminal width and height, and
  redraw automatically when the terminal is resized. Account for wrapped help
  text and keep the selected item visible, including in very small terminals.
- Clip preset, heading, and option rows to the terminal width without losing
  styling or miscounting wide characters.

## [0.14.3] - 2026-11-15

### Changed

- Read JSONL session metadata with up to four file workers for Codex, Claude,
  and Pi, preserving discovery result and error order. On the same 1.3 GiB
  session snapshot, nine alternating warm-start measurements per build reduced
  median interactive home load time from 753.60 ms to 343.15 ms (54.47%).
- Centralize native session discovery, filtering, sorting, and summary loading.
  Load latest-user previews only for selected recent-session entries and read
  a selected session directly from its source without rescanning the catalog.
- Decode only the needed Codex metadata fields during discovery and share one
  file handle for JSONL header and native timestamp reads.
- Depend on `sessionman-protocol/go` v0.5.0 (renamed from `agentx-protocol`); thinking blocks may carry an optional `id`.

## [0.14.0] - 2026-11-13

### Added

- Native Antigravity agent driver with SQLite session conversion, MCP duplex
  adapter, owned extensions, and product presets.
- Antigravity auth status derived from the native model catalog.
- Smoke tests covering native MCP dispatch, duplex events, headless permission
  denial, signed message fidelity, and subagent coexistence.

### Removed

- Legacy Gemini CLI driver, native sessions, extension discovery, projection,
  and model-list placeholder. The `gemini` agent entry point is no longer
  available.

### Fixed

- Antigravity subagent marker preserved when MCP servers coexist.
- Pi effort mismatch warning clarified.
- Antigravity raw thinking and signed message boundaries kept readable in
  session transcripts.

## [0.13.2] - 2026-11-13

### Fixed

- Interactive session selection and large-context prompts consistently expose
  `t` as the shortcut for trimming context and resuming a session.

### Changed

- README naming and the interactive demo consistently use SessionMan and `sm`.

## [0.13.1] - 2026-11-13

### Fixed

- Recent sessions collapse Codex incremental rollouts into one session before
  applying display limits, matching session list and detail lookup.
- Session discovery and rollout selection are shared across listing, recent
  sessions, detail lookup, and continuation. Codex continuation selects the
  latest record by session metadata instead of file names or modification times.

## [0.13.0] - 2026-11-13

### Added

- Interactive bare `sm` checks `https://sessionman.dev/releases/latest` for a
  newer stable release and asks before installing it. Checks have a two-second
  deadline and are cached for 24 hours. Set `SM_NO_UPDATE_CHECK=1` to disable
  both checks and prompts; commands and non-interactive invocations skip them.
- Self-updates verify the platform archive's SHA-256 checksum and replace the
  resolved executable in place on macOS, Linux, and Windows. Windows uses a
  temporary helper after the original process exits. Successful updates exit
  without opening the home screen or starting an agent.

### Changed

- Recent session rows show both the first and latest user messages.
- Installation instructions use `https://sessionman.dev/install`.

### Fixed

- Dispatched subagent sessions carry a marker in their first task message so
  session listings can distinguish them from ordinary user sessions.

## [0.12.2] - 2026-11-12

### Fixed

- Imported Codex sessions record the target's effective model provider instead
  of leaving it empty and locking the resumed session. CI and release checks
  install Codex for native configuration discovery.
- Persistent native streams capture stderr synchronously with child writes,
  so completion reports do not race earlier effort telemetry on another pipe.

- Cross-agent Claude/Codex/Pi imports replay readable thinking as tagged text
  without sending foreign signatures through the target's encrypted channel.
  Opaque-only thinking is omitted and the remaining message chain is repaired;
  same-agent signature round-trips stay intact.

### Added

- `make smoke-transcript-cross-live`: extends the six conversion directions
  with real continuation and exact retrieval of source-generated unique tokens.
  Also included in `make smoke-live`; quota or credential failures fail the check.

## [0.12.0] - 2026-11-12

### Added

- One daemon per ExternalSubagent with native duplex streams: Claude stream-json,
  Codex app-server and Pi RPC. Running agents accept `delivery: "steer"`; explicit
  `"queued"` messages start a new round after the current run settles.
- `MessageHost` lets dispatched agents send progress or questions while working.
- Per-agent report/message events and `sm wait <id> --after <seq>`. One re-armed
  wait follows an agent across messages and runs.
- Pi's delegation bridge arms and re-arms event waits automatically and delivers
  wakes through `sendUserMessage`. It mirrors named delegation, delivery mode
  and the conditional host-message tool.

### Changed

- Native processes stay alive across rounds; cold continuation uses the exact
  native session. Stop kills the native process group and discards queued work.
- Codex duplex execution uses app-server without an exec fallback. Presets with
  `user_config: false` are rejected because app-server cannot honor that setting.

### Removed

- Per-task result files and their shell polling commands. Completion and mid-run
  messages use the per-agent event stream.

## [0.11.0] - 2026-11-12

### Added

- **Pi delegation bridge**: Pi gains sub-agent delegation through an embedded
  TypeScript extension that bridges all four ExternalSubagent MCP tools as
  Pi-native tools. Injected in all `ax` launch paths (interactive run, session
  resume, preset home, MCP subagent dispatch), matching Claude and Codex parity.

- **Fresh resume offloads history**: selector key `f` (and the >250K-token
  choice on Enter) resumes a session freshly — the full transcript is written
  to `~/.local/state/sessionman/history/<id>.json`, the first two and last three
  user turns are kept with tool results stubbed to the history path, and a
  pointer message is injected between them.

### Fixed

- Codex incremental rollout files (multi-agent v2) sharing the same
  `session_meta.id` are now deduplicated — only the newest rollout per session
  is kept, eliminating "session ID is ambiguous" errors on load.

- `sm session continue codex` resolves the Codex home directory via auth
  discovery, fixing resume and import when `CODEX_HOME` is not set.

- Pi session serialization now includes system messages (`SerializePi`).

- Invariant assertion added: picker selection must resolve uniquely at
  resume/export time.

## [0.10.0] - 2026-11-11

### Changed

- Background ExternalSubagent completion is delivered as a result file
  (`~/.local/state/sessionman/connections/<connection-id>/jobs/<task-id>.json`).
  Background tool responses include the path and a shell wait command, so any
  host (claude, codex, pi) can wait with a background shell instead of polling.

### Removed

- `notifications/claude/channel` delivery, the `experimental/claude/channel`
  capability, `SM_CLAUDE_CHANNELS` flag injection, and the
  `smoke-mcp-channel` / `smoke-mcp-host-live` / `verify-mcp-host-evidence`
  targets (replaced by `smoke-mcp-jobfile`).

## [0.9.2] - 2026-11-10

### Fixed

- Pi model list and `sm auth list` no longer depend on locating Pi's Node SDK
  beside the `pi` executable, which failed under Pi's managed install
  (`curl pi.dev/install.sh`). Both now read `pi --list-models`, which Pi
  already restricts to providers with configured auth, so custom
  `models.json` providers and env-var credentials are listed.

## [0.9.1] - 2026-11-10

### Changed

- Replace runtime fallback with idempotent install-time migration: first run
  renames `~/.sessionman/profiles/` → `presets/` and `PROFILE.md` → `PRESET.md`.

## [0.9.0] - 2026-11-10

### Changed

- **Vocabulary rename: profile → preset.** CLI command is now `sm preset <list|show>`;
  configuration directory is `~/.sessionman/presets/<name>/PRESET.md`; MCP catalog
  text uses "preset" throughout. Go package `internal/profiles` → `internal/presets`;
  struct `Profile` → `Preset`. Smoke test files and Makefile targets renamed accordingly.

## [0.8.5] - 2026-11-07

### Fixed

- `sm session continue codex` imports history and reads the result from the
  same Codex home as the native turn.

## [0.8.4] - 2026-11-05

### Fixed

- `sm session continue`: unsigned thinking (synthetic or cross-agent, with no
  provider signature) is no longer silently dropped from the model's context.
  Codex, Claude and Pi all ignore unsigned thinking in imported history, so it
  now serializes as its own `<think>`-wrapped text block in its original
  position for all three agents; signed thinking keeps the native channel, so
  same-agent round-trips stay lossless. Every provider import lifts a text block
  wholly wrapped in a single `<think>` pair back into a thinking block, so the
  unified transcript round-trips.

## [0.8.3] - 2026-11-04

### Fixed

- `sm session continue` to codex: message ids the OpenAI Responses API rejects
  (not `msg`-prefixed or longer than 64 characters, e.g. namespaced continue
  deltas "<runId>:msg_...") are mapped on import to "msg_" + 60 hex of their
  SHA-256, with parentId mapped the same way so the chain stays intact.
  Previously, once such a delta was in a transcript, every later codex turn on
  that chain failed with 400 `string_above_max_length`. Like tool id
  sanitization, this lives on the continue import path only; serializers keep
  ids verbatim.

## [0.8.2] - 2026-11-04

### Fixed

- Session commands and the interactive recent-session picker no longer fail with
  `bufio.Scanner: token too long` when a native JSONL record exceeds 8 MiB (for
  example, a large tool output). Full records are preserved instead of truncated
  or skipped.

## [0.8.1] - 2026-10-31

### Fixed

- `sm session continue`: tool ids the native APIs reject — the pre-refactor
  harness's scoped ids ("native-<uuid>:<raw>") and composite ids
  ("call_x|fc_y") — are mapped on import to deterministic API-safe ids
  (charset [A-Za-z0-9_-], at most 64 characters), keeping tool_use/tool_result
  pairs intact; already-safe native ids pass untouched. Previously any
  transcript carrying such tool history failed every continue: Anthropic 400
  (tool_use.id charset) and OpenAI Responses 400 (call_id length). Like the
  positional rechain, this lives on the continue import path only; serializers
  keep ids verbatim for export/import fidelity. The live regression
  (`make smoke-continue-live`) now also runs a real tool turn, rewrites its ids
  into the legacy scoped shape, and continues over them.

## [0.8.0] - 2026-10-31

### Added

- `sm session continue <claude|codex|pi>`: headless one-turn transcript continuation.
  The imported history's parent chain is rewritten positionally: Claude and Pi
  reconstruct a session as the newest record's ancestor chain, so the dangling
  parentIds normal in delta-appended transcripts would otherwise orphan the
  history (the second turn silently lost the first turn's context). Export and
  import fidelity are untouched; serializers keep parentId verbatim. Live
  regression: `make smoke-continue-live` (SM_CONTINUE_AGENTS=claude[,codex,pi]). Reads a unified transcript (file or stdin) ending in a user message, imports the history into the native store, runs one turn with the trailing user message as the prompt, and prints the newly recorded messages as a transcript delta on stdout. Flags: `--model`, `--effort` (codex reasoning effort / claude effort / pi thinking), `--append-system-prompt`, `--mcp-config <file|json>` (unified `mcpServers` map translated to `--mcp-config --strict-mcp-config` for claude and `-c mcp_servers.*` for codex; pi is rejected, it has no MCP mechanism), `--mode <normal|yolo>` (normal passes no permission or sandbox flags; yolo bypasses them, rejected for pi), `--workspace`. Delta message ids are namespaced per call so repeated turns append cleanly to one caller-owned transcript.

### Changed

- ExternalSubagent permissions collapse to one `mode` parameter: `normal` (default) passes no permission or sandbox flags, so each agent's own configuration decides (Codex keeps `approval_policy="never"` because headless runs cannot answer prompts); `yolo` bypasses them (Claude `--dangerously-skip-permissions`, Codex `sandbox_mode="danger-full-access"`; rejected for Pi). Reports show `Mode:` instead of `Write scope:`.
- `isolation: "worktree"` only chooses where the agent works and no longer binds a sandbox to the worktree.

### Removed

- ExternalSubagent `write` and `writable_roots` parameters, the deprecated native `mode` values (`acceptEdits`, `auto`, `bypassPermissions`, `default`, `dontAsk`, `plan`), and the SessionMan-injected Codex `read-only`/`workspace-write` sandbox with its network and tmpdir restrictions. No compatibility aliases.
- `make smoke-mcp-policy-live`, which tested the removed write scope.
- Preset `sandbox` field and its `ax` preset editor entry: it only tuned the removed write-mode Codex sandbox. Presets that still set `sandbox` are rejected as having an unknown field; delete the line.

## [0.7.0] - 2026-10-25

### Added

- Lossless transcript round-trip: adopt agentx-protocol/go v0.4.0 with image blocks, structured tool results, system role, and tool result materialization rules.
- `recordedAt` field preserves Pi's record-level write timestamp (distinct from message event time) across round-trips.
- Codex `input_image` ↔ unified `image` block bidirectional mapping.
- Pi `system` role parsing and serialization (native `sections` → text, text → `content`).
- Offline transcript fidelity smoke tests and cross-provider diagonal smoke tests (claude↔codex).
- `sm convert` command for stdin-based transcript format conversion.

### Changed

- Unified transcript field `agent` renamed to `provider` (agentx-protocol/go v0.3.0+).
- Pi/gemini/opencode import now uses fresh UUID filenames (prevents silent overwrite on re-import).

## [0.6.2] - 2026-10-25

### Changed

- `sm claude` attaches the SessionMan MCP server and ExternalSubagent tools unconditionally, like `sm codex`; `sm help` examples now show interactive hand-off and calling a Claude Code subagent from Codex.

### Removed

- The Claude MCP registration check and the `sm <agent> --subagents` flag.

## [0.6.1] - 2026-10-25

### Changed

- `sm help` lists each command once and ends with examples for the three main uses: one list of every agent's work, continuing a session in another agent, and calling other agents' presets from Claude.

## [0.6.0] - 2026-10-25

### Changed

- `sm preset serve` is now `sm mcp serve`; `sm mcp` gains `serve` beside `list` and `show`.
- `preset` is now `preset`: `sm preset list|show`, `~/.sessionman/presets/<name>/PRESET.md`, and the matching interactive home, MCP instructions, and tool descriptions.
- `provider` is now `agent` in `--source <agent>`, the `session list` output and `--sort agent`, the exported filename `<agent>-<title>-<id8>.json`, and the hook `__dispatch --agent` flag.
- The unified transcript field `provider` is now `agent` (agentx-protocol `go/v0.2.0`, module `github.com/xhcz/sessionman/protocol/transcript`); transcripts exported by earlier versions no longer import.
- `sm list` is now `sm status`.

### Removed

- `sm convert`.

## [0.5.0] - 2026-10-23

### Added

- `sm session export <session-id> [--source <provider>]` streams a session as a unified transcript.
- `sm session import <target-agent> [file]` writes a transcript into the target agent's native store and prints the new session id, without launching the agent.
- `sm --resume <transcript-file>` imports a transcript and resumes it interactively in one step.
- `e` in the interactive home exports the selected session to `<provider>-<title>-<id8>.json` in the current directory.

## [0.4.2] - 2026-10-23

### Added

- Presets for every supported agent, including Claude: `sm claude` and other non-Codex/Pi presets now run as ExternalSubagents through their own native driver.
- `sandbox`, `user_config`, and `flags` preset fields, shown and edited in the interactive preset editor. `sandbox` and `user_config` translate to native flags; `flags` appends raw native arguments.
- SessionMan MCP injection for interactive Codex launches and for dispatched Codex ExternalSubagents, so nested delegation works without extra setup.

### Changed

- Security is expressed through preset fields and enforced by the native runtime. SessionMan no longer hardcodes per-agent sandbox, approval, or permission reasoning.
- Preset `Limits` and the tool descriptions describe only SessionMan's own parameters: write, isolation, writable_roots, sandbox, user_config, flags, and effort.
- Effort and model evidence mismatches are reported as warnings instead of failing the turn.
- `sm claude` injects `--allowedTools` with exactly the four SessionMan tools and no longer adds `--dangerously-load-development-channels`; background delivery is the host's own opt-in.
- Every preset appears in the MCP catalog; the `subagent` gate and the `general-purpose` filter are gone.

### Removed

- Declared roles: `~/.sessionman/roles/`, `ROLE.md`, and the `subagent_type` tool parameter.

## [0.4.1] - 2026-10-21

### Fixed

- Subagent catalog readiness tests stub both `codex` and `pi`, so they no longer depend on a locally installed `pi`. `v0.4.0` was tagged on a commit where this test failed on Linux, so its release workflow stopped before publishing; `v0.4.1` is the first published release carrying the `0.4.0` changes.

## [0.4.0] - 2026-10-21

### Added

- ExternalSubagent MCP tools (`ExternalSubagent`, `SendExternalSubagentMessage`, `StopExternalSubagent`, `listExternalSubagentSessions`) served by `sm preset serve`. Codex and Pi execute the subagent natively, with no relay inference call.
- A single preset collection at `~/.sessionman/presets/` shared by the bare `ax` home screen and the MCP catalog, with create, edit, rename, duplicate, and delete flows, plus `sm preset list` and `sm preset show`.
- Per-turn effort verification against native evidence for Codex and Pi; a mismatch fails the turn instead of being silently accepted.
- Call-time write scope: `write` with `writable_roots`, or `isolation: "worktree"` to run the subagent in a new git worktree that is the only writable root.
- `sm skill list|show` and `sm mcp list|show` inventory by filesystem source, scope, applicable readers, and known projections.
- Resume now converts a session to the target agent's native transcript format and loads it natively instead of sending a text summary.
- Home screen presets rendered as single-line rows alongside recent sessions.

### Changed

- MCP tools and reports are named around ExternalSubagent sessions.
- Registration with Claude is delegated to `claude mcp`; the preset collection is the only SessionMan configuration.
- The tool metadata index is bounded, and reports state when entries are omitted.
- Writable roots are resolved by directory identity, symlinks included, and the working directory stays always writable in non-isolated write mode as documented native Codex behavior.
- Interactive selectors keep a stable layout without redraw drift, with a narrower preset combination column.

### Removed

- `~/.config/sessionman/subagents.json` (its `enabled` switch, `default`/`options`, and `grants`) is no longer read; call-time write scope replaces bounded-write grants and approval had no replacement.
- The `enable` and `disable` subcommands.

## [0.3.1] - 2026-09-30

### Added

- Portable hooks using the Claude/Codex `hooks.json` structure at `~/.agents/hooks.json` and `.agents/hooks.json`, with normalized `SessionStart`, `SessionEnd`, `UserPromptSubmit`, and `Stop` events, `sm hook list`, and per-agent bridge projection.
- Unified skill discovery and installation across agents.
- Native hooks and skills smoke coverage.

### Fixed

- Codex entitled models are discovered natively.
- Windows smoke command updated for the current CLI surface.

## [0.3.0] - 2026-09-20

### Added

- `sm convert to|from <provider>`: reverse serializers from the unified transcript to native formats for Claude, Codex, Pi, and Gemini.
- Structured transcript content blocks replacing flat message content.

### Changed

- The unified transcript format is owned by `agentx-protocol`; SessionMan aliases its types and defines no message shapes of its own.
- CLI verb patterns aligned across resource branches.

## [0.2.2] - 2026-09-12

### Fixed

- Pi custom API provider discovery is narrowed to user-declared providers before models are listed.
- Interactive resume demo flow restored.

## [0.2.1] - 2026-09-11

### Added

- `sm list` readiness tree with finite states, terminal colors, authentication-gated available models, and matching JSON/YAML output.
- Session durations in the interactive recent-session selector.
- Opt-in discovery of child Agent sessions through `--include-subagents`.

### Changed

- Added distinct theme colors for every supported agent in interactive selectors, with clearer headings, metadata, and selection emphasis.
- Unified session, agent, and model selection under the same keyboard-driven interface.
- Hidden child Agent sessions by default so top-level work remains the primary discovery surface.

### Fixed

- Pi login now uses Pi's SDK OAuth provider selector and writes credentials to Pi's native authentication store.

## [0.2.0] - 2026-09-10

### Added

- Interactive, viewport-based session selection with grouped current-workspace and global sessions.
- Linux, macOS, and Windows CI coverage.
- Documentation and a recorded demo for interactive session resume workflows.

### Changed

- Faster session browsing with compact, single-line workspace context for global sessions.

## [0.1.1] - 2026-09-10

### Added

- DeepSeek Harness model discovery, credential-status reporting, and native Web UI credential setup entrypoint.
- Documentation for DeepSeek Harness presets and native configuration ownership.

## [0.1.0] - 2026-09-10

### Added

- Native discovery, installation, authentication, model selection, and launch workflows for Claude Code, Codex CLI, Gemini CLI, OpenCode, and Pi.
- Built-in discovery and normalization of native sessions from all five agents.
- Cross-agent resume with bounded transcript handoff and no mutation of native stores.
- JSON and YAML output for SessionMan-owned data and dry-run plans.
- Structured errors and opt-in raw external-call debug logging.
- Consistency audit covering CLI grammar, documentation, capabilities, and drivers.

[Unreleased]: https://github.com/xhcz/sessionman/compare/v0.23.1...HEAD
[0.23.1]: https://github.com/xhcz/sessionman/compare/v0.23.0...v0.23.1
[0.15.6]: https://github.com/xhcz/sessionman/compare/v0.15.5...v0.15.6
[0.15.5]: https://github.com/xhcz/sessionman/compare/v0.15.4...v0.15.5
[0.5.0]: https://github.com/xhcz/sessionman/compare/v0.4.2...v0.5.0
[0.4.2]: https://github.com/xhcz/sessionman/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/xhcz/sessionman/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/xhcz/sessionman/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/xhcz/sessionman/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/xhcz/sessionman/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/xhcz/sessionman/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/xhcz/sessionman/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/xhcz/sessionman/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/xhcz/sessionman/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/xhcz/sessionman/releases/tag/v0.1.0
