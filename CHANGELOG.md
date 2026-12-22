# Changelog

## Unreleased

## 0.8.0 - 2026-12-22

Catches up with pi-claude-bridge f4358a3 (0.12.0 to 0.13.3 and the unreleased commits after it). Every behaviour listed here is the TypeScript's unless marked port-only; docs/compatibility.md ("Caught up to f4358a3") lists what is deliberately different and what is not ported.

- build!: the PiG Go SDK moves to `github.com/Pi-in-Go/PiG/extensions/sdk` v0.9.5 (from `github.com/MichaelKinsy/PiG/extensions/sdk` v0.7.0, where the module ends at v0.9.0). PiG 0.9.5 or newer is required. No API the bridge uses changed.
- feat(provider)!: PiG's whole system prompt reaches Claude Code as PiG renders it (tools, rules, docs, context files, skills and extension sections included), appended to Claude Code's own preset (pi-claude-bridge #262). `provider.systemPromptPreset: false` sends PiG's prompt alone. The prompt capture that picked selected parts and failed turns it could not match is gone, with its `before_agent_start`, `agent_start` and `turn_start` recording, the skills hint rewrite and the guard that refused PiG's own prompt text. A changed prompt, or the preset switched, takes a full import. Port-only: `TestPigSystemPromptStaysOnThePlan` sends PiG 0.9.5's default prompt both ways and fails if Anthropic bills it to Extra Usage or refuses it; an invalid `systemPromptPreset` is reported in the debug log and counts as `"claude_code"` where the TypeScript refuses to start.
- fix(bridge): a prompt that follows a tool result with no parked query (after a mid-turn compaction, a restart, an aborted tool call) is written into the session file and resumed by Claude Code, instead of going to stdin, where Claude Code put a synthetic "No response requested." reply before it (#274). The resume passes `--await-initialize`, so the turn has PiG's tools (#306). Port-only: this needs Claude Code 2.1.321 or newer (`ccproto.InlineResumeVersion`); an older binary keeps the stdin path.
- fix(bridge): the bridge never cuts or resumes at a reply with no visible text and no tool call, which Claude Code drops when it loads a transcript, and a prompt after one is delivered so that Claude Code's hidden retry prompt is not replayed (#305). A copied `last-prompt` checkpoint no longer makes Claude Code resume another branch and skip the new prompt or recent messages (#297). The per-block uuid Claude Code sends for a non-streaming retry's reply resolves to its transcript record, which ends the `Session boundary … is absent from the transcript` failures (#290). A second attachment on the same prompt stays inside a cut (#327).
- fix(bridge): a tool call Claude Code rejects itself (a permission rule, a hook, input that is not JSON) fails the turn with what Claude Code said instead of hanging it; when PiG is already running the tool, its result fails the turn (#218). Tool names match exactly, so a wrong-case name is left for Claude Code to retry.
- fix(convert): a rebuilt session whose last turn converts to nothing (thinking from another provider, or the bridge's own cut off before its signature) no longer ends on a placeholder the API rejects on every retry; that turn is dropped, in the provider and in AskClaude (#248).
- feat(provider): `provider.disableAllHooks` stops Claude Code from running the hooks of `~/.claude/settings.json` and of its plugins inside bridge turns (#317), and `provider.userSettings: false` skips that file altogether (#252).
- fix(provider): compaction and branch-summary calls report their token usage, load `~/.claude/settings.json` for what authenticates a request (`env`, `apiKeyHelper`) while running in Claude Code's safe mode (no CLAUDE.md, skills, plugins, hooks or slash commands), and a call cancelled before it starts launches no Claude Code (5630578, #284).
- feat(stream): a tool call's arguments show while they stream: the argument text read so far is parsed at each delta, so PiG's tool renderers show paths, commands and previews before the call is complete (#294). Port-only: the text is re-parsed rather than parsed incrementally.
- feat(bridge): a warning when an extension adds a message to every request without saving it, which makes every request rewrite the whole prompt cache; it quotes the message (#246). A warning, once per process, when a request is billed to Extra Usage with no plan limit reached, and a note on an "out of extra usage" error that no plan limit preceded.
- fix(bridge): rate-limit warnings are deduped per plan window across queries and sessions: each window warns at new 5% steps and starts fresh once it resets (#315). The rate-limit headers carry the event's own window when Claude Code sends no per-window table, and an `overage` window (#275).
- fix(ccproto): Claude Code no longer adds its `<total_tokens>` budget line and countdowns on Haiku 5.5, Sonnet 4.6 and older models (`CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off`).
- fix(models): Claude Mythos 5.2 and 5.1 are listed last: requests fail on accounts without access to them (#259).
- fix(askclaude): the skills block comes from the skills PiG loaded for the latest run (`before_agent_start`), no longer from a prompt capture.
- test: contract tests for what the above relies on, all passing against Claude Code 2.1.353: `TestAnInlinePromptAfterAToolResultResumesWithoutASyntheticReply`, `TestPigSystemPromptStaysOnThePlan`, `TestTotalTokensReminderOffDropsTheTokenCountdown`, `TestSafeModeKeepsSettingsEnvAndDropsCustomizations`, `TestUserHooksStayOutWithDisableAllHooksOrNoUserSettings`. `TestGetUsageAnswersWithKeyedWindows` skips when `get_usage` answers `rate_limits: null`, as 2.1.353 did for some minutes.
- fix(tests): `TestAwaitWebTool` and the consume harness no longer race the query's end and a background `get_usage` (the first failed about half its runs). The live suite's survivor check no longer reports its own subshell on Linux; `TestIntSessionCompact`, `TestIntSessionNew` and `int-cross-resume.sh` assert the sync the bridge has had since 0.5.0; `CLAUDE_BRIDGE_TEST_NO_USER_HOOKS=1` runs the live suite with `provider.disableAllHooks`.
- ci: PiG 0.9.5 is installed from its GitHub release, checked against the release's SHA256SUMS; npm has no 0.9.5.
- feat(models): Claude Opus 5.6 (`claude-opus-5-6`) and Sonnet 5.6 (`claude-sonnet-5-6`) are in the model list with 1M context. The catalog is regenerated from `@earendil-works/pi-ai` 1.11.0 (port-only), which carries both and Fable 5.2, so Fable 5.2 leaves `internal/models/pending.go`; `claude-sonnet-4-5` is no longer listed, pi-ai dropped it in 1.10.0. Probed live on Claude Code 2.1.354: both ids, bare and with `[1m]`, answer on the plan with a 1M context window and 128K output.
- fix(tests): `TestUnknownControlSubtypeErrorText` waited for the last answer only, though each control request is answered on its own goroutine (it failed about one run in thirty). The commits the git contract test and `int-cache-git.sh` make are unsigned, so a signing agent that asks cannot stall them.
- docs(verification): verified against Claude Code 2.1.353 and PiG 0.9.5; the contract tests pass on 2.1.354 too.

## 0.7.0 - 2026-11-22

- feat(models): Claude Mythos 5.2 (`claude-mythos-5-2`) and Mythos 5.1 (`claude-mythos-5-1`) are in the model list with 1M context, after the Fable family. They come from Claude Code 2.1.328's catalog and live in `internal/models/pending.go`, since pi-ai (checked up to 1.5.2) does not ship them. Both answered a live probe, bare and with `[1m]`; `claude-mythos-5` was refused on the probing account and is not listed. Claude Code serves Mythos only to accounts approved for it.
- feat(provider): `provider.webTools` (default `false`) gives the model Claude Code's own `WebSearch` and `WebFetch`. The extension registers PiG tools of the same names and starts Claude Code with `--tools` set to the ones PiG offers; Claude Code runs a call itself, and the PiG tool returns its result, so PiG renders and records an ordinary tool call that a rebuilt session carries. The frame loop holds Claude Code's next message until PiG has handed the result back. A web call behind a PiG tool call in the same message stays inside Claude Code (it parks on the MCP call first, and PiG answers only when all its tools are done). On another provider's model the tools answer `<name> is only available on claude-bridge models`. No other builtin can be enabled. Pinned live against Claude Code 2.1.330 by three contract tests (`TestWebToolsRunInsideClaudeCodeBesideAServedTool`, `TestAWebCallBeforeAnMcpCallIsAnsweredWhileTheMcpCallIsParked`, `TestAWebCallAfterAnMcpCallIsNotStartedUntilTheMcpCallReturns`) and `TestIntWebTools` and `TestIntWebSearch` (PiG end to end).
- docs(verification): the live contract tests pass unchanged against Claude Code 2.1.327; no bridge change was needed.

## 0.6.0 - 2026-11-10

- feat(models): Claude Fable 5.2 (`claude-fable-5-2`) is in the model list with 1M context, taken from Claude Code 2.1.321's catalog. pi-ai does not ship it yet, so it lives in `internal/models/pending.go`, appended to the generated catalog; a test fails once a regenerated catalog carries it. The catalog itself is regenerated from `@earendil-works/pi-ai` 1.5.0 (port-only).
- ci: the release workflow no longer passes an `NPM_TOKEN` secret to `npm publish`. The package publishes through npm trusted publishing (OIDC); the secret was never set, so the variable came through empty.

## 0.5.0 - 2026-11-09

Catches up with pi-claude-bridge 0.11.0 (acbe45b). Every behaviour listed here is the TypeScript's unless marked port-only; docs/compatibility.md lists what is deliberately different.

- feat(bridge): session sync compares message content instead of counting messages (pi-claude-bridge #222). An unchanged history reuses the Claude Code session; a rewind, edit, abort, failed turn or restart forks or trims it at the last valid cut and imports only what follows; a full import happens only when the model, the system prompt append or the cwd changed. Live queries record which pi messages Claude Code's file covers and commit that on completion, failure, abort or discard, so prompt cache and earlier thinking survive what used to be a rebuild.
- feat(bridge): the session pointer is persisted under `<agentDir>/claude-bridge/sessions/` (user-only, atomic), so a restart or `/reload` forks the earlier Claude Code session instead of re-sending the conversation. A `/fork` or clone inherits its parent's pointer. Mirrors survive switching sessions and shutdown.
- feat(bridge): a parked query is closed, its progress kept, when the same session sends a fresh prompt, when its history was edited under it (a content check before every tool-result delivery), or at `session_shutdown` (pi-claude-bridge #210); tool results route only to their own pi session's query (#111); tool calls take the arguments Claude Code converted (#242).
- fix(convert): a tool result with no output becomes the placeholder Claude Code substitutes live, `is_error` is written only when true (#227), and a tool result Claude Code already recorded (an oversized output saved to a file, an image) is reused verbatim in a rewrite (#207).
- fix(provider): Claude Code loads user settings only (`settingSources: ["user"]`), so a repo's `.claude/settings.json` and `settings.local.json` never run their hooks, `apiKeyHelper` or `env` (#198). The project `.pig/claude-bridge.json` is no longer read: a cloned repo could point the bridge at its own Claude Code executable or turn on metered billing.
- feat(provider): pi's per-request provider env (a credential's `env`, or the caller's) applies to the Claude Code child; an empty value unsets a variable, and `CLAUDE_CONFIG_DIR`, `HOME` and `USERPROFILE` are refused.
- fix(bridge): the rate-limit notice says when requests are billed to Extra Usage (#201, #213); the non-streaming fallback keeps later blocks of the same message (87f67d1); `bash` runs with a 120 s default timeout under claude-bridge models, applied in the `tool_call` hook so pi's history keeps the arguments Claude Code sent (#203).
- refactor(convert): the dropped-content counters and the builtin-name path for unserved tools are gone with upstream; the golden conversion is regenerated from upstream at acbe45b. `internal/digest` is pinned to the TypeScript's hashes by tests/fixtures/message-digests.json.
- docs: AskClaude stays in this package, off by default (upstream moved it to `pi-claude-bridge-askclaude`); `CLAUDE_BRIDGE_TRACE_DIR` is not ported.

## 0.4.0 - 2026-11-09

- build: the PiG Go SDK pin moves from v0.5.3 to v0.7.0 (PiG 0.7.0); no API the bridge uses changed. Verified against Claude Code 2.1.319 (`ccproto.MinVersion` stays 2.1.310).
- feat(ccproto): Claude Code runs with feature-flag evaluation off (`CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1`): every GrowthBook flag and experiment (`tengu_*`) takes its built-in default and the assignments cached in `~/.claude.json` are not read. `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, which the bridge already set, implies this in 2.1.319; the explicit variable pins it, and `TestDisableFeatureFlagsTurnsFlagEvaluationOff` fails if a Claude Code release stops honouring it. Server-side changes to a model are outside the client's reach.
- fix(ccproto): ported from pi-claude-bridge 0.11.0: Claude Code's "The user hasn't heard from you in a while" reminder is off (`CLAUDE_CODE_SILENT_TURN_REMINDER=0`), MCP tool descriptions are cut at 16384 chars instead of 4096 (`CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH`), and a resumed session that ends at a tool result no longer gets a "Continue from where you left off." message ahead of PiG's prompt (`CLAUDE_CODE_RESUME_INTERRUPTED_TURN_MAX_AGE_MS=1`, pi-claude-bridge #145).
- fix(ccproto): when PiG itself runs inside a Claude Code session, that session's markers (`CLAUDECODE`, `CLAUDE_CODE_SESSION_ID`, `CLAUDE_ENV_FILE`, the SDK entrypoint and version, and the rest) are dropped from the child environment (pi-claude-bridge #198).
- fix(provider): Claude Code runs with its default output style (`outputStyle: "default"` in `--settings`), so a user's `outputStyle` in `~/.claude/settings.json` no longer competes with PiG's system prompt (pi-claude-bridge #220).
- fix(provider): thinking off is honoured: with no reasoning level the provider and the isolated summary pass `--thinking=disabled` on reasoning models, except where the model's `thinkingLevelMap` marks `off` unsupported (pi-claude-bridge #152).

## 0.3.0 - 2026-11-01

- feat(provider): when `provider.plan` is unset, the plan is detected from `claude auth status --json` at load, so a Max, Ultra, Team or Enterprise subscription gets Opus 4.6 at 1M without configuration and the startup notice no longer asks.
- fix(models): Opus 4.6 at 1M is enabled on the `team` and `enterprise` plans (Standard and Premium seats alike), as Claude Code's docs say it is included there.
- feat(provider): `/claude-fast [on|off]` toggles Claude Code's fast mode for the session, and `provider.fastMode` turns it on by default; the bridge passes `fastMode: true` in Claude Code's `--settings`, which an SDK session needs (`sdk_opt_in_required` otherwise).
- feat(bridge): the footer status shows the plan from session start and `fast` while fast mode is on, ahead of the usage limits (`Claude Max · fast · 5h 6% ↻3h · 7d 76% ↻8h`).

## 0.2.1 - 2026-10-30

- chore(release): republish 0.2.0's changes; the `v0.2.0` tag predates the release workflow, so 0.2.0 never reached npm.

## 0.2.0 - 2026-10-28

- feat(bridge): the footer status bar shows the Claude plan's usage limits, including per-model ones such as Fable, and an unused rate-limit reset (`Claude 5h 6% ↻3h · 7d 76% ↻8h · Fable 99% ↻8h · reset available`). Each `rate_limit_event` asks the live CLI for its `get_usage` rows and falls back to the event's windows.
- docs(readme): install from npm (`pig install npm:pig-claude-bridge`), with the update command and a `main` alternative.
- build: the package has a `description`, which PiG's package catalog requires.
- ci: a signed `v*.*.*` tag on `main` publishes the package to npm with provenance and creates the GitHub release.

## 0.1.0 - 2026-10-26

First release candidate: a native Go port of [pi-claude-bridge](https://github.com/elidickinson/pi-claude-bridge) at commit 6aa276a for PiG 0.5.3, with Claude Code 2.1.310 and cc-session-io 0.4.0 as the reference. Every difference is listed in docs/compatibility.md.

- feat(provider): the `claude-bridge` provider serves Claude models from a static catalog registered when the extension loads, with 1M-context eligibility, `[1m]` suffixes and the `plan`, `longContextExtraUsage` and `forceTwoHundredK` settings.
- feat(ccproto): own client for Claude Code's stdio protocol (spawn, argv, environment, `initialize`, inbound `mcp_message`, interrupt, close), with the argv and `initialize` request pinned to a snapshot recorded from Agent SDK 0.3.310.
- feat(ccsession): Go port of the cc-session-io subset the bridge uses: project path hashing, records, chained writes, tool-pairing repair, import with attachments and verification of written sessions.
- feat(convert): conversion of PiG history to Claude Code session records, tool-result extraction, carried attachments, skills block and project context, checked against a golden file.
- feat(mcptools): in-process MCP server over `mcp_message` that serves PiG's tools to Claude Code, with root-schema flattening for `anyOf`/`oneOf`/`allOf` tools.
- feat(promptcapture): system prompt recording and rejection rules with the TypeScript error texts, so a foreign prompt is refused instead of sent.
- feat(bridge): per-session state and sync decisions (clean start, reuse, rebuild), query lifecycle, parked tool calls, steering, abort, stream mapping, usage, rate-limit notices and isolated queries for compaction and branch summaries.
- feat(askclaude): the opt-in AskClaude tool with read, full and none modes, isolated and remembered sessions, rendered as lines.
- feat(config): `claude-bridge.json` in PiG's agent directory and project config directory, with the TypeScript keys and defaults, `CLAUDE_BRIDGE_DEBUG` and `CLAUDE_BRIDGE_DEBUG_PATH`.
- fix(bridge): tag a compaction rebuild with the reason and retry state (`session_compact:<reason>:willRetry=<bool>`), as the TypeScript does.
- fix: final review wave: an abort now reaches Claude Code's start-up and `claude --version` is bounded; `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` is sent to Claude Code as the TypeScript does; panics in every goroutine running bridge or handler code are contained (a panicking control-request handler gets an error response); live Claude Code children are killed at `session_shutdown`; a `.js`/`.mjs`/`.ts` executable runs through `node`; the isolated summary's debug tag is `compact-summary`; the startup notice waits for the TUI; a failed compaction forgets its pending summary cwd.
- fix(config): a `null` `provider` or `askClaude` section in the project file keeps the global section, keys match exactly, and a file that fails to parse is reported in the debug log.
- fix(models): the generator sorts the catalog by code point, and returned models no longer share nested maps with the catalog.
- fix(ccsession): records with other field types are kept, a `null` line is reported as malformed, an empty `tool_use` id is paired as cc-session-io pairs it, and the Claude config dir falls back to the account's home directory when `HOME` is unset.
- fix(convert): assistant content given as a list of maps is converted, and an empty thinking provider is kept, as in the TypeScript.
- fix(promptcapture): the capture-miss diagnostic runs outside the registry lock, so a callback that reads the registry cannot deadlock.
- fix(mcptools): a `tools/call` to a tool without a handler gets a JSON-RPC error instead of a panic.
- fix(ccproto): frames with an oddly typed field are kept; `remote_*` control requests are left unanswered, as the SDK leaves them; the identity variables follow the SDK's exact-key rules; `Close` kills the child when its context ends; an unknown signal is named by its number.
- fix(bridge): an abort during the `claude --version` probe ends the turn as aborted, and an abort wins over a process exit; usage is priced with the model the query started with; a rebuild mark set while a sync runs is kept; an init frame without a session id keeps the captured one; a cancelled tool handler removes only its own pending call; the run binder can no longer leave a registration behind; a rate-limit notice without a host is dropped; the diagnostic entries carry their full fields again; a panic in the Claude CLI stderr forwarder is logged.
- fix(askclaude): a mid-run abort returns the partial text gathered so far, as the TypeScript does, and the progress ticker stops even when the call panics.
- fix: the compaction debug tag renders a missing reason or retry flag as `undefined`, as the TypeScript's template string does.
- fix(tests): the live scripts fail instead of hanging or staying silent (a row for a `go test` build failure, a bounded `verify.sh`, exact SKIP reasons), the cross-resume chain check allows one root only and the script deletes only its own session, and a timed-out tool-message subtest can no longer report into a finished test.
- test: offline unit tests for every package, a live contract suite against the installed Claude Code, live integration tests and scripts under `scripts/live/` and `tests/live/`, and `scripts/dev/` generators for the argv snapshot, the conversion golden and the model catalog.
- docs: README, compatibility, provenance (UPSTREAM.md), third-party notices, security policy and verification results.
- ci: format, vet, race tests, validate-only install, compile checks for the live-tagged modules and offline self-tests of the live scripts.
- ci: the format steps name the unformatted files, and the fake Claude CLI under `testdata` is vetted.
