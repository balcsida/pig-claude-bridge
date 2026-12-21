# pig-claude-bridge

A native Go extension for [PiG](https://github.com/Pi-in-Go/PiG) that integrates Claude Code. It is a port of [pi-claude-bridge](https://github.com/elidickinson/pi-claude-bridge) (TypeScript, for Pi) with the same behaviour, and it speaks Claude Code's stdio protocol itself instead of loading the Node Agent SDK. Pi-claude-bridge was originally based on [claude-agent-sdk-pi](https://github.com/prateekmedia/claude-agent-sdk-pi) by Prateek Sunal.

1. **Provider**: use Opus/Sonnet/Haiku as models in PiG, with all tool calls flowing through PiG's tool loop
2. **AskClaude tool**: delegate tasks or questions to Claude Code when using another provider (opt-in, deprecated upstream)

**FYI:** Anthropic [announced and then unannounced](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan) a change to how tools that use the Agent SDK are billed. Claude Code started by this extension currently uses your regular subscription quota, like Claude Code itself.

## Install

```sh
pig install npm:pig-claude-bridge
```

Update it with `pig update npm:pig-claude-bridge`. To follow `main` instead of releases, install `git:github.com/balcsida/pig-claude-bridge`.

Requirements:

- PiG 0.9.5 or newer: the extension builds against PiG's Go SDK at `github.com/Pi-in-Go/PiG/extensions/sdk`, which older releases do not ship under that path.
- Go 1.26 or newer. PiG builds the extension from source the first time it loads it.
- Claude Code 2.1.310 or newer, logged in, as `claude` on `PATH` or at the path in `provider.pathToClaudeCodeExecutable`. An older binary works but shows a one-time notice. Below 2.1.321 a prompt that follows a tool result (after a mid-turn compaction or a restart) goes to Claude Code's stdin, where it gets a stray "No response requested." reply put before it; from 2.1.321 on the bridge has Claude Code resume it from the session file. Last verified against 2.1.353.
- macOS or Linux. Windows is untested (the package is Unix-only; see [docs/compatibility.md](docs/compatibility.md)).

To try it without installing: `pig -e /path/to/pig-claude-bridge`.

## Provider

Use `/model` to select any Claude model in the catalog, e.g. `claude-bridge/claude-opus-5` or `claude-bridge/claude-haiku-4-5`.

Behind the scenes, PiG's tools are bridged to Claude Code but everything works like normal in PiG. Bash commands get Claude Code's 120-second default timeout since PiG's bash has none. PiG's whole system prompt (tools, rules, context files, skills) is forwarded to Claude Code, after Claude Code's own by default, and steering mid-turn reaches Claude at the next tool boundary.

The model list is a static table generated from the Anthropic catalog of `@earendil-works/pi-ai` 1.5.0 (`scripts/dev/gen-catalog.mjs`) and registered when the extension loads; it does not follow later catalog updates. Models Claude Code ships before pi-ai does (currently Fable 5.2 and Mythos 5.2/5.1) are listed by hand in `internal/models/pending.go` until a regenerated catalog carries them. Dated snapshot ids are not shown. See [docs/compatibility.md](docs/compatibility.md) (D5).

**1M context:** Fable 5/5.1/5.2, Mythos 5.1/5.2, Opus 5.5/5/4.8/4.7, and Sonnet 5.5/5 get 1M context. Opus 4.6 gets 1M on Max, Ultra, Team (Standard and Premium seats) and Enterprise plans or with Extra Usage, and Sonnet 4.6 only with Extra Usage ([Claude Code docs](https://code.claude.com/docs/en/model-config#extended-context)): the extension detects the plan by itself (see `provider.plan` in [Configuration](#configuration)); set `provider.longContextExtraUsage` for Extra Usage.

**Fast mode:** `/claude-fast` turns Claude Code's fast mode on or off for the rest of the session (`/claude-fast on`, `/claude-fast off`, or no argument to toggle); set `provider.fastMode` to `true` to start every session with it on. It takes effect from the next turn, on models that have fast mode (Opus 5.5, for example); other models ignore it. On subscription plans fast mode is billed to usage credits, not to the plan's limits, and on Team and Enterprise an Owner has to enable it for the organization first ([Claude Code docs](https://code.claude.com/docs/en/fast-mode)). While it is on, the footer shows `fast` (see [Footer status](#footer-status)).

### Footer status

The bridge keeps one entry in PiG's footer status bar, for example `Claude Max · fast · 5h 6% ↻3h · 7d 76% ↻8h · Fable 99% ↻8h`:

- the plan (`Pro`, `Max`, `Ultra`, `Team`, `Enterprise`), when `provider.plan` is set or the plan was detected; nothing when it is unknown.
- `fast` while fast mode is on; nothing when it is off.
- the plan's usage limits, once Claude Code reports them (see [Plan usage for footers and quota extensions](#plan-usage-for-footers-and-quota-extensions)).

The plan shows from session start, fast mode as soon as `/claude-fast` changes it, and the usage after the first turn.

## AskClaude Tool

**Deprecated upstream:** AskClaude is an opt-in legacy tool. Set `askClaude.enabled` to `true` (see [Configuration](#configuration)) to use it. A PiG subagent extension can recreate similar functionality.

## Configuration

Config file `claude-bridge.json` in PiG's agent directory, `~/.pig/agent` by default (`$PIG_HOME/agent`, or `PIG_CODING_AGENT_DIR`). With `PIG_USE_PI_DIRS=1` PiG shares Pi's tree and this is `~/.pi/agent` (or `PI_CODING_AGENT_DIR`). There is no project config (pi-claude-bridge #198): a cloned repo could otherwise point the bridge at its own Claude Code executable or turn on metered billing. For the same reason Claude Code loads only `~/.claude/settings.json` on the provider path, never a repo's `.claude/settings.json` or `settings.local.json`.

The extension asks PiG for the directory; nothing is hard-coded. A missing or unparseable file counts as empty; with `CLAUDE_BRIDGE_DEBUG` set, a parse failure is written to the debug log. A key with a value of the wrong type is ignored, except `askClaude.allowFullMode` and `askClaude.defaultMode`, which fail closed (full mode denied, mode `none`).

```json
{
  "askClaude": {
    "enabled": true,
    "allowFullMode": true,
    "defaultIsolated": false,
    "description": "Custom tool description override"
  },
  "provider": {
    "plan": "max",
    "fastMode": false,
    "longContextExtraUsage": false,
    "strictMcpConfig": true,
    "pathToClaudeCodeExecutable": "/home/you/.nix-profile/bin/claude"
  }
}
```

`askClaude`:
- `enabled`: register the AskClaude tool (default `false`).
- `name`: override the tool's name (default `"AskClaude"`)
- `label`: override the label (default `"Ask Claude Code"`)
- `description`: override the tool description
- `defaultMode`: `"read"` (default), `"none"`, or `"full"`
- `defaultIsolated`: start each call in a fresh session (default `false`)
- `allowFullMode`: allow `mode: "full"`; set `false` to lock it out
- `appendSkills`: forward PiG's skills block into the system prompt (default `true`)

`provider`:
- `plan`: `"pro"`, `"max"`, `"ultra"`, `"team"` or `"enterprise"`. Every plan except `"pro"` enables Opus 4.6 with 1M context. Unset, the extension asks `claude auth status --json` once at load and uses the subscription it reports; when that fails (no `claude` on `PATH`, not logged in, or an API key login) it falls back to `"pro"`.
- `fastMode` (default `false`): start every session with Claude Code's fast mode on. `/claude-fast` changes it for the current session.
- `longContextExtraUsage`: set to `true` to enable 1M context models even if they cost money through Extra Usage on your plan. It enables Sonnet 4.6 with 1M on every plan and Opus 4.6 with 1M on Pro.
- `forceTwoHundredK`: array of model ids to pin to 200K context (bare id, no `[1m]` suffix). Use if the catalog declares a model at 1M but Claude Code won't serve it on your plan.
- `strictMcpConfig`: block MCP servers from `~/.claude.json` / `.mcp.json` (default `true`). Cloud MCP (Gmail/Drive via claude.ai OAuth) is always blocked.
- `autoMemoryEnabled`: enable Claude Code's auto-memory system (default `false`)
- `systemPromptPreset`: Claude Code's own system prompt goes in front, with PiG's whole prompt appended (default `"claude_code"`). Set to `false` to make PiG's prompt the whole system prompt. Any other value is reported in the debug log and counts as `"claude_code"`.
- `userSettings`: set to `false` to stop Claude Code reading `~/.claude/settings.json` on bridge turns (default `true`). Its hooks, plugins, `env` and `apiKeyHelper` then don't run, so use it with a subscription login, not Bedrock or Vertex. The login itself is unaffected. A project's `.claude/settings*.json` is never loaded either way.
- `disableAllHooks`: stop Claude Code from running the hooks of `~/.claude/settings.json` and of its plugins inside bridge turns (default `false`). Use it when a PiG extension already runs those hooks, or when a hook should not see bridge sessions (a transcript indexer, for example). Managed hooks still run.
- `webTools` (default `false`): give the model Claude Code's own `WebSearch` and `WebFetch`. Claude Code runs the call itself; PiG shows it as a call of a PiG tool of the same name, which the extension registers and which returns Claude Code's result. The call and its result are ordinary messages in PiG's history, so they survive a session the bridge rebuilds from it. Three limits: PiG's tool hooks see the call but cannot stop it, since Claude Code has already started it; a web call that follows a PiG tool call in the same model message stays inside Claude Code and PiG shows only the answer; and on a model of another provider the tools return an error (`WebSearch is only available on claude-bridge models`). No other Claude Code tool can be turned on.
- `pathToClaudeCodeExecutable`: path to the `claude` binary, used instead of the one on `PATH`. A path ending in `.js`, `.mjs` or `.ts` is run through `node`, as the Agent SDK does.

**Notices:** the startup notice, shown at the first bridge turn in the TUI only (it stays pending in RPC, JSON and print mode), points out when `provider.plan` is unset and was not detected, and records `startupNoticeShown` (a date) in the global config. A deprecation notice on first use of AskClaude records its display date as `askClaudeDeprecationShown`. The extension rewrites the global file only to add these keys and leaves every other key as it was; an unparseable global file is left alone.

## Why Go

The extension is a single Go program run by PiG's extension runner. It needs no Node, no Agent SDK and no package install at run time. Measured idle, before the first prompt (`footprint -p`, physical footprint, descendants of the PiG/Pi process):

| side | MiB | processes |
|---|---|---|
| pig 0.5.3 + this extension (pig 26 + runner 6) | **32** | 2 |
| pi 1.4.0 + TypeScript pi-claude-bridge | **205** | 1 |

Neither side spawns Claude Code until the first prompt. Method and commands: [docs/verification.md](docs/verification.md#footprint-task-25).

## Tests

Offline, quota-free:

```sh
cd extensions/pig-claude-bridge && gofmt -l . && go vet ./... && go test -race ./...
```

Live tests spawn real `pig` and Claude Code processes and spend a little quota; run them by hand, never in CI. Claude Code must be logged in (`claude` on `PATH`, the real `~/.claude`, which must be writable: a sandbox that blocks it makes `--resume` fail with `No conversation found with session ID`). Every live run uses a fresh `PIG_HOME`/`PIG_CODING_AGENT_DIR`, so the alternative provider for the AskClaude, image, session-resume and web-tools checks must be exported in your shell, together with that provider's API-key variable:

```sh
export CLAUDE_BRIDGE_TESTING_ALT_PROVIDER=<provider>
export CLAUDE_BRIDGE_TESTING_ALT_MODEL=<model>
export <PROVIDER_API_KEY_VARIABLE>=...
```

Nothing is read from `.env*` files. Without these variables those checks print `SKIP`. Then:

```sh
scripts/live/verify.sh          # quick gate: validate-only, smoke turn, idle footprint
scripts/live/run-all.sh         # everything, with a results table and the deadlock check
cd tests/live && go test -race -tags live -count=1 -v ./...
cd extensions/pig-claude-bridge && go test -race -tags live ./internal/ccproto/   # contract tests
```

Bridge turns run the hooks of your `~/.claude/settings.json` and Claude Code plugins. One that leaves a worker behind (a transcript indexer, say) outlives `pig`, which the scripts and the Go harness report as a leaked process. `CLAUDE_BRIDGE_TEST_NO_USER_HOOKS=1` runs the suite with `provider.disableAllHooks`.

Details, versions and recorded results are in [docs/verification.md](docs/verification.md).

## Debugging

Set `CLAUDE_BRIDGE_DEBUG=1` to enable debug output:

- **Bridge log** at `claude-bridge.log` in PiG's agent directory: provider calls, session sync decisions, tool results, Claude Code stderr. Override the location with `CLAUDE_BRIDGE_DEBUG_PATH`.
- **Per-query Claude Code logs** at `cc-cli-logs/<timestamp>-<tag>-<seq>.log` beside the bridge log (in `dirname(CLAUDE_BRIDGE_DEBUG_PATH)` when that is set): the subprocess's own debug stream; tag is `provider` or `askclaude`.

Both can contain prompt text; see [SECURITY.md](SECURITY.md). When filing a bug about a session-resume failure (e.g. "No conversation found"), the most useful attachments are the `syncResult:` lines from the bridge log plus the matching `cc-cli-logs/` file for the failing query. The `syncResult:` lines are kept in the same format as the TypeScript bridge's.

## Compatibility with other extensions

### Which injection routes reach Claude Code

The bridge forwards PiG's system prompt (after Claude Code's own, unless `provider.systemPromptPreset` is `false`) and its messages whole, as PiG renders them. Any injection route PiG honours therefore reaches Claude Code: `before_agent_start` (`message`, `systemPrompt`, `systemPromptOptions.sections`), `context` and `context_with_system` edits, and `--append-system-prompt` alike. A custom section an extension adds is rendered after PiG's built-in ones.

Anthropic reads some system prompts as a third-party app's and bills them to Extra Usage with plan limits left, or refuses them with "out of extra usage". PiG 0.9.5's default prompt stays on the plan, both as the preset's append and alone (measured, see [docs/verification.md](docs/verification.md)); text an extension or a context file adds can still trip it. The bridge warns once when a request is billed to Extra Usage with no plan limit reached, and says so in an "out of extra usage" error that no plan limit preceded.

### Extensions that add a message to every request

An extension can add a message from its `context` hook on every request without saving it to PiG's history (a todo list, for example). Claude Code keeps each copy and puts its cache marker on it, but the next request no longer has that copy, so nothing cached after the system prompt can be reused: every request rewrites the whole prompt cache. The bridge warns after three such requests in a row and quotes the message. To fix it, disable the extension, or have it save the message to the session when its content changes.

### Hooks written for Claude Code

`~/.claude/settings.json` hooks, and those of Claude Code plugins, fire inside bridge turns, so a hook injecting Claude-specific guidance duplicates what PiG's extensions already provide. Set `provider.disableAllHooks` to turn them off in bridge turns, or `provider.userSettings` to `false` to skip that file altogether. A project's `.claude/settings.json` and `.claude/settings.local.json` are never loaded. The bridge also sets `PI_CODING_AGENT=true` for the Claude Code child; a hook can skip itself on that:

```sh
[ -n "$PI_CODING_AGENT" ] && exit 0
```

Hooks do not fire on isolated summary queries (compaction, branch summaries): those load `~/.claude/settings.json` for what authenticates a request (`env`, `apiKeyHelper`) and run in Claude Code's safe mode, without your skills, plugins, hooks or slash commands.

### Compaction and branch summaries

PiG runs compaction and branch summaries natively. The bridge routes their `cacheRetention: "none"` calls to isolated Claude Code queries, leaving the live session untouched until PiG completes the history rewrite.

### Plan usage for footers and quota extensions

Claude Code sends a `rate_limit_event` when a usage window changes. The TypeScript bridge passes it to Pi's `after_provider_response` event as `anthropic-ratelimit-unified-*` headers. PiG's host does not emit that event, so this port writes the headers to the debug log only; the user-visible rate-limit notices stay. The bridge also shows the plan's limits in PiG's footer status bar, after the plan and fast mode (see [Footer status](#footer-status)), for example `Claude Max · 5h 6% ↻3h · 7d 76% ↻8h · Fable 99% ↻8h · reset available`. On each event it asks Claude Code for its `/usage` rows (`get_usage`), which name per-model limits; when that fails it shows the event's own windows. This is difference D1 in [docs/compatibility.md](docs/compatibility.md).

## Known issues

**Session sync.** The bridge compares PiG's history with what Claude Code's session file covers, message by message. An unchanged history resumes the session; a rewind, edit, abort, failed turn or restart forks or trims it at the last point both agree and imports only what follows; a full import happens only when the model, the system prompt or the working directory changed. The pointer from a PiG session to its Claude Code session lives under `<agent dir>/claude-bridge/sessions/` (user-only files), so a restart or `/reload` forks the earlier session instead of re-sending the conversation, and a `/fork` or clone continues from its parent's. Each import or trim still costs that turn a prompt-cache miss for what it rewrote.

**Files Claude Code edits are not carried across an import.** The edit itself survives in the history as a tool call and result; what is lost is the post-edit file snapshot. `@file` expansions and tool results Claude Code saved to a file *are* carried.

**A system prompt change takes a full import.** The prompt PiG renders is part of what a Claude Code session is started with. When it changes between turns (an edited AGENTS.md, a changed tool set, another `systemPromptPreset`), the next turn imports PiG's history into a new session, which costs that turn its prompt cache. A query parked at a tool call keeps the prompt it started with until the turn ends.

**Faster 5-hour quota burn (anthropics/claude-code#97074).** Traffic tagged as coming from the Agent SDK reportedly drains the 5-hour quota about twice as fast per token as interactive Claude Code. The bridge tags its Claude Code children as the SDK does (`CLAUDE_CODE_ENTRYPOINT=sdk-ts`) unless that variable is already set in PiG's environment. Not measured for this port.

**Claude Code's feature flags and experiments are off.** The bridge starts Claude Code with `CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1` (and `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, which implies it), so the GrowthBook flags and A/B experiments Claude Code evaluates at startup (`tengu_*`, cached in `~/.claude.json`) all take their built-in defaults in bridge sessions. That keeps a client-side experiment (a prompt or tool tweak, a limit, a feature toggle) from changing a session unannounced; a change made on the server side of a model is outside what any client can switch off.

**Exported Anthropic environment variables override the Claude Code child (pi-claude-bridge issue #107).** An exported `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY`, or `ANTHROPIC_AUTH_TOKEN` redirects Claude Code to that gateway and every turn fails with its auth error. Unset them for the PiG process.

## More

- [docs/compatibility.md](docs/compatibility.md): pins, and every difference from the TypeScript bridge with its reason
- [docs/verification.md](docs/verification.md): contract tests, live integration results, footprint, cross-resume
- [UPSTREAM.md](UPSTREAM.md): which TypeScript source each Go file ports, and how to bump the pins
- [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), [SECURITY.md](SECURITY.md), [CHANGELOG.md](CHANGELOG.md)

MIT licensed, see [LICENSE](LICENSE).
