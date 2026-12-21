# Upstream provenance

This extension is a Go port of [pi-claude-bridge](https://github.com/elidickinson/pi-claude-bridge) (TypeScript, MIT). Nothing from the upstream source tree is vendored; the Go code was written against it. Where this port differs on purpose, [docs/compatibility.md](docs/compatibility.md) says so.

## Pins

| what | pin |
|---|---|
| pi-claude-bridge | `f4358a3` (0.13.3 plus the unreleased commits after it). The AskClaude package split and `src/cache-trace.ts` are not ported (docs/compatibility.md D8, D9), nor is what "Caught up to f4358a3" there lists; `src/index.ts` line ranges below are those of 6aa276a, where the code moved they name the function instead |
| cc-session-io | 0.4.1 (MIT), the subset the bridge imports |
| `@anthropic-ai/claude-agent-sdk` | 0.3.310 (Claude Code 2.1.310). The protocol client was written from the SDK's public type definitions and live probes ([protocol reference](docs/reference/agent-sdk-protocol-0.3.310.md)); the SDK itself is not vendored or depended on |
| Claude Code | 2.1.310 (`ccproto.MinVersion`); 2.1.321 for the inline prompt resume (`ccproto.InlineResumeVersion`), below which the prompt goes to stdin |
| PiG SDK | `github.com/Pi-in-Go/PiG/extensions/sdk` v0.9.5 (PiG 0.9.5; the module moved from `github.com/MichaelKinsy/PiG/extensions/sdk`, where it ends at v0.9.0); the [signatures](docs/reference/pig-sdk-signatures-v0.5.3.md) recorded at v0.5.3 still match every symbol the bridge uses |
| `@modelcontextprotocol/sdk` | 1.29.0, only as the reference for the JSON-RPC responses the in-process MCP server must produce |
| `@earendil-works/pi-ai` | 1.5.0, source of the generated model catalog |
| `golang.org/x/text` | v0.43.0, for NFC normalisation of project paths |

## File map

Paths are relative to `extensions/pig-claude-bridge/`. TypeScript paths are `src/` files of pi-claude-bridge at `6aa276a`; line ranges are indicative. "cc-session-io" means the files of the 0.4.0 package (`dist/chunk-7JUXR4CP.js`, `dist/index.d.ts`).

| Go file | source | note |
|---|---|---|
| `extension.go` | `index.ts` 2463-2660 (activation, handlers, registration) | PiG SDK wiring, host adapter (`sdkHost`), provider registration in the factory |
| `internal/askclaude/schema.go` | `askclaude-schema.ts` | AskClaude parameters, modes and defaults |
| `internal/askclaude/tool.go` | `index.ts` 2662-2780 and the AskClaude call handler near 1750 | tool definition, remembered/isolated sessions, notices |
| `internal/askclaude/ui.go` | `askclaude-ui.ts` | action summary and tool-name mapping, rendered as lines (D6) |
| `internal/bridge/askclaude.go` | `index.ts` `promptAndWait` (2263) | AskClaude query path |
| `internal/bridge/consume.go` | `index.ts` 1028-1100, 1486-1790 (`consumeQuery`, steering, tool-result delivery, abort, discard; 0.11.0 `discardRewrittenQuery`, `dropParkedQuery`, `deliverToolResults`) | goroutines and channels instead of the event loop (D3) |
| `internal/bridge/recording.go` | `session-sync.ts` (`Recording`, `compareHistory`, `importHistory`, `LiveRecording`), `session-transcript.ts` (`resolveRecordingCut`, `recordedToolResults`) | mutex-guarded |
| `internal/bridge/recordtap.go` | 0.11.0 `index.ts` `tapRecording`, `incorporate`, `recordAssistantEmission`, `completeAssistantRecording` | |
| `internal/bridge/sessionstore.go` | `session-store.ts` | `""` stands for a null uuid in memory; the file keeps JSON null |
| `internal/bridge/debug.go` | `index.ts` 36-150 (`debug`, `makeCliDebugOptions`, `diagDump`) | |
| `internal/bridge/hooks.go` | `index.ts` 2463-2660 (event handlers) | `session_start`, `before_agent_start`, `agent_start`, `turn_start`, compaction/tree, shutdown |
| `internal/bridge/host.go` | new (Go-only) | `Host` interface and `Deps`, so the PiG SDK stays confined to `extension.go` and the bridge is testable with a fake host |
| `internal/bridge/isolated.go` | `index.ts` 495-600 (`extractIsolatedSummaryPrompt`, `isolatedStreamFn`, `runIsolatedSummary`) | |
| `internal/bridge/notices.go` | `index.ts` 914-1018 (`showStartupNoticeOnce`, `reportLeaks`), 1138-1146 (`effortForReasoning`) | |
| `internal/bridge/prompt.go` | `index.ts` 421-478 (`extractUserPrompt`, `extractUserPromptBlocks`), 1632-1637 (`steerBlocks`) | |
| `internal/bridge/provider.go` | `index.ts` 1788-2262 (`streamClaudeAgentSdk`) | |
| `internal/bridge/query.go` | `query-state.ts`, `prompt-stream.ts`, `index.ts` 480-494 (`newAssistantOutput`) | |
| `internal/bridge/ratelimit.go` | `rate-limit.ts`, `index.ts` 510-550 | headers go to the debug log only (D1) |
| `internal/bridge/sessioncwd.go` | `session-cwd.ts` | most-recent-pending summary slot (D7) |
| `internal/bridge/state.go` | 0.11.0 `index.ts` "Session persistence" (`sessionStateFor`, `inheritSessionState`, `setSessionStateFor`, `markRebuildForSession`, `armStaleContexts`, `waitForSessionWriter`) | `sponsorMarkRebuildForSession` not ported (D4) |
| `internal/bridge/stream.go` | `index.ts` 1101-1216, 1215-1485 (`processStreamEvent`, `processAssistantMessage`, finalisation) | |
| `internal/bridge/sync.go` | 0.11.0 `index.ts` `syncSharedSession`, `turnStart`, `verifyWrittenSession`, `safeRealpath`, `debugSessionPaths` | `importForAskClaude` is the port's (D8) |
| `internal/bridge/toolargs.go` | `index.ts` 914-1018 (`piToolNameFor`, `mapToolArgs`) | |
| `internal/bridge/usage.go` | `usage.ts`, `index.ts` `recordUsage` | |
| `internal/ccproto/args.go` | `cc-child.ts` (`CC_CHILD_ENV`, `PARENT_SESSION_VARS`, `SESSION_STORAGE_VARS`, `ccChildEnv`), `index.ts` query options; the SDK's argv builder (`sdk.mjs`) | argv pinned by `testdata/sdk-argv-snapshot.json`; `CLAUDE_CODE_DISABLE_FEATURE_FLAGS` is the port's |
| `internal/ccsession/transcript.go` | `session-transcript.ts` (`readTranscript`, `findBoundary`, `resolveCut`, `savePrefixSession`, the tool-result index of `recordedToolResults`) | |
| `internal/digest/digest.go` | `message-digests.ts` | pinned by `tests/fixtures/message-digests.json` (`scripts/dev/gen-digests.mjs`) |
| `internal/ccproto/control.go` | the SDK's control protocol (`sdk.mjs`), reference sections 2 to 4 | requests, responses, inbound `mcp_message`, interrupt |
| `internal/ccproto/exec.go` | `index.ts` executable options; the SDK's executable handling | `claude` from `PATH` and version check (D2) |
| `internal/ccproto/messages.go` | the SDK's `SDKUserMessage` type, reference section 4 | |
| `internal/ccproto/testdata/fakeclaude/main.go` | new (Go-only) | a fake `claude` the transport tests spawn; not part of the extension binary |
| `internal/ccproto/transport.go` | the SDK's transport (`sdk.mjs`), reference sections 1.4 and 2 | spawn, NDJSON reader/writer, exit handling, close |
| `internal/ccsession/paths.go` | cc-session-io `chunk-7JUXR4CP.js` 32-56 | project path normalisation and hashing |
| `internal/ccsession/records.go` | cc-session-io `index.d.ts`, `chunk-7JUXR4CP.js` 262-281 (base fields) | struct order is the key order cc-session-io writes |
| `internal/ccsession/repair.go` | cc-session-io `repairWithOrigin` (`chunk-7JUXR4CP.js` 62-121) | |
| `internal/ccsession/session.go` | cc-session-io session create/open/save/delete and `importMessages` | |
| `internal/ccsession/verify.go` | `session-verify.ts` | |
| `internal/config/config.go` | `config.ts` | |
| `internal/config/logpaths.go` | `log-paths.ts` | |
| `internal/convert/attachments.go` | `attachments.ts` | |
| `internal/convert/convert.go` | `convert.ts` | golden-tested against `scripts/dev/golden-conversion.mjs` |
| `internal/convert/skills.go` | `skills.ts`; `formatSkillsForPrompt` of `@earendil-works/pi-coding-agent` for the block text | the block is only AskClaude's now (pi-claude-bridge #262) |
| `internal/convert/toolresults.go` | `extract-tool-results.ts` | |
| `internal/convert/transcript.go` | `transcript.ts` | |
| `internal/mcptools/schema.go` | `mcp-server.ts` (root-schema flattening) | |
| `internal/mcptools/server.go` | `mcp-server.ts`; `@modelcontextprotocol/sdk` 1.29.0 for response shapes | |
| `internal/models/catalog_gen.go` | new (Go-only), generated by `scripts/dev/gen-catalog.mjs` from `@earendil-works/pi-ai` 1.5.0 | static catalog (D5); do not edit |
| `internal/models/models.go` | `models.ts` | |
| `internal/bridge/droppedturn.go` | `index.ts` `noticeDroppedTurn` (#246) | |
| `internal/bridge/partialjson.go` | new (Go-only) | stands in for pi-ai's `ToolCallArgumentsStream` (#294): re-parses the argument text instead of parsing it incrementally |
| `internal/models/pending.go` | new (Go-only) | models Claude Code ships before pi-ai's catalog does (Fable 5.2, Mythos 5.2/5.1); an entry leaves when a regenerated catalog carries it |

## Bump procedure

For a new Claude Code / Agent SDK, pi-claude-bridge commit or cc-session-io version:

1. Install the new SDK into a temp directory (not into this repo) and diff its `sdk.d.ts`, the argv builder window and the set of control subtypes against the [protocol reference](docs/reference/agent-sdk-protocol-0.3.310.md). Update the reference where the wire changed.
2. Re-record the argv and `initialize` snapshot: `scripts/dev/record-sdk-argv.mjs` (writes `internal/ccproto/testdata/sdk-argv-snapshot.json`).
3. Regenerate the conversion golden: `scripts/dev/golden-conversion.mjs` (writes `internal/convert/testdata/golden-pi-history-310.jsonl`; needs the pi-claude-bridge clone with `node_modules`).
4. Regenerate the model catalog: `scripts/dev/gen-catalog.mjs` (rewrites `internal/models/catalog_gen.go`).
5. Run the offline suite: `cd extensions/pig-claude-bridge && gofmt -l . && go vet ./... && go test -race ./...`.
6. Run the contract tests against the new `claude` by hand (they spend quota): `go test -race -tags live ./internal/ccproto/` (see [docs/verification.md](docs/verification.md)). A failure names the broken assumption; fix the port, not the test, unless the new behaviour is the intended one.
7. Update the pins here, in [docs/compatibility.md](docs/compatibility.md), `ccproto.MinVersion`, the versions in [docs/verification.md](docs/verification.md), and add a [CHANGELOG.md](CHANGELOG.md) entry.

For a pi-claude-bridge commit, also diff `src/` between the pinned commit and the new one and port the changes file by file using the map above.
