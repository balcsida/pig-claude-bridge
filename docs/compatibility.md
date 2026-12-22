# Compatibility

What this port is pinned to, and every place where it differs from the TypeScript bridge (pi-claude-bridge, followed up to `f4358a3`) with the reason. Each item states the TypeScript behaviour, the port's behaviour and why. Evidence for the behaviours that hold is in [verification.md](verification.md); provenance of each file is in [../UPSTREAM.md](../UPSTREAM.md).

## Pins

| what | pin |
|---|---|
| PiG | 0.9.5 (upstream pi 1.9.0) |
| PiG Go SDK | `github.com/Pi-in-Go/PiG/extensions/sdk` v0.9.5, Go 1.26 floor |
| Claude Code | 2.1.310 minimum (the port warns when the binary is older); 2.1.321 for the inline prompt resume; verified against 2.1.353 |
| Agent SDK protocol | `@anthropic-ai/claude-agent-sdk` 0.3.310 (Claude Code 2.1.310); [reference](reference/agent-sdk-protocol-0.3.310.md). 0.3.308 to 0.3.310 changes nothing on the wire that the bridge uses; the one new control subtype, survey feedback, is never sent |
| pi-claude-bridge | `f4358a3` (0.13.3 plus the unreleased commits after it), https://github.com/elidickinson/pi-claude-bridge; see "Caught up to 0.11.0" and "Caught up to f4358a3" below for what is not ported |
| cc-session-io | 0.4.1 (MIT), the subset the bridge imports (`addToolResultBlocks` as `AddToolResultBlocks`; the 0.4.1 timestamp stamping is approximated by the port's monotonic clock) |
| Pi compatibility surface | pi 1.4.0 (the Pi that PiG 0.5.3 tracks) |
| `@modelcontextprotocol/sdk` | 1.31.0 (the TypeScript declares `^1.29.0`), only as the reference for the JSON-RPC responses the in-process MCP server produces |
| Model catalog | `@earendil-works/pi-ai` 1.11.0, generated into `internal/models/catalog_gen.go` |

## Principal differences (D1 to D7)

**D1. Rate-limit headers are not delivered to other extensions.** TypeScript: `rate_limit_event` frames become `anthropic-ratelimit-unified-*` headers handed to Pi's `after_provider_response` event (and the `onResponse` callback), so footers and quota extensions can read them. Port: the headers go to the debug log only. Reason: PiG's host does not emit `after_provider_response` (a documented host gap) and the config-route `streamSimple` has no `onResponse`. The user-visible notices (rejected with reset time, `allowed_warning` at 5% steps) are kept. To be removed when PiG closes the gap.

**D2. The `claude` binary comes from `PATH` with a version notice.** TypeScript: the Agent SDK launches its bundled binary unless `pathToClaudeCodeExecutable` is set. Port: `provider.pathToClaudeCodeExecutable`, else `claude` on `PATH`; a one-time notice appears when the binary is older than 2.1.310. Reason: downloading the SDK's bundled binary from npm's platform packages would add download and checksum code. A missing binary fails the call with a notice (the TypeScript fell back to the bundled binary).

**D3. Handlers run concurrently.** TypeScript: a single event loop; shared state needed no locking. Port: PiG runs one goroutine per host request, so session map, per-session state, the latest rate-limit event and notices are guarded by mutexes, parked tool calls are channels, abort is context cancellation, and every handler recovers panics. The race detector runs on the whole suite.

**D4. Subagent mark sponsorship is not ported.** TypeScript: `sponsorMarkRebuildForSession` lets a subagent hand a rebuild mark to the module instance that serves the session, because several module instances share one process. Port: PiG subagents are separate processes, so there is nothing to sponsor; the function has no counterpart. The matching test, `unit-session-cwd` "shares the store across module instances", has no Go counterpart either.

**D5. The model list is a static catalog registered in the factory.** TypeScript: the list comes from pi-ai's Anthropic catalog at run time and follows package updates. Port: `scripts/dev/gen-catalog.mjs` generates `internal/models/catalog_gen.go` from `@earendil-works/pi-ai` 1.11.0 and the provider is registered when the extension loads, with nothing registered at `session_start`. Reason: spike S1 showed that registration from `session_start` is too late for `defaultProvider`/`defaultModel` resolution at startup, so the catalog must be known in the factory. A new Claude model needs a regenerated catalog (see [../UPSTREAM.md](../UPSTREAM.md)).

**D6. AskClaude renders as lines.** TypeScript: `askclaude-ui.ts` builds pi-tui components (colour, "(to expand)" affordance). Port: PiG's `ToolDefinition.RenderCall`/`RenderResult` return lines, so the action summary is plain lines without colour, with "… (to expand)" as text, and truncation counts runes.

**D7. Summary attribution by the most recent pending compaction.** TypeScript: `session-cwd.ts` keys the pending summary session by the identity of the request's `AbortSignal`. Port: Go has no such identity, so a single most-recent-pending slot is set at `session_before_compact` / `session_before_tree` and the isolated summary query reads it; it is not cleared by the read (Pi makes several summary calls per operation, compaction makes two) and `forgetSummarySession` clears it only if no other session has been remembered since. With two sessions summarising at once in one process, the later one wins. A compaction that fails or is aborted never reaches `session_compact`, so the port also forgets the pending session at PiG's `session_compact_failed` (fired after a failed or aborted compaction, PiG `compaction.md`); without it the stale slot would hand that session's cwd to a later summary from another session. The TypeScript needs no such hook because a cancelled compaction's signal is never looked up again. A cancelled tree navigation has no failure event, so its slot stays until the next `session_before_compact` or `session_before_tree` replaces it.

**D8. AskClaude stays in this package.** TypeScript 0.11.0 moved the tool to `pi-claude-bridge-askclaude`, its own npm package with its own copy of the conversion and child env. Port: the tool stays in `internal/askclaude`, off unless `askClaude.enabled` is set, and its shared mode imports pi's history into a session of its own (`importForAskClaude`) without touching the provider's mirror. Reason: a second Go package means a second binary, release flow and repo for a tool that is already opt-in.

**D9. No cache trace.** TypeScript: `CLAUDE_BRIDGE_TRACE_DIR` writes a per-query trace (`src/cache-trace.ts`) that `diag/audit-cache.mjs` analyses. Port: not ported; `CLAUDE_BRIDGE_DEBUG` and the `syncResult:` decision lines remain. Reason: debug tooling with no user-facing behaviour.

**D10. Shutdown kills every live child.** TypeScript: `session_shutdown` closes only the shutting-down session's parked queries, since subagents share the process. Port: the session's own parked queries are closed first with their progress committed, then every Claude Code child this process started is killed (as before). Reason: PiG subagents are separate processes (D4), so another session's live query in the same process does not occur.

## Rulings that changed the plan

- Work in place on branch `feat/native-port`, no worktree: the repo is new and single-purpose.
- Spikes S1 and S3 ran headlessly through PiG's RPC/JSON modes, not the TUI.
- `Host` is passed per call and never stored on `Bridge`; `Deps` carries `AgentDir` and `ConfigDirName`. PiG's `sdk.Context` is per request, so a stored adapter would go stale and race. The fake PiG host of the spec is replaced by the `bridge.Host` interface and a `fakeHost`, because the SDK is confined to `extension.go`.
- `IsolatedStream` is exported from the start.
- The extension directory is `extensions/pig-claude-bridge`: PiG refuses `name_mismatch` when the directory differs from the identity given to `sdk.New`.
- `ProviderConfig` uses the TypeScript bridge's own values `baseUrl "claude-bridge"`, `apiKey "not-used"`, `api "claude-bridge"` (index.ts:2636-2644); they are parity and satisfy PiG's `api`/`baseUrl` requirements seen in S1.
- `Start` dispatches inbound control requests (notably `mcp_message`) while the `initialize` response is outstanding, and drops `control_response` frames whose `request_id` is not one of its own (the CLI echoes every response under `--verbose`). Both found by spike S2.
- `golang.org/x/text/unicode/norm` is the one dependency beyond the PiG SDK: cc-session-io NFC-normalises project paths and the standard library has no NFC; without it session paths of decomposed-Unicode directories (common on macOS) would not match.
- `MapPiToolNameToSdk` returns `(string, error)` and `ConvertPiMessages` gains an `error` result, carrying the TypeScript throw texts verbatim; the provider turns them into a stream error event. `ResolveOrDerive` likewise returns `(*Capture, error)`, `(nil, nil)` for an empty prompt. `ProjectPromptCapture` takes an explicit `debugLogPath` instead of a package-level hook.
- Where the plan contradicted the TypeScript, the TypeScript won: `describeRateLimitFailure(rej, failure)` does no text recognition, `RateLimitInfo` carries `Utilization` and `SurpassedThreshold`, and the notice logic runs at the `rate_limit_event` frame of the consume loop (the TypeScript timing).
- The golden comparison of the conversion checks each record's top-level key sequence exactly (struct order) and compares values canonically (recursively sorted keys, Go escaping). PiG hands the bridge decoded maps, so insertion order inside free-form JSON (tool inputs, results) cannot be preserved; Claude Code does not depend on it. The golden is therefore weaker than "byte for byte" for nested free-form values only.
- The live tests use the real Claude Code login (a scratch `CLAUDE_CONFIG_DIR` has no auth), with a scratch working directory and reads limited to the session files under that directory's project hash. The contract tests live inside the Go module (`internal/ccproto/live_contract_test.go`, build tag `live`) because they import an internal package; the live harness is a Go port under `tests/live/` (own zero-dependency module) with shell scripts under `scripts/live/`.
- A lock held without `defer` on a path the panic recovery depends on, a per-call goroutine on the no-run-signal path, and two leaked descriptors per spawned `claude` (the extension process lives across many turns) were treated as defects, not style, and fixed.

## Other differences, by area

### Config

- `askClaude.enabled: "false"` (a string) disables the tool. The TypeScript treats any non-empty string as truthy.
- A mistyped `askClaude.allowFullMode` denies full mode and a mistyped `askClaude.defaultMode` resolves to `none` (as the TypeScript, which denies on any non-`true` value); other mistyped keys are skipped where the TypeScript passes them through.
- The notice date comes from `time.Now()`; the config file is rewritten only to add the notice key, preserving key order.
- A config file that fails to parse is skipped as in the TypeScript, but the failure (`claude-bridge: failed to parse <path>: <err>`) goes to the debug log, when `CLAUDE_BRIDGE_DEBUG` is set, instead of `console.error`: an extension must not write to stderr.

### System prompt

- Sections arriving in the transcript's system messages are rendered in PiG's builder order (preamble, tools, rules, docs, addendum, project context, skills, cwd), custom ones after them in name order. PiG delivers decoded maps without key order; the TypeScript takes pi-ai's replay order (`getSystemMessageText`).
- `PlaceCarriedAttachments` returns `(attachments, skipped)`, as the TypeScript object does. The audit-record test appends uuid-less lines directly and the test helper uses a fixed `/work` project path.

### Tool schemas and the MCP server

- Advertised tool schemas serialise `properties` (and combinator-description key lists) in sorted order because `InputSchema` is `map[string]any`; Pi declares them in insertion order. `required` keeps its order.
- Invalid `tools/call` params carry a fixed description instead of the SDK's zod text.
- The MCP `initialize` result is serialised with sorted keys; the SDK writes its own key order. The values are the same.

### Session files and logs

- `syncSharedSession` takes `host`, `modelID` and `promptDigest`; its `syncResult:` line carries the row and reason in one line where the TypeScript logs them across its trace.
- The persisted state file is the TypeScript's (`s-<sha256 of the UTF-16LE pi session id>.json`, version 1), under PiG's agent dir rather than Pi's, so the two bridges never read each other's pointers.
- A prefix write re-emits the retained records through a key-order-preserving field rewrite (`sessionId`, and `parentUuid` on the suffix's first record), where the TypeScript spreads the object.
- The fake Claude Code the unit tests drive echoes completed blocks before closing them and writes session records, as the real one does; the TypeScript tests stub the SDK instead.
- The `[moduleInstanceId]` bracket is dropped from log lines (the TypeScript `diag/*.mjs` parsers expect it); the deadlock-check regex was adapted. The `imported roles:` debug line and the sanitized-id list are dropped.
- Stderr tail counts runes where the SDK counts UTF-16 units.
- An empty `CLAUDE_CONFIG_DIR` counts as unset (`??` in JavaScript would use it), and with `HOME` unset the Claude config dir falls back to the account's home directory instead of a relative `.claude`.
- Verifying an empty session file reports `err=no records` where cc-session-io reports `"undefined" is not valid JSON`.
- An attachment whose `AfterIndex` is out of range is skipped without cc-session-io's console warning (no stderr in an extension).
- `pending_permission_requests` redelivery is not implemented: it is never sent without `canUseTool`.
- The package is Unix-only (`syscall.WaitStatus`).

### Provider stream and notices

- `Details.executionTime` is an `int64`.
- The "Claude Code returned an error result" replacement is unreachable, as in the TypeScript (the loop stops at the error result). A failed query (error result, process exit, panic) commits its recording dirty, as the TypeScript does; nothing drops the mirror any more.
- Abort lifetime is proven by the live smoke's tool round trip. Abort follows `ctx.Signal()`, PiG's run-scoped signal, where the plan said `ctx.Done()`: the per-request `Done()` is cancelled when each provider call ends, which would kill a query parked at a tool call between calls; `Done()` is used only when a context carries no signal.
- Abort is honoured while Claude Code starts: the call's cancellation reaches the spawn until the `initialize` answer arrives (spike S2 saw about 4 s, inferred to be user `SessionStart` hooks), so an abort then ends the turn as aborted instead of waiting; after that, the stream's own abort wiring takes over, so a parked query still survives between calls. The isolated and AskClaude paths spawn under the call's context. `claude --version` is bounded by 10 s and runs once at a time; a probe that times out is logged and does not fail the query, and an abort during the probe ends the turn as aborted without caching a result. Only the leading `x.y.z` of the version output is read.
- The cost of a turn leaves out pi-ai's `cost.tiers` and `cacheWrite1h`. The registered models carry zero rates and no tiers, so the cost is zero either way.
- Every stream event carries a deep copy of the turn so far, where the TypeScript hands out the live object: PiG may read an event after the bridge moves on. The copying grows with the square of the turn's length.
- The startup notice is shown only when PiG's mode is `tui`, as in the TypeScript, and stays pending otherwise. The mode is read from each call's context (`Host.Mode()`); the TypeScript remembers it from `session_start`. `reportHeldRateLimit` runs at the start of each call rather than inside the consume loop.
- Prompt-too-long: the CLI exits 1 with empty stderr after the input ends; the bridge surfaces the `is_error` text (`resultErrorText`), not the bare exit.

### Rate limits

- Headers go to the debug log only (D1).
- The reset time renders as en-US `3:04:05 PM` with a plain space, where modern Node's `toLocaleTimeString` uses U+202F.
- The `onResponse`-throw case has no PiG counterpart.
- Non-string elements of a result's `errors` are rendered with Go's `fmt.Sprint`, which differs from JavaScript's `String()` for objects.

### Isolated queries

- The executable is resolved process-wide. The TypeScript reloads config per summary cwd, so a project-level `pathToClaudeCodeExecutable` cannot differ per session here.
- A missing binary fails the call with a notice (D2).
- Input is ended right after the user write on the isolated path.

### AskClaude

- `enabled: "false"` as above; rendering as lines (D6); rune-based truncation; `Definition(b, cfg, agentDir, host, requestContext)` has the signature the import cycle forces; the deprecation notice date comes from `time.Now()`.
- A mid-run abort returns the partial text gathered so far, as the TypeScript does; an abort before Claude Code starts fails the tool with `Error: Aborted`.

### Protocol client

- There is no Node Agent SDK: the client spawns `claude` with `--permission-mode bypassPermissions` and the SDK's argv, and speaks the newline-delimited JSON control protocol. Argv and the `initialize` request are pinned by a snapshot recorded from the Node SDK 0.3.310 (`scripts/dev/record-sdk-argv.mjs`).
- Every Claude Code child gets `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, overwriting an inherited value, as the TypeScript sets it on its own `process.env` at load (`index.ts:2465`) for every child to inherit. The argv snapshot's recorder builds the environment without `process.env`, so the snapshot comparisons leave this variable out and `TestBuildEnv` pins it.
- `Close` whose context ends before the child exits kills the child at once; the SDK's close always escalates SIGTERM after 2 s and SIGKILL 5 s later.
- A `pathToClaudeCodeExecutable` ending in `.js`, `.mjs` or `.ts` runs as `node <path> …`, for `--version` and the query, as the SDK does; without `node` on `PATH` the call fails with a notice.
- Between turns no Claude Code process is alive in either bridge: the query ends at the end of a turn and the next turn resumes the session. PiG's `new_session` replaces the extension runner (D70) and the pre-`/new` runner was observed gone after the next prompt.
- Claude Code children are killed at `session_shutdown`, the counterpart of the SDK's `killAll` at process exit: every live query is aborted, then every child still running gets SIGKILL (`ccproto.Shutdown`). This matters because Claude Code parked at a tool call does not exit when its stdin ends and keeps calling the API. Per PiG's docs (`extensions.md`, `rpc.md`, `cli-integration.md`) `session_shutdown` is sent on exit (end of input, SIGTERM and SIGHUP), on `/new`, `/resume`, `/fork` and `/clone`, on the RPC `new_session`, `switch_session`, `fork` and `clone`, and on reload. Not covered: a PiG killed with SIGKILL or crashing sends no `session_shutdown`, and its Claude Code children outlive it. `TestIntSessionNewMidTurn` (live) checks the mid-turn `new_session` case; see [verification.md](verification.md).

### Live-test findings

- The live midturn compaction test caught a parity gap: the port passed the bare tag `session_compact` and dropped the event's `reason` and `willRetry`. Fixed: the tag is `session_compact:<reason>:willRetry=<bool>` as in the TypeScript, unit-tested, and the midturn test passed on its rerun. `session_tree` is bare in both.
- The Go port of `int-session-rebuild` lives beside the contract tests (`internal/ccproto/live_rebuild_test.go`), not under `tests/live`. Its first case (open, clear, re-add) is covered by `TestResumeRereadsTheJSONLFromDiskOnEveryCall` because `ccsession` has no Open+Clear primitive.
- `int-attachment-rebuild` and `int-parallel-tool-results` are not RPC tests; their bodies are `-tags live` tests in `internal/ccproto` and `tests/live` runs them.
- The alternative provider for the AskClaude, image and session-resume tests must come from `CLAUDE_BRIDGE_TESTING_ALT_PROVIDER`, `CLAUDE_BRIDGE_TESTING_ALT_MODEL` and that provider's API-key variable, because every live run uses a fresh `PIG_HOME`/`PIG_CODING_AGENT_DIR` (the TypeScript suite used the real agent dir). Without them those checks skip.
- The deadlock-check log pattern, the shutdown test (a third case for the stdin close) and the subagent test (our own agent definition, run through `@tintinweb/pi-subagents`) are adapted as listed in [verification.md](verification.md).

## Caught up to 0.11.0

The port followed pi-claude-bridge from 6aa276a to acbe45b (0.10.0 and 0.11.0, 100 commits). Ported: the content-based session sync (#222) with its live recording, cuts, prefix writes, forks and persisted state; the conversion changes (#227, #207, #242); the child environment (f502f5d, 2edde93, e93d51d), `settingSources: ["user"]` and the end of the project config (#198); the default output style (#220); thinking off (#152); provider env; the Extra Usage notice (#201, #213); same-session routing (#111); parked-query closing at shutdown (#210, as D10); the bash default timeout in the `tool_call` hook (#203); the fallback fix (87f67d1). The argv snapshot predates some of these, so `TestArgvMatchesNodeSdkSnapshot` sets `EnvAddedAfterSnapshot`, `--setting-sources=user`, `--session-id` and `outputStyle` aside, and the unit tests pin them instead.

Port-only, with no TypeScript counterpart: **`CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1`** in `CCChildEnv`. In Claude Code 2.1.319 feature-flag evaluation (`Ph()`) requires both no disable variable and telemetry on, and `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` counts as telemetry off, so the TypeScript already runs with flags off; the explicit variable also keeps the disk cache closed should `CLAUDE_CODE_GB_DISK_CACHE_WHEN_TELEMETRY_OFF` be exported, and `TestDisableFeatureFlagsTurnsFlagEvaluationOff` pins the behaviour.

Not ported: the AskClaude split (D8), `CLAUDE_BRIDGE_TRACE_DIR` and the `diag/` tooling (D9), the per-session scope of shutdown (D10), the removal of the `provider.plan` startup notice (the port detects the plan instead and never asked), and the `BRIDGE_VERSION`/SDK version log line at load. D1 to D7 above still hold.

## Caught up to f4358a3

The port followed pi-claude-bridge from acbe45b to f4358a3 (0.12.0 to 0.13.3 and the unreleased commits after it, 43 commits). Ported: the dropped-message warning (#246); the Extra Usage warning and error note (f14f2ed); tool calls Claude Code rejects (#218); the whole system prompt and `provider.systemPromptPreset`, with prompt capture and its hooks removed (#262); the inline prompt resume and what it needs (#274, #306, #305, #297); per-block uuids (#290) and sibling attachments (#327) in the cut; tool-call arguments while they stream (#294); rate-limit headers (#275) and warnings (#315); usage, user settings in safe mode and the early abort of one-off calls (5630578, #284); `CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off` (83991c3); `provider.disableAllHooks` (#317) and `provider.userSettings` (#252); the unreplayable tail turn (#248); Mythos listed last (#259).

Where the port differs:

- **The inline prompt resume follows the Claude Code version.** TypeScript: only its bundled binary gets the prompt written into the session file; a `pathToClaudeCodeExecutable` keeps the stdin path. Port: there is no bundled binary (D2), so a `claude` of 2.1.321 or newer, the version the TypeScript bundles and proved it on, gets the inline prompt and an older or unreadable version the stdin path. `TestAnInlinePromptAfterAToolResultResumesWithoutASyntheticReply` pins the behaviour on the installed binary.
- **An invalid `provider.systemPromptPreset` does not stop the extension.** TypeScript: a startup error. Port: the value is reported in the debug log and counts as `"claude_code"`, as every other mistyped key is skipped.
- **Tool-call arguments are re-parsed, not parsed incrementally.** TypeScript: pi-ai's `ToolCallArgumentsStream`. Port: `partialToolArgs` parses the argument text read so far, at every delta below 4 KB and once per KB after, with pi-ai's rules for incomplete text; malformed text keeps the last arguments shown. A finished call that never got Claude Code's completed block has no `argumentsError`.
- **PiG's prompt, not pi's, was measured against Anthropic's third-party check.** `TestPigSystemPromptStaysOnThePlan` sends the default prompt of PiG 0.9.5 as the preset's append and alone; both stayed on the plan on 2026-12-21.

Not ported: the pi-ai api registry entry for direct `complete()` calls (#268; PiG has no such registry), the parent UI kept across a headless subagent's start (#292; the port has no process-wide UI, each call notifies through its own host), the memoized bundled binary (#287; the port never ran the Agent SDK), the `CLAUDE_BRIDGE_TRACE_DIR` keys (D9) and the `diag/` probes.

## Pi-only tests that are not ported

The TypeScript suite has 45 `tests/unit-*.mjs` files. Those that test Pi-only wiring with no PiG counterpart are not ported:

- `unit-provider-registration` and `unit-pi-streamfn-inventory` (Pi's `registerProvider` and stream-function wiring; PiG registers the provider through the SDK factory, covered by `extension_test.go` and `pig install --validate-only`).
- `unit-session-cwd` "shares the store across module instances" (D4).
- Four `unit-queued-steer` cases that need a live SDK loopback.
- The `sponsorMarkRebuildForSession` cases (D4).

The remaining unit tests are ported to Go with the same fixtures; where a test reached into `index.ts` through its `__test` seams, `internal/bridge` has an equivalent internal seam.
