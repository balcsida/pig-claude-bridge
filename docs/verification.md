# Verification

Evidence that the Go port behaves like the TypeScript bridge against the installed Claude Code. Sections
marked *(Task 25)* are filled in by the final verification task.

## Versions

- Claude Code: `2.1.310 (Claude Code)` (`claude --version`, `~/.local/bin/claude`) at the first run; `2.1.319` at the 2026-11-09 re-run below; `2.1.353` at the 2026-12-21 one
- Agent SDK mirrored: 0.3.310
- TypeScript reference: pi-claude-bridge commit 6aa276a, plus the ported commits listed in UPSTREAM.md (up to f4358a3)
- PiG Go SDK: v0.9.5 under `github.com/Pi-in-Go/PiG/extensions/sdk` since 2026-12-21 (v0.7.0 since 2026-11-09 and v0.5.3 before, both under the module's old path); the unit suite passed unchanged at each move
- Go: see `extensions/pig-claude-bridge/go.mod`

## Contract tests

`extensions/pig-claude-bridge/internal/ccproto/live_contract_test.go` (build tag `live`) pins the undocumented
Claude Code behaviour the bridge depends on. It ports every test in `tests/int-cc-contracts.mjs`, plus
`TestInitializeResultAcceptedByCLI`, `TestToolsCallCarriesToolUseIdMeta` (S2) and `TestDisallowedToolsRemovesBash`.

How to run (by hand, never in CI; it spends a little `claude-haiku-4-5` quota through the real Claude Code login):

```
cd extensions/pig-claude-bridge
go test -race -tags live -count=1 -v ./internal/ccproto/
```

This runs the whole package, so a new contract test needs no pattern update: the unit tests, the contract tests and
the rebuild, attachment and parallel-result live tests that `tests/live` also runs.

- Without the tag the file is not compiled; with it, each test skips itself when `claude` is not on PATH.
- Each test runs the child in a fresh scratch directory; the only part of `~/.claude` touched is that
  directory's project hash directory, which is removed afterwards.
- Re-run on every Claude Code bump. A failure names the broken assumption.
- Re-run on 2026-11-09 against claude 2.1.319 (PiG SDK v0.7.0): all 24 contract tests passed, the 22 above plus
  `TestDisableFeatureFlagsTurnsFlagEvaluationOff` (the child's debug log reports the session-notices flag as
  `false(disabled)`; without the bridge's env the same line reads `true(payload)`) and
  `TestOutputStyleDefaultOverridesAUserLevelOutputStyle`. `TestGetUsageAnswersWithKeyedWindows` was tightened
  on the way: `get_usage` reports a window the account has not opened as `null` (`five_hour` that day), which
  the test now accepts. The CLI's MCP `clientInfo.version` is `2.1.319`.
- Re-run on 2026-11-09 after the catch-up with pi-claude-bridge 0.11.0: all 26 contract tests passed, the 24 above
  plus `TestEmptyToolResultsAreSubstitutedLive` (CC records "Command failed with no output" for an errored empty
  result and "(<tool> completed with no output)" otherwise, the placeholders the import writes) and
  `TestForkSessionAndSessionIDFlags` (`--fork-session --resume-session-at <uuid> --session-id <new>` runs as the new
  session, carries the forked-at record and the source conversation; `--session-id` alone names a fresh launch).
- Re-run on 2026-11-18 against claude 2.1.327: the whole package passed unchanged, all 36 live tests (contract,
  rebuild, attachment and parallel-result). The CLI's MCP `clientInfo.version` is `2.1.327`. Agent SDK 0.3.327
  against 0.3.310 adds nothing the bridge uses: `mcpServersDelivery` does not cover in-process servers, and the new
  `session_writes_lost` system message (disk full or over quota at exit) is ignored like any other system subtype.
- 2026-11-22, claude 2.1.330, the three `provider.webTools` contract tests passed:
  - `TestWebToolsRunInsideClaudeCodeBesideAServedTool`: with `--tools=WebSearch,WebFetch` beside the served MCP tool,
    `init.tools` is `[WebFetch WebSearch mcp__custom-tools__alpha]`; a `WebFetch` call is answered by Claude Code with a
    `tool_result` user frame (string content, never dispatched to our server) and the answer follows as a later
    assistant message before the one `result`.
  - `TestAWebCallBeforeAnMcpCallIsAnsweredWhileTheMcpCallIsParked`: one message holding `WebFetch` then `alpha`;
    Claude Code answered the web call (4.7 s) and only then called `alpha`, which the test kept parked until 20 s.
  - `TestAWebCallAfterAnMcpCallIsNotStartedUntilTheMcpCallReturns`: the same message in the other order; Claude Code
    parked on `alpha` and answered the web call only after its release. Both skip when the model does not put the two
    calls in one message in the asked order.
  - Both web tools work with `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` and `CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1` set
    (probed by hand with `claude -p`).
- 2026-11-22: `TestIntWebTools` (tests/live) passed: PiG runs its `WebFetch` tool once and gets Claude Code's result,
  the second turn's sync path is `reuse`, and after a model switch the path is `rebuild` and the new session file
  holds the `WebFetch` call and its result. `TestIntWebSearch` passed too: PiG runs its `WebSearch` tool once, the
  result is Claude Code's (`Web search results for query: ...` and the links), and the second turn's sync path is
  `reuse`. `TestIntWebToolsOnAnotherProvider` was skipped (no alternative provider
  in the environment); its logic is covered by the unit test `TestWebToolsAnswerOnlyOnClaudeBridgeModels` only. Run
  once by hand and not kept as tests: a message with `WebFetch` then `read` (PiG ran both, 5 messages recorded, next
  turn `reuse`) and one with `read` then `WebFetch` (PiG ran `read` only, next turn `reuse`).
- 2026-12-21, claude 2.1.353 on Linux, PiG 0.9.5 (upstream pi 1.9.0), after the catch-up with pi-claude-bridge f4358a3:
  the whole package passed, 97 tests (`go test -race -tags live -count=1 -v ./internal/ccproto/`, 144 s). Before the
  catch-up the 2.1.330 set had passed on 2.1.353 too, apart from the two runs noted below. New in this run:
  - `TestAnInlinePromptAfterAToolResultResumesWithoutASyntheticReply`: a session file ending at a tool result, with
    the prompt on stdin, makes Claude Code send "No response requested." as an assistant message ahead of it (the
    control arm). With the prompt written as the file's last record and `Options.ResumeInterruptedTurn`
    (`CLAUDE_CODE_RESUME_INTERRUPTED_TURN=1`, `..._MAX_AGE_MS=0`, `--await-initialize`) the one request carries the
    tool result, the prompt and its image, no filler, the served MCP tool and the appended system prompt; the prompt
    is on disk once and its uuid is replayed.
  - `TestPigSystemPromptStaysOnThePlan`: PiG 0.9.5's default prompt (`testdata/pig-0.9.5-default-prompt.txt`), as the
    preset's append and as the whole system prompt, answered like the control with no `overageInUse`. The account had
    Extra Usage out of credits (`overageStatus: rejected`), so a gated prompt would have failed with a 400.
  - `TestTotalTokensReminderOffDropsTheTokenCountdown`: without the variable the request for `claude-haiku-4-5`
    mentions `total_tokens`; with `CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off` it does not.
  - `TestSafeModeKeepsSettingsEnvAndDropsCustomizations`: with `--setting-sources=user`, a `settings.json` whose `env`
    names the stub API still routes the request there under `--safe-mode --disable-slash-commands`, while its
    `UserPromptSubmit` hook does not run and `CLAUDE.md` is not loaded; without the flags both happen.
  - `TestUserHooksStayOutWithDisableAllHooksOrNoUserSettings`: the same hook runs by default and does not run with
    `disableAllHooks:true` in `--settings`, nor with an empty `--setting-sources`.
  - Two results of the first run on 2.1.353 that were not the bridge's: `get_usage` answered `rate_limits: null`
    (with `rate_limits_available: true`, in 0.1 s) for some minutes and then the keyed windows again, so
    `TestGetUsageAnswersWithKeyedWindows` now skips on that reply (the footer falls back to the event's windows);
    and `TestForkSessionAndSessionIDFlags` failed once because the model answered the first prompt with prose
    instead of the word, and passed on the next run.
  - Claude Code's changelog from 2.1.331 to 2.1.353 was read for what the bridge uses: `--tools` given as one value
    (2.1.333) is how the bridge passes it, `keep_alive` stream-json lines (2.1.333) are skipped by the transport, and
    the changed attribution of mid-turn messages where feature flags are not fetched (2.1.332) leaves steering
    working, as the steer cases of `TestIntToolMessage` below show.
- 2026-12-21, the same versions, `CLAUDE_BRIDGE_TEST_NO_USER_HOOKS=1 scripts/live/run-all.sh`: `verify`,
  `int-cache-git`, `int-cache`, `int-cross-resume`, `int-multi-turn` and `int-smoke` passed, and so did every Go RPC
  test that ran (20; `TestIntToolMessage` after its marker was corrected, see below); `TestIntImageSession`,
  `TestIntSessionResume`, `TestIntWebToolsOnAnotherProvider` and the AskClaude smoke check were skipped (no
  alternative provider in the environment). The debug logs of the run hold 41 `reuse`, 8 `rebuild`, 1 `prefix-write`
  and 37 `clean-start` sync decisions; `TestIntCompactMidturnRebuild` took the inline resume (`inline=true` on its
  continuation query). What the run needed that is not the bridge's:
  - the user's Claude Code plugin hooks left workers behind that outlived `pig`, hence
    `CLAUDE_BRIDGE_TEST_NO_USER_HOOKS=1` (`provider.disableAllHooks` in the run's `claude-bridge.json`);
  - `node` on `PATH` was a wrapper around another runtime, which PiG refuses for the TypeScript fixture extensions
    ("TypeScript extensions need Node.js 22.13 or newer"), so the run put a real Node first on `PATH`;
  - on Linux `leaked_processes` listed its own `$(...)` subshell as a survivor (one per check); it now starts from
    `BASHPID`;
  - `TestIntSessionCompact`, `TestIntSessionNew`, `int-cross-resume.sh` and `sessionRecordsFrom` still looked for
    debug lines the 0.5.0 session sync had replaced (`flavor=preserved`, `clearing`, `query done, session=`); they
    assert the current ones (`syncResult: path=... sessionId=...`, `session_start:new: retaining`,
    `query-end: outcome=complete ccSession=`), as the TypeScript tests do since 0.11.0.
- 2026-12-21, claude 2.1.354 (Opus 5.6 and Sonnet 5.6): the whole package passed, `TestGetUsageAnswersWithKeyedWindows`
  skipped on `rate_limits: null` again. Probed by hand with `Options.Model`: `claude-opus-5-6`, `claude-opus-5-6[1m]`,
  `claude-sonnet-5-6` and `claude-sonnet-5-6[1m]` each answered on the plan, and `modelUsage` reported
  `contextWindow` 1000000 and `maxOutputTokens` 128000 for all four. The one failure of the first run was the test's
  own: `TestIncludeGitInstructionsFalse...` made a commit that the machine's git signed through an agent which asked
  and timed out, so the test's commit (and those of `int-cache-git.sh`) are now unsigned. Nothing in the 2.1.354
  changelog touches what the bridge uses besides the two models.
- Not covered (as in TypeScript): `DISABLE_AUTO_COMPACT`, steer draining at tool boundaries, `rate_limit_event`
  shape; `updatedInput` on allow cannot be expressed through the client (it answers `can_use_tool` with the
  "not provided" error).
- Beyond the TypeScript file: `TestGetUsageAnswersWithKeyedWindows` pins the `get_usage` reply the footer's usage
  status reads. A held rate-limit reset (`cedar_ember` grants) has not been observed live, so its shape is unpinned.

Differences from the TypeScript file:
- "the SDK treats our McpServer as an opaque endpoint" has no Go counterpart; `TestMcpMessageMethodsStayWithinTheServedSet`
  pins the CLI side (it only sends `initialize`, `notifications/initialized`, `tools/list`, `tools/call`).
- "a streamed prompt keeps the query open" is checked on the child process: it stays alive 5 s after `result` with
  stdin open and exits once input ends.

Observed (recorded, not asserted):
- After the prompt-too-long `is_error` result, ending input makes the CLI exit with code 1 and empty stderr
  (`Claude Code process exited with code 1. stderr: `), where the TypeScript SDK throws "too long".
- The CLI's MCP `initialize` params: `protocolVersion` `2025-11-25`, `capabilities` `{}`, `clientInfo`
  `{name: claude-code, title: Claude Code, description, websiteUrl, version: 2.1.310}`.
- `TestUnservedToolUseIsAnsweredByCCNeverDispatched`: the model declined the bait this run, so only the
  never-dispatched half was exercised.

Run on 2026-10-25, claude 2.1.310 (all 22 contract tests passed; `-v` output trimmed of `=== RUN` lines and the
unrelated unit tests the pattern also matched):

```
--- PASS: TestToolsCallCarriesToolUseIdMeta (7.01s)
--- PASS: TestToolsCallNamesTheBareToolNotTheMcpAlias (7.89s)
--- PASS: TestToolsEmptyExposesNoBuiltinTools (6.66s)
    live_contract_test.go:441: model declined the bait; nothing more to pin
--- PASS: TestUnservedToolUseIsAnsweredByCCNeverDispatched (11.36s)
--- PASS: TestDisallowedToolsRemovesBash (13.15s)
    live_contract_test.go:515: exit after the failure result: Claude Code process exited with code 1. stderr: 
--- PASS: TestIsErrorCanBeTrueOnAResultWhoseSubtypeIsStillSuccess (4.53s)
--- PASS: TestResultModelUsageReportsTheServedContextWindow (7.79s)
--- PASS: TestIncludePartialMessagesYieldsTheStreamEventShapesProcessStreamEventDestructures (8.09s)
--- PASS: TestMessageDeltaUsageCarriesThinkingTokensNestedUnderOutputTokensDetails (6.70s)
--- PASS: TestAStreamedPromptKeepsTheQueryOpenPastResultUntilInputEnds (12.65s)
--- PASS: TestMcpMessageMethodsStayWithinTheServedSet (15.95s)
    live_contract_test.go:688: MCP initialize params: map[capabilities:map[] clientInfo:map[description:Anthropic's agentic coding tool name:claude-code title:Claude Code version:2.1.310 websiteUrl:https://claude.com/claude-code] protocolVersion:2025-11-25]
--- PASS: TestInitializeResultAcceptedByCLI (9.08s)
--- PASS: TestJSONSchemaIsServedVerbatimNestedObjectsAndAnyOfConstSurvive (9.76s)
--- PASS: TestResumeRereadsTheJSONLFromDiskOnEveryCall (12.64s)
--- PASS: TestArbitrarySanitizedToolUseIdsInAnImportedTranscriptResumeFine (7.14s)
--- PASS: TestCCWritesEachToolResultOfAParallelTurnAsItsOwnTranscriptRecord (8.32s)
--- PASS: TestRepairToolPairingKeepsEveryResultOnlyWhenTheyShareOneUserMessage (0.00s)
--- PASS: TestEnableClaudeaiMcpServersZeroSuppressesClaudeAiCloudMcpServers (8.12s)
--- PASS: TestStrictMcpConfigSuppressesFilesystemMcpServers (10.72s)
--- PASS: TestThinkingDisplaySummarizedIsStillAnAcceptedFlagValue (6.91s)
--- PASS: TestClaudeMdExcludesPreventsNativeAgentsMdFromDuplicatingForwardedInstructions (9.51s)
--- PASS: TestIncludeGitInstructionsFalseStripsGitStatusAndKeepsThePresetStaticAcrossGitTransitions (19.87s)
PASS
ok  	github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto	206.047s
```

### Fix-round re-run

Review fixes: bounded the exit waits (15 s), asserted the recorded exit behaviour (non-nil exit error, no "too long" in it
or in stderr) and added a `Read` positive control to `TestDisallowedToolsRemovesBash`. Compile check, which costs no quota:
`cd extensions/pig-claude-bridge && gofmt -l . && go vet -tags live ./internal/ccproto/` (clean). Targeted re-run with
`claude --version` = `2.1.310 (Claude Code)`:

```
go test -race -tags live -count=1 -run 'TestIsError|TestDisallowedToolsRemovesBash' ./internal/ccproto/ -v
--- PASS: TestDisallowedToolsRemovesBash (13.30s)
--- PASS: TestIsErrorCanBeTrueOnAResultWhoseSubtypeIsStillSuccess (4.69s)
PASS
ok  	github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto	19.779s
```

## Live integration *(Task 25)*

Part 1 of 3 (Task 25a): the harnesses, the four shell scripts, the quick gate and one RPC test. Parts 25b/25c add the
remaining RPC tests. Everything below spends real Claude Code quota and is run by hand, never in CI.

Layout: `scripts/live/{lib.sh,verify.sh,run-all.sh,int-smoke.sh,int-multi-turn.sh,int-cache.sh,int-cache-git.sh}` and
`tests/live/` (its own zero-dependency Go module, every file behind `//go:build live`).

Environment contract (`lib.sh` and `tests/live/harness.go` agree): one work directory per run
(`CLAUDE_BRIDGE_TEST_WORK_DIR`, default `scripts/live/work/<timestamp>`), logs in `CLAUDE_BRIDGE_TEST_LOG_DIR`
(default `<work>/logs`); fresh `PIG_HOME`/`PIG_CODING_AGENT_DIR` under the work dir with settings
`{"defaultProvider":"claude-bridge","defaultModel":"claude-haiku-4-5"}`; `PI_CODING_AGENT_DIR` and `PIG_USE_PI_DIRS`
unset; `-e <repo>` on every `pig` call; real `HOME` (Claude Code's login); `CLAUDE_BRIDGE_DEBUG=1` with a per-test
`CLAUDE_BRIDGE_DEBUG_PATH`. The alternative provider comes only from `CLAUDE_BRIDGE_TESTING_ALT_PROVIDER` /
`CLAUDE_BRIDGE_TESTING_ALT_MODEL`; no `.env*` file is read. When either is unset the AskClaude check prints
`SKIP (<the unset variables> unset)` and counts as skipped. AskClaude is enabled through the agent-dir
`claude-bridge.json` (`{"askClaude":{"enabled":true}}`): PiG's project config dir name is host-decided, so this is the
stable equivalent of the TypeScript smoke's project `.pi/claude-bridge.json`.

How to run: `scripts/live/verify.sh` (quick gate), `scripts/live/int-*.sh`, `cd tests/live && go test -race -tags live
-count=1 -v ./...`, or `scripts/live/run-all.sh` for everything plus a results table. Scripts fail on a process that
outlives pig (identified by the work dir in its environment); the Go harness records pig's descendants before stopping
it and fails the test on any survivor.

Adaptations from the TypeScript suite:
- `pi` is `pig`; `-e "$DIR"` is `-e "$ROOT"`. The `jq` paths are unchanged: PiG's `--mode json` records have the same
  `.message.role/provider/model`, `.assistantMessageEvent`, `.message.usage` and `tool_execution_start.args` shapes.
- The multi-turn and cache scripts read `package.json`, `README.md`, `tsconfig.json` and `LICENSE` from their working
  directory; this repo has no README or tsconfig and its package is `pig-claude-bridge`, so `lib.sh` writes a fixture
  project (`<work>/project`, name `pi-claude-bridge`, version 4.7.2, target ES2022, this repo's LICENSE) and runs there.
  Prompts and assertions are verbatim; `EXPECTED_VERSION` is read from the fixture.
- The deadlock regex drops the `[id]` segment of the Go debug line: `^\[[0-9]{4}-[0-9]{2}-[0-9]{2}T[^]]+\] (BUG:|WARNING: [0-9]+ MCP handlers still waiting)`,
  with `check_deadlock_logs --selftest` (run first by `run-all.sh`).
- `TestIntSessionNew` ports `int-session-new.mjs` with its markers unchanged and adds an orphan check after `new_session`.
- The Go harness's default cwd is `<work>/project`, where the TypeScript harness ran in the repo root; the tests that read
  repo files run in a temp project holding copies (`projectDir`).
- When Claude Code's config dir is not writable, the shell probe reports the system's error text (`Permission denied`)
  where the TypeScript reports Node's error code (`EACCES`); the Go harness maps EACCES, EPERM, EROFS and ENOENT to their
  codes as the TypeScript prints them.

Run on 2026-10-25 (one work dir, `scripts/live/work/gate`): pig `0.5.3+1.4.0.74f46864`, claude `2.1.310 (Claude Code)`,
go `1.27.3 darwin/arm64`; Node was not run by this task (PiG runs it for its own extensions).

The table was assembled by hand from the individual runs above; `run-all.sh` was not run (its row builder is proven
by `run-all.sh --selftest` without quota).

| step | result | seconds |
|---|---|---|
| `verify.sh` (validate-only, int-smoke, idle footprint) | ok | 45 |
| `int-smoke.sh` | PASS: 5 passed | 37 |
| `int-smoke.sh: tool: AskClaude responds` | SKIP (CLAUDE_BRIDGE_TESTING_ALT_PROVIDER unset) | 0 |
| `int-multi-turn.sh` | PASS: 5 of 5 | 76 |
| `int-cache.sh` | PASS: 7 turns, hit 97-99% from turn 2, clean-start 1 / reuse 4 / rebuild 0 | 37 |
| `int-cache-git.sh` | PASS: 12 turns, commit inside turn 6, hit% 98 -> 98 -> 99, clean-start 1 / reuse 7 / rebuild 0 | 73 |
| `TestIntSessionNew` | PASS (clearing marker seen, first post-`/new` syncResult `clean-start`) | 22 |
| deadlock check over the run's logs | no bridge deadlock warnings | 0 |

Orphan check (`TestIntSessionNew`): between turns pig's only descendant was the extension runner; no `claude` process
was alive at that point, so the check passed without a survivor but also without a parked `claude` to observe (it
needs a snapshot taken mid-turn to be non-vacuous). The pre-`/new` runner was gone after the next prompt.

Fix-round re-run (`TestIntSessionNew` only; it now logs the claude count in the snapshot and matches `claude` by the
executable's basename). The orphan check is vacuous here, as the log line says:

```
go test -race -tags live -count=1 -run TestIntSessionNew -v ./...
    int-session-new_test.go:99: claude processes in the pre-/new snapshot: 0 (0 means the orphan check below is vacuous)
    int-session-new_test.go:114: pre-/new descendant pid 80147 still alive: false (.../runner)
--- PASS: TestIntSessionNew (23.77s)
ok  	github.com/balcsida/pig-claude-bridge/tests/live	25.050s
```

### Live integration, part 2 of 3 *(Task 25b)*

Session and compaction RPC tests under `tests/live/`, each run once on its own
(`go test -race -tags live -count=1 -run 'Test<Name>$' -v ./...`) in one work dir (`scripts/live/work/25b`) on
2026-10-25: pig `0.5.3+1.4.0.74f46864`, claude `2.1.310 (Claude Code)`, go `1.27.3 darwin/arm64`. Hand-assembled, one row
per test; SKIP rows are separate. The temp agent dirs of the compaction tests carry `settings.json` only
(`compaction.keepRecentTokens: 50` and so on), the project dir is a temp copy of what the original read from the repo root.

| test | result | seconds |
|---|---|---|
| `TestIntServedWindow` | PASS (`result: served contextWindow=200000 ... registered=200000`) | 9.0 |
| `TestIntCursorAfterTools` | PASS (no rebuild, at least one reuse) | 16.5 |
| `TestIntCompactBaseline` | PASS | 32.9 |
| `TestIntSessionCompact` | PASS (first post-compact sync: rebuild, preserved, same sessionId) | 32.3 |
| `TestIntCompactSplitturn` | PASS (compact returned in 9.3 s, split-turn marker present) | 34.4 |
| `TestIntCompactSecondCompact` | PASS | 52.9 |
| `TestIntBranchSummary` | PASS | 19.9 |
| `TestIntCompactAutoThreshold` | PASS (one threshold compaction, tokensBefore 14953) | 57.0 |
| `TestIntCompactMidturnRebuild`, first run | FAIL (the `session_compact:threshold` check, Finding 1; that run's output was not kept) | |
| `TestIntCompactMidturnRebuild` | PASS (after Finding 1 fix: tokens 81303 before the compaction, 12710 after) | 64.9 |
| `TestDeleteSessionPlusCreateSessionSessionIdPreservedAcrossFullWipe` (`internal/ccproto/live_rebuild_test.go`, case 2) | PASS | 12.8 |
| `TestRebuildOverCCWrittenToolUseRecordsResolvesCleanly` (same file, case 3) | PASS | 18.6 |
| `TestDeleteSessionWipesTheCompanionDirectory` (same file, case 4, offline) | PASS | 0.0 |
| deadlock check over the run's logs (10 debug logs) | no bridge deadlock warnings | 0 |

SKIP rows:

| test | result |
|---|---|
| `TestIntSessionResume` | SKIP (CLAUDE_BRIDGE_TESTING_ALT_PROVIDER / CLAUDE_BRIDGE_TESTING_ALT_MODEL unset) |

Findings:
1. Marker parity, `TestIntCompactMidturnRebuild` (fixed): the Go forward passed the bare `session_compact` and dropped
   the event's `reason` and `willRetry`; the TypeScript tags `session_compact:${reason}:willRetry=${willRetry}`
   (`session_tree` is bare there too, so it was already right). The bridge now logs
   `session_compact:threshold:willRetry=false: marking needsRebuild on session <id8>`; the regex stayed verbatim and the
   test passed on its one rerun.
2. `int-session-rebuild.mjs` is not an RPC test (cc-session-io plus the Agent SDK, no pi), so its four cases live beside the
   contract tests in `extensions/pig-claude-bridge/internal/ccproto/live_rebuild_test.go` (`-tags live`, run with
   `go test -race -tags live -count=1 -run 'TestDeleteSessionPlusCreateSession|TestRebuildOverCCWritten|TestDeleteSessionWipes' ./internal/ccproto/`).
   Case 1 (openSession + clear + re-add) is not duplicated: `ccsession` has no Open+Clear primitive, and
   `TestResumeRereadsTheJSONLFromDiskOnEveryCall` already asserts that a rewritten session file is what the next resume
   sees with no stale content. Case 4: `ccsession.Delete` already removes the companion directory, no parity gap.
   These three add to the 22 contract tests counted above (that run predates them).

### Live integration, part 3 of 3 *(Task 25c)*

The remaining integration tests, the cross-resume script and this results section. Each test ran once on its own
(`go test -race -tags live -count=1 -run '^Test<Name>$' -v ./...`) in one work dir (`scripts/live/work/25c`) on 2026-10-25.

Versions: pig `0.5.3+1.4.0.74f46864`, claude `2.1.310 (Claude Code)`, go `1.27.3 darwin/arm64`; node `v26.12.1`.

| item | result | seconds |
|---|---|---|
| `TestIntToolMessage` (9 subtests, one pig process) | PASS (all nine subtests; steer reached CC as a `queued_command` between the tool result and the next assistant record) | 156.8 |
| `TestIntAttachmentRebuild` (runs the two `internal/ccproto` tests below) | PASS (token returned with the carry; control did not return it) | 23.5 |
| `TestIntParallelToolResults` (runs the two `internal/ccproto` tests below) | PASS (3 results on disk; Claude read all three back) | 8.8 |
| `TestIntShutdownKillsCcAbort` | PASS (the `claude` under pig was gone within 5 s of the abort) | 11.2 |
| `TestIntShutdownKillsCcSigterm` | PASS (pig exited, no `claude` survivor) | 8.4 |
| `TestIntShutdownKillsCcStdinClose` | PASS (pig exited on end of input, no `claude` survivor) | 8.3 |
| `TestIntSubagentRpivCodebaseLocator` | PASS (foreground and background Agent runs, reentrant marker seen, no stuck-handler signature) | 53.9 |
| `int-cross-resume.sh` | PASS: 7 checks (fix-round rerun, see Cross-resume; the earlier runs read an untruncated debug log) | 10 |
| deadlock check over the run's logs (6 debug logs) | no bridge deadlock warnings | 0 |

SKIP rows:

| test | result |
|---|---|
| `TestIntImageSession` | SKIP (CLAUDE_BRIDGE_TESTING_ALT_PROVIDER / CLAUDE_BRIDGE_TESTING_ALT_MODEL unset) |

Adaptations from the TypeScript tests:
- `int-attachment-rebuild.mjs` and `int-parallel-tool-results.mjs` are not RPC tests: they call the conversion and
  session code and the Agent SDK directly, which `tests/live` (a separate zero-dependency module) cannot import. As for
  `int-session-rebuild` in 25b, the bodies are `-tags live` tests in `extensions/pig-claude-bridge/internal/ccproto`
  (`live_attachment_test.go`, `live_parallel_results_test.go`), and `tests/live/int-attachment-rebuild_test.go` and
  `int-parallel-tool-results_test.go` run them with `go test -tags live` and fail on a non-pass. Differences from the
  originals: the resumed query runs with no builtin tools (`--tools ""`, as the 25b rebuild tests), the attachment
  fixture is a temp dir outside the scratch project, and the scratch project replaces `process.cwd()`.
- `int-tool-message.mjs`: `-e ./tests/fixtures/slow-tool-extension.ts` becomes the absolute fixture path; each
  `it` is a `t.Run` with its own bound (the `{timeout}` of the original, run in a goroutine so a hang fails the subtest);
  `afterEach` restarts pig if it died. `getProjectDir(harness.DIR)` becomes the project hash of the harness cwd
  (`<work>/project`), read through the debug log's `query done, session=<id8>`. Markers, prompts and assertions are verbatim.
- `int-shutdown-kills-cc.mjs`: the two TypeScript cases (abort; SIGTERM) are kept and a third added for the stdin close,
  PiG's documented shutdown path. The chain is pig -> extension runner -> `claude`; `claude` is found by the executable's
  basename in the harness's descendant listing, with the same 5 s grace. A survivor would be a Finding; there was none.
- `int-image-session.mjs`: `--provider/--model` come from the environment only; the cleanup removes the project hash
  directory of the test's own cwd.
- `int-subagent-rpiv-codebase-locator.mjs`: ported, not skipped. `pig install npm:@tintinweb/pi-subagents@0.14.3
  --validate-only --json` validates (tools `Agent`, `get_subagent_result`, `steer_subagent`), and the Agent tool runs under
  pig. `PI_CODING_AGENT_DIR` becomes `PIG_CODING_AGENT_DIR` in a temp agent dir; the agent file is our copy at
  `tests/fixtures/agents/codebase-locator.md`, placed in the project's `.pi/agents/` (the directory pi-subagents reads).

### Mid-turn `new_session` *(final fix wave)*

One run on 2026-10-26 (`go test -race -tags live -count=1 -run 'TestIntSessionNewMidTurn$' -v ./...`), pig
`0.5.3+1.4.0.74f46864`.

| item | result | seconds |
|---|---|---|
| `TestIntSessionNewMidTurn` | PASS (one `claude` under pig with SlowTool parked; gone within the 10 s bound after `new_session`) | 17.0 |

The debug log shows PiG aborting the run (`consumeQuery: frame loop exited, aborted=true`) and then delivering
`session_shutdown` to the old runner (`WARNING: session_shutdown left state behind — contexts=1 …`, then
`session_shutdown: clearing 0 shared sessions`) before the replacement's `session_start:new`. So `session_shutdown` does
reach the bridge before the runner is replaced, but this run does not separate the shutdown kill from the abort that
precedes it; `TestSessionShutdownKillsLiveClaudeCodeChildren` (unit, fake Claude Code that ignores SIGTERM) covers the
shutdown kill on its own.

### Changes since the recorded runs

Made for issue #2 after the runs above and checked offline only (`go vet -tags live`, `bash -n`, the two
`--selftest`s and scratch inputs), not rerun against Claude Code:
- `run-all.sh` gives the `go test` run its own row, so a build failure in `tests/live` shows as `FAIL`.
- `verify.sh` requires `claude`, opens the idle fifo read-write (a pig that dies before reading it cannot block the
  script) and fails when pig has not exited 30 s after its stdin closes.
- The deadlock selftest covers the `BUG:` alternative and a near-miss; the AskClaude, image and session-resume skips
  name exactly the unset variables.
- `int-cross-resume.sh`: only the first record carrying `parentUuid` may be a root and every later one must name an
  earlier record (the recorded runs accepted a null `parentUuid` anywhere); records without the key stay outside the
  chain. The cleanup deletes only the run's own session file and companion directory, not the shared project's sessions.
- `TestIntToolMessage`: a subtest body never touches a `testing.T`; its failure comes back over a channel, so a body
  that outlives its bound cannot report into a finished test.
- `runExtensionLiveTests` takes the test names and needs a `PASS` line for each.
- The compaction ports share `prompter` and `checker`; second-compact, auto-threshold and the subagent test print the
  debug-log tail on failure (3000, 4000 and 6000 characters), as their originals do. The subagent test's temp agent dir
  is empty, as in the original.

## Footprint *(Task 25)*

Idle `pig --mode rpc` with the extension loaded and no prompt sent (`verify.sh` step 3, `footprint -p`, physical
footprint): **32 MiB across 2 processes** (pig 26 MiB, extension runner 6 MiB). Method: descendants of the pig pid, as
in SoL-PiG's `scripts/live/verify.sh`; stdin is a fifo held open until measured.

| side | version | command | MiB | processes | Claude Code at idle |
|---|---|---|---|---|---|
| pig (this port) | pig `0.5.3+1.4.0.74f46864` | `pig --mode rpc`, extension loaded, `verify.sh` step 3 | 32 (pig 26 + runner 6) | 2 | not spawned until the first prompt |
| pi with the TypeScript bridge | pi 1.4.0 | `pi --no-session -ne -e . --mode rpc`, idle before any prompt, fresh `PI_CODING_AGENT_DIR` | 205 (controller measurement, recorded as given) | 1 | not spawned until the first prompt |

Same descendant method on both sides. The TypeScript row was measured by the controller, not by this task.

## Cross-resume *(Task 25)*

Forward direction (a conversation recorded by the TypeScript bridge, resumed by this port): `scripts/live/int-cross-resume.sh`.

`tests/fixtures/pi-history-310.jsonl` is not a pi session file: it is the bare list of the 310 pi messages a real
claude-bridge session held (one JSON message per line, no header, no entry ids, no `cwd`; text, arguments and results are
placeholders such as `t0:128`). The script wraps it into a version-3 session file in the temp project (header with that
project's `cwd`, one `message` entry per line chained by `parentId`) and resumes it with `pig --session <file> -e <repo>
--mode json -p '<question>'`. PiG accepted the file, so the RPC `switch_session` fallback and the foreign-`cwd` case did not
arise (the header `cwd` is the temp project). The question, "What was the exact text of my very first message in this
conversation? Reply with just that text.", can only be answered from the recorded history (`t0:128`).

| check | result |
|---|---|
| the answer quotes the first message of the recorded history | PASS (`t0:128`) |
| the first turn's `syncResult` is `path=rebuild` | PASS |
| the rebuilt Claude Code session file exists under the project hash of the temp dir | PASS (`<claude dir>/projects/<hash>/<id>.jsonl`) |
| the first record is `type: user` | PASS |
| at least 311 records (324: the 310 messages as 297 rebuilt records, plus Claude Code's own records for the new turn) | PASS |
| the records chain (first record a root, every `parentUuid` names an earlier record) | PASS |
| `check_deadlock_logs` over the run | no bridge deadlock warnings |

The first run failed the chain check as first written (each `parentUuid` equal to the previous record's `uuid`): Claude Code
appends `queue-operation`, `attachment` and similar records of its own after the rebuilt ones, which break a strict
previous-record chain. The rebuilt records themselves chain strictly (checked by hand on that run's file). The check was
changed to the referential form above and the script rerun once. That rerun shared its work dir with the first run and
the script did not truncate the debug log, so its `path=rebuild` check could have read the first run's line. Fix round: the
script now truncates `$DEBUG_LOG` before the `pig` call and the check reads only this run's log; rerun once more, all seven
checks passed (10 s). Output of that rerun:

```
Answer: t0:128
PASS: the answer quotes the first message of the recorded history (t0:128)
First sync: syncResult: path=rebuild
PASS: the first turn rebuilt a Claude Code session (syncResult: path=rebuild)
PASS: the rebuilt Claude Code session file exists under the project hash
Records: 324, first type: user
PASS: the first record is a user record
PASS: the session holds at least the 310 recorded messages plus the new turn (>= 311 records)
PASS: the records chain in order (first record is a root, every parentUuid names an earlier record)
Failed: 0
```

| direction | status |
|---|---|
| TypeScript-recorded session resumed by this port | PASS (above) |
| pig-created session resumed by the TypeScript bridge under pi | PASS (by hand, 2026-10-25; below) |

Reverse direction, 2026-10-25, by hand: a session created by this port under pig 0.5.3+1.4.0.74f46864 (`pig -ne -e <repo> --mode json -p …`, fresh `PIG_HOME`/`PIG_CODING_AGENT_DIR`, sessions enabled; a 6-record version-3 session file) was resumed by the TypeScript bridge under pi 1.4.0 (`pi -ne -e <pi-claude-bridge clone> --session <that file> --model claude-bridge/claude-haiku-4-5 --mode json -p …`, fresh `PI_CODING_AGENT_DIR`, claude 2.1.310). **PASS.** The TypeScript bridge logged `Case 2: first turn with 2 prior messages → session 9fa3dd37, 2 records` and `syncResult: path=rebuild sessionId=9fa3dd37-… priors=2`; the rebuilt Claude Code session file under the project hash starts with a `user` record; the second turn's answer quoted the first turn's content ("I read your first message, which contained "PERIWINKLE-42""); the pi session file grew from 6 to 9 records; neither debug log contains a `prompt-capture:` line. Both directions therefore hold: the TypeScript-era history is rebuilt by this port (forward, `scripts/live/int-cross-resume.sh`) and a pig-written session is rebuilt by the TypeScript bridge (reverse).

## Prompt text *(Task 25)*

`grep -rn 'prompt-capture:'` over every debug log of the 25a-25c work dirs (`gate`: 6 logs, `25b`: 10, `25c`: 6):
no line in any log of the main agent, so every main-agent turn took the exact-key capture path (PiG handed the same system
prompt to `before_agent_start` and `streamSimple`).

Finding (not a regression, recorded for the controller): two `prompt-capture: no match` lines, both in
`subagent-rpiv-codebase-locator-debug.log`, one per Agent run (foreground and background):

```
prompt-capture: no match for 4133-char system prompt. closest known (26567-char) shares its first 0 chars and diverges at offset 0: "<active_agent name=\"codebase-locator\"/>\n\nYou are a pi coding" known keys=1
```

The prompt is the subagent's own session prompt (`<active_agent name="codebase-locator"/>` and the agent file), which
pi-subagents builds for its child session; it never passes the parent agent's `before_agent_start`, so no capture exists
for it. The bridge logged `DIAG: prompt_capture_unresolved` and the test passed. The original TypeScript test does not read
this line, and whether the TypeScript bridge logs the same miss for that child prompt was not checked (pi is not run here).

Spike S3 (the system message as a `sections` map): PiG's context carries the system message with empty `content` and a
`sections` map (and `toolsAdded`), not a plain string. The bridge does not use that map to find the capture: it keys on the
plain `systemPrompt` string of the provider context and on the `systemPromptOptions` it recorded at `before_agent_start`
(whose `sections`, an ordered list built in `extension.go`, feed the capture's inputs). The map in the system message is
only read when the transcript is rebuilt (`convert/transcript.go` replays the patches). From the code and the absence of
any miss above; the `sections` map path has no separate live probe in this task.
