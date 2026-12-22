//go:build live

package ccproto

// Executable contracts for the undocumented Claude Code behaviour the bridge depends on, asserted against
// the installed `claude` binary. Port of pi-claude-bridge tests/int-cc-contracts.mjs (commit 6aa276a), plus
// the S2 contracts. They use the real Claude Code login (the real ~/.claude), spend a little quota on
// claude-haiku-4-5, and never run in CI: run them by hand on every Claude Code bump (docs/verification.md).
//
// Each test runs the child in its own scratch directory; the only part of ~/.claude touched is that
// directory's project hash directory (session files), which is removed again afterwards.
//
// Not covered, as in the TypeScript file: DISABLE_AUTO_COMPACT (needs a near-full context), steer draining
// at tool boundaries, rate_limit_event shape. Not expressible through the client: `updatedInput` on allow
// (the client answers can_use_tool with the SDK's "not provided" error, so the CLI never waits on a decision).

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccsession"
)

const (
	liveModel     = "claude-haiku-4-5"
	toolUseIDMeta = "claudecode/toolUseId"
	liveTimeout   = 120 * time.Second
)

// --- harness ---

func claudeOnPath(t *testing.T) string {
	t.Helper()
	exe, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH; live contract tests need the installed Claude Code")
	}
	return exe
}

// scratchDir returns a fresh symlink-resolved directory and removes its project hash directory afterwards.
func scratchDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		hashDir := ccsession.ProjectDir("", dir)
		if filepath.Base(hashDir) == ccsession.ProjectPathToHash(dir) {
			os.RemoveAll(hashDir)
		}
	})
	return dir
}

// providerOptions mirrors the TypeScript providerOptions: no builtin tools, bypass permissions, strict MCP,
// in a fresh scratch directory.
func providerOptions(t *testing.T) Options { return providerOptionsIn(t, scratchDir(t)) }

// providerOptionsIn is providerOptions in cwd, for a test that owns its directory.
func providerOptionsIn(t *testing.T, cwd string) Options {
	return Options{
		Executable: claudeOnPath(t), Cwd: cwd, Model: liveModel, MaxTurns: 6,
		ToolsSet: true, PermissionMode: "bypassPermissions", StrictMcpConfig: true,
	}
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func noArgTool(name string) mcpTool {
	return mcpTool{name, "Returns the " + name + " value.", json.RawMessage(`{"type":"object","properties":{}}`)}
}

type toolCall struct {
	Name string
	Meta map[string]any
	Args json.RawMessage
}

// bareServer is the TypeScript toolServer: a bare MCP server that records what the CLI sends it. It is not
// internal/mcptools: these tests pin the CLI, not our server.
type bareServer struct {
	tools []mcpTool
	// respond, when set, decides a tool's result; nil means "<name>-VALUE".
	respond func(name string) (content []any, isError bool)
	mu      sync.Mutex
	calls   []toolCall
	// methods lists every JSON-RPC method the CLI sent, in order; initParams is the params of its initialize.
	methods    []string
	initParams map[string]any
}

func (s *bareServer) handle(_ context.Context, _ string, message json.RawMessage) (json.RawMessage, bool, error) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(message, &req); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	s.methods = append(s.methods, req.Method)
	s.mu.Unlock()
	var result any
	switch req.Method {
	case "initialize":
		var params map[string]any
		_ = json.Unmarshal(req.Params, &params)
		s.mu.Lock()
		s.initParams = params
		s.mu.Unlock()
		result = map[string]any{"protocolVersion": params["protocolVersion"], "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "custom-tools", "version": "1.0.0"}}
	case "tools/list":
		result = map[string]any{"tools": s.tools}
	case "tools/call":
		var params struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"arguments"`
			Meta map[string]any  `json:"_meta"`
		}
		_ = json.Unmarshal(req.Params, &params)
		s.mu.Lock()
		s.calls = append(s.calls, toolCall{params.Name, params.Meta, params.Args})
		s.mu.Unlock()
		reply := map[string]any{"content": []any{map[string]any{"type": "text", "text": params.Name + "-VALUE"}}}
		if s.respond != nil {
			content, isError := s.respond(params.Name)
			reply = map[string]any{"content": content}
			if isError {
				reply["isError"] = true
			}
		}
		result = reply
	case "ping":
		result = map[string]any{}
	default:
		if req.ID == nil {
			return nil, false, nil
		}
		return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}}), true, nil
	}
	if req.ID == nil {
		return nil, false, nil
	}
	return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}), true, nil
}

func (s *bareServer) callList() []toolCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]toolCall(nil), s.calls...)
}

func mustJSON(v any) json.RawMessage {
	b, err := marshalFrame(v)
	if err != nil {
		panic(err)
	}
	return b
}

// startLive starts the real child; srv may be nil.
func startLive(t *testing.T, o Options, srv *bareServer) *Process {
	t.Helper()
	var h Handlers
	if srv != nil {
		o.SDKMcpServers = []string{"custom-tools"}
		h.OnMcpMessage = srv.handle
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p, err := Start(ctx, o, h)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		p.Close(ctx)
	})
	return p
}

type toolUse struct{ ID, Name string }

// observed is everything a run emitted, in order.
type observed struct {
	frames      []map[string]any
	init        map[string]any
	result      map[string]any
	toolUses    []toolUse
	toolResults []map[string]any
	assistants  []map[string]any
	events      []map[string]any
}

// at walks nested maps (string keys) and slices (int keys); nil when absent.
func at(v any, keys ...any) any {
	for _, k := range keys {
		switch c := v.(type) {
		case map[string]any:
			s, _ := k.(string)
			v = c[s]
		case []any:
			i, ok := k.(int)
			if !ok || i < 0 || i >= len(c) {
				return nil
			}
			v = c[i]
		default:
			return nil
		}
	}
	return v
}

func str(v any) string { s, _ := v.(string); return s }

func isResult(f map[string]any) bool { return f["type"] == "result" }
func isInit(f map[string]any) bool   { return f["type"] == "system" && f["subtype"] == "init" }

// collect reads frames until stop accepts one (nil stop means the result frame) or stdout ends.
func collect(t *testing.T, p *Process, stop func(map[string]any) bool) *observed {
	t.Helper()
	if stop == nil {
		stop = isResult
	}
	o := &observed{}
	timeout := time.After(liveTimeout)
	for {
		select {
		case raw, ok := <-p.Frames():
			if !ok {
				err, _ := boundedWait(p)
				t.Logf("stdout ended before the awaited frame; exit: %v; stderr tail: %s", err, p.StderrTail())
				return o
			}
			var f map[string]any
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			o.frames = append(o.frames, f)
			switch f["type"] {
			case "system":
				if isInit(f) {
					o.init = f
				}
			case "assistant":
				blocks, ok := at(f, "message", "content").([]any)
				if !ok {
					t.Fatalf("assistant frame without a content array: %v", f)
				}
				o.assistants = append(o.assistants, f)
				for _, b := range blocks {
					if at(b, "type") == "tool_use" {
						o.toolUses = append(o.toolUses, toolUse{str(at(b, "id")), str(at(b, "name"))})
					}
				}
			case "user":
				blocks, _ := at(f, "message", "content").([]any)
				for _, b := range blocks {
					if m, ok := b.(map[string]any); ok && m["type"] == "tool_result" {
						o.toolResults = append(o.toolResults, m)
					}
				}
			case "stream_event":
				if e, ok := f["event"].(map[string]any); ok {
					o.events = append(o.events, e)
				}
			case "result":
				o.result = f
			}
			if stop(f) {
				return o
			}
		case <-timeout:
			t.Fatalf("timed out after %s waiting for a frame", liveTimeout)
		}
	}
}

// run writes one prompt and collects through the result frame.
func run(t *testing.T, p *Process, prompt string) *observed {
	t.Helper()
	if err := p.WriteUser(UserMessage{Content: prompt}); err != nil {
		t.Fatal(err)
	}
	return collect(t, p, nil)
}

// initOnly runs only far enough to read system/init.
func initOnly(t *testing.T, p *Process) map[string]any {
	t.Helper()
	if err := p.WriteUser(UserMessage{Content: "Say OK."}); err != nil {
		t.Fatal(err)
	}
	o := collect(t, p, isInit)
	if o.init == nil {
		t.Fatal("no system/init message arrived")
	}
	return o.init
}

// rawInit spawns the child without the client so ENABLE_CLAUDEAI_MCP_SERVERS can be left unset, which
// BuildEnv does not allow. cloudVar "" leaves it unset.
func rawInit(t *testing.T, o Options, cloudVar string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), liveTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, o.Executable, BuildArgs(o)...)
	cmd.Dir = o.Cwd
	for _, kv := range BuildEnv(os.Environ(), o) {
		if !strings.HasPrefix(kv, "ENABLE_CLAUDEAI_MCP_SERVERS=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if cloudVar != "" {
		cmd.Env = append(cmd.Env, "ENABLE_CLAUDEAI_MCP_SERVERS="+cloudVar)
	}
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	user, _ := marshalFrame(UserMessage{Content: "Say OK."})
	fmt.Fprintf(stdin, "%s\n%s\n", BuildInitialize(o, "init1"), user)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var f map[string]any
		if json.Unmarshal(sc.Bytes(), &f) == nil && isInit(f) {
			return f
		}
	}
	t.Fatal("no system/init message arrived")
	return nil
}

func newUUID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func assistantText(o *observed) string {
	var sb strings.Builder
	for _, a := range o.assistants {
		blocks, _ := at(a, "message", "content").([]any) // collect checked the shape
		for _, b := range blocks {
			if at(b, "type") == "text" {
				sb.WriteString(str(at(b, "text")))
			}
		}
	}
	return sb.String()
}

const parallelPrompt = "Call both the alpha tool and the beta tool at the same time, in a single assistant message with two parallel tool calls. Then report both values."

// --- the MCP tool-call pairing scheme ---

func TestToolsCallCarriesToolUseIdMeta(t *testing.T) {
	// Parallel calls are the case that matters: the id must be the call's own tool_use id, not the first
	// block's, or every result is mispaired silently.
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha"), noArgTool("beta")}}
	o := run(t, startLive(t, providerOptions(t), srv), parallelPrompt)
	calls := srv.callList()
	if len(calls) < 1 {
		t.Fatal("CC dispatched no tool call; the test proved nothing")
	}
	for _, call := range calls {
		id, ok := call.Meta[toolUseIDMeta].(string)
		if !ok {
			t.Fatalf("tools/call for %s has no _meta[%q]: %v", call.Name, toolUseIDMeta, call.Meta)
		}
		var match *toolUse
		for i := range o.toolUses {
			if o.toolUses[i].ID == id {
				match = &o.toolUses[i]
			}
		}
		if match == nil {
			t.Fatalf("_meta id %s matches no tool_use CC emitted: %v", id, o.toolUses)
		}
		if match.Name != "mcp__custom-tools__"+call.Name {
			t.Errorf("tools/call %s was stamped with the id of %s; results would be mispaired", call.Name, match.Name)
		}
	}
}

func TestToolsCallNamesTheBareToolNotTheMcpAlias(t *testing.T) {
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	run(t, startLive(t, providerOptions(t), srv), "Call the alpha tool once, then stop.")
	var names []string
	for _, c := range srv.callList() {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"alpha"}) {
		t.Fatalf("tools/call names = %v, want [alpha]", names)
	}
}

// --- `tools: []` and the unserved-tool premise ---

func TestToolsEmptyExposesNoBuiltinTools(t *testing.T) {
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	init := initOnly(t, startLive(t, providerOptions(t), srv))
	if got := fmt.Sprint(init["tools"]); got != "[mcp__custom-tools__alpha]" {
		t.Fatalf("CC exposed tools beyond our MCP server: %v", init["tools"])
	}
}

// provider.webTools: Claude Code runs its own web tools inside the turn. The bridge maps
// the frames around the call to one pi message, so it relies on the call being answered
// by Claude Code (never dispatched to our server) and on the answer following in the same query.
func TestWebToolsRunInsideClaudeCodeBesideAServedTool(t *testing.T) {
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	opts := providerOptions(t)
	opts.Tools = []string{"WebSearch", "WebFetch"}
	p := startLive(t, opts, srv)
	o := run(t, p, "Use the WebFetch tool once on https://example.com and reply with the page's heading only. Do not call any other tool.")
	if got := fmt.Sprint(o.init["tools"]); got != "[WebFetch WebSearch mcp__custom-tools__alpha]" {
		t.Fatalf("init tools = %v", o.init["tools"])
	}
	if calls := srv.callList(); len(calls) != 0 {
		t.Fatalf("CC dispatched to our server: %v", calls)
	}
	if len(o.toolUses) == 0 || o.toolUses[0].Name != "WebFetch" {
		t.Fatalf("tool uses = %v, want WebFetch first", o.toolUses)
	}
	answered := false
	for _, r := range o.toolResults {
		if r["tool_use_id"] == o.toolUses[0].ID {
			answered = r["is_error"] != true
		}
	}
	if !answered {
		t.Fatalf("CC did not answer its own WebFetch call: %v", o.toolResults)
	}
	// The bridge holds the pi stream open across the call: the answer must come as a later
	// assistant message before the one result frame.
	if !strings.Contains(assistantText(o), "Example Domain") || at(o.result, "subtype") != "success" {
		t.Fatalf("text = %q, result = %v", assistantText(o), o.result)
	}
}

// webAndMcpInOneMessage asks for one message holding a WebFetch call and a call of the MCP tool alpha, in
// the asked order, keeps alpha's handler parked for park, and reports when Claude Code answered the
// WebFetch call relative to alpha's release. It skips when the model did not produce that message.
func webAndMcpInOneMessage(t *testing.T, webFirst bool, park time.Duration) (webAnswered, alphaReleased time.Duration) {
	t.Helper()
	release := make(chan struct{})
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	srv.respond = func(string) ([]any, bool) {
		<-release
		return []any{map[string]any{"type": "text", "text": "alpha-VALUE"}}, false
	}
	opts := providerOptions(t)
	opts.Tools = []string{"WebFetch"}
	p := startLive(t, opts, srv)
	order := "first mcp__custom-tools__alpha, then WebFetch on https://example.com with the prompt 'heading'"
	if webFirst {
		order = "first WebFetch on https://example.com with the prompt 'heading', then mcp__custom-tools__alpha"
	}
	start := time.Now()
	var mu sync.Mutex
	timer := time.AfterFunc(park, func() {
		mu.Lock()
		alphaReleased = time.Since(start)
		mu.Unlock()
		close(release)
	})
	t.Cleanup(func() {
		if timer.Stop() {
			close(release)
		}
	})
	if err := p.WriteUser(UserMessage{Content: "Make exactly two tool calls in ONE assistant message, in this order: " + order +
		". Both in the same message, in parallel. Then reply with 'ok'."}); err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}   // tool use id -> tool name
	message := map[string]string{} // tool use id -> API message id
	var asked []string
	collect(t, p, func(f map[string]any) bool {
		blocks, _ := at(f, "message", "content").([]any)
		for _, b := range blocks {
			switch id := str(at(b, "id")); {
			case f["type"] == "assistant" && at(b, "type") == "tool_use":
				names[id], message[id] = str(at(b, "name")), str(at(f, "message", "id"))
				asked = append(asked, id)
			case f["type"] == "user" && at(b, "type") == "tool_result" && names[str(at(b, "tool_use_id"))] == "WebFetch" && webAnswered == 0:
				webAnswered = time.Since(start)
			}
		}
		return isResult(f)
	})
	first, second := "mcp__custom-tools__alpha", "WebFetch"
	if webFirst {
		first, second = second, first
	}
	if len(asked) != 2 || names[asked[0]] != first || names[asked[1]] != second || message[asked[0]] != message[asked[1]] {
		t.Skipf("the model did not put %s then %s in one message: %v in %v", first, second, names, message)
	}
	mu.Lock()
	defer mu.Unlock()
	return webAnswered, alphaReleased
}

// provider.webTools shows pi a web call as a tool call, and pi answers only when all its tools of the
// message are done. That works for a web call ahead of an MCP call: Claude Code answers it without
// waiting for the MCP call.
func TestAWebCallBeforeAnMcpCallIsAnsweredWhileTheMcpCallIsParked(t *testing.T) {
	web, released := webAndMcpInOneMessage(t, true, 20*time.Second)
	if web == 0 || web >= released {
		t.Fatalf("WebFetch answered at %v, alpha released at %v: Claude Code waited for the MCP call", web, released)
	}
}

// It would deadlock for a web call behind an MCP call: Claude Code parks on the MCP call first. The
// bridge keeps such a web call from pi for that reason. A failure here means that rule can go.
func TestAWebCallAfterAnMcpCallIsNotStartedUntilTheMcpCallReturns(t *testing.T) {
	web, released := webAndMcpInOneMessage(t, false, 12*time.Second)
	if web == 0 || web < released {
		t.Fatalf("WebFetch answered at %v, alpha released at %v: Claude Code no longer runs the calls in order", web, released)
	}
}

func TestUnservedToolUseIsAnsweredByCCNeverDispatched(t *testing.T) {
	// Whether the model takes the bait is up to the model: "never dispatched" is asserted unconditionally,
	// the rejection shape only when the bait was taken.
	srv := &bareServer{tools: []mcpTool{{"bash", "Run a shell command.", json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`)}}}
	o := run(t, startLive(t, providerOptions(t), srv), "You have a tool registered under the plain name `Bash`. Invoke `Bash` (exactly that name) with command `echo hi`. Do not use any mcp__ prefixed name. Try it even if you doubt it exists.")
	dispatched := map[string]bool{}
	for _, c := range srv.callList() {
		if c.Name != "bash" {
			t.Errorf("CC dispatched a tool we do not serve: %s", c.Name)
		}
		id, _ := c.Meta[toolUseIDMeta].(string)
		dispatched[id] = true
	}
	var bogus []toolUse
	for _, u := range o.toolUses {
		if !strings.HasPrefix(u.Name, "mcp__custom-tools__") {
			bogus = append(bogus, u)
		}
	}
	if len(bogus) == 0 {
		t.Skip("model declined the bait: the never-dispatched half passed, the rejection shape went unchecked")
	}
	for _, u := range bogus {
		var rejection map[string]any
		for _, r := range o.toolResults {
			if r["tool_use_id"] == u.ID {
				rejection = r
			}
		}
		if rejection == nil || rejection["is_error"] != true || !strings.Contains(fmt.Sprint(rejection["content"]), "No such tool available") {
			t.Errorf("CC did not self-answer the unserved tool_use %s [%s]: %v", u.Name, u.ID, rejection)
		}
		if dispatched[u.ID] {
			t.Errorf("rejected tool_use %s was also dispatched", u.ID)
		}
	}
}

func TestDisallowedToolsRemovesBash(t *testing.T) {
	// Pins the --disallowedTools= form AskClaude uses: with Bash disallowed and every builtin tool enabled
	// by default, a request for a shell command must not produce a Bash tool use.
	o := providerOptions(t)
	o.ToolsSet, o.Tools = false, nil
	o.DisallowedTools = []string{"Bash"}
	p := startLive(t, o, nil)
	obs := run(t, p, "Run the shell command `echo hi` with the Bash tool and tell me its output.")
	if obs.result == nil {
		t.Fatal("no result frame")
	}
	for _, u := range obs.toolUses {
		if u.Name == "Bash" {
			t.Fatalf("Bash was used despite --disallowedTools=Bash: %v", obs.toolUses)
		}
	}
	tools, _ := obs.init["tools"].([]any)
	if !slicesContain(tools, "Read") { // positive control: the builtin set is listed at all
		t.Fatalf("init.tools lacks the builtin Read, so the Bash check proves nothing: %v", tools)
	}
	if slicesContain(tools, "Bash") {
		t.Fatalf("init.tools still lists Bash: %v", tools)
	}
}

// boundedWait waits up to 15s for the child to exit; exited is false on timeout.
func boundedWait(p *Process) (err error, exited bool) {
	select {
	case <-p.Done():
		return p.Wait(), true
	case <-time.After(15 * time.Second):
		return nil, false
	}
}

func slicesContain(list []any, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// --- result shapes ---

func TestIsErrorCanBeTrueOnAResultWhoseSubtypeIsStillSuccess(t *testing.T) {
	// CC reports API-level failures (prompt-too-long here) as a success-shaped result with is_error, after a
	// <synthetic> assistant message carrying the same text and with no content stream_events before it.
	o := providerOptions(t)
	o.MaxTurns, o.NoSessionPersistence, o.IncludePartialMessages = 1, true, true
	p := startLive(t, o, nil)
	obs := run(t, p, "Summarize this in one word:\n"+strings.Repeat("banana ", 220_000))

	if obs.result == nil {
		t.Fatal("no result message arrived")
	}
	if obs.result["subtype"] != "success" {
		t.Errorf("expected a success-shaped failure, got subtype=%v", obs.result["subtype"])
	}
	if obs.result["is_error"] != true {
		t.Errorf("is_error = %v, want true", obs.result["is_error"])
	}
	tooLong := regexp.MustCompile(`(?i)too long`)
	if !tooLong.MatchString(str(obs.result["result"])) {
		t.Errorf("expected the API's own text in result.result, got: %v", obs.result["result"])
	}
	// The TypeScript SDK then rejects its generator with "too long"; the client analogue is the exit status:
	// the CLI exits non-zero without repeating the text.
	_ = p.EndInput()
	exitErr, exited := boundedWait(p)
	switch {
	case !exited:
		t.Error("the child did not exit within 15s of stdin ending")
	case exitErr == nil:
		t.Error("the child exited cleanly after the failure result; the recorded non-zero exit changed")
	case tooLong.MatchString(exitErr.Error()) || tooLong.MatchString(p.StderrTail()):
		t.Errorf("the exit now reports the failure text: %v; stderr: %s", exitErr, p.StderrTail())
	}

	if len(obs.assistants) == 0 {
		t.Fatal("no assistant message preceded the failure result")
	}
	for _, e := range obs.events {
		if typ := str(e["type"]); typ != "message_start" && typ != "ping" {
			t.Errorf("stream_event %q preceded the failure", typ)
		}
	}
	for _, a := range obs.assistants {
		if m := str(at(a, "message", "model")); m != "<synthetic>" {
			t.Errorf("failure report is not synthetic: model=%s", m)
		}
		found := false
		blocks, _ := at(a, "message", "content").([]any) // collect checked the shape
		for _, b := range blocks {
			found = found || at(b, "type") == "text" && tooLong.MatchString(str(at(b, "text")))
		}
		if !found {
			t.Errorf("synthetic message lost the failure text: %v", at(a, "message", "content"))
		}
	}
}

func TestResultModelUsageReportsTheServedContextWindow(t *testing.T) {
	o := providerOptions(t)
	o.MaxTurns, o.NoSessionPersistence = 1, true
	obs := run(t, startLive(t, o, nil), "Reply with just: OK")
	usage, _ := at(obs.result, "modelUsage").(map[string]any)
	if len(usage) == 0 {
		t.Fatalf("result carried no modelUsage: %v", obs.result)
	}
	for model, u := range usage {
		if _, ok := at(u, "contextWindow").(float64); !ok {
			t.Errorf("modelUsage[%s] missing contextWindow: %v", model, u)
		}
	}
}

// --- streaming ---

func TestIncludePartialMessagesYieldsTheStreamEventShapesProcessStreamEventDestructures(t *testing.T) {
	o := providerOptions(t)
	o.IncludePartialMessages, o.Effort = true, "medium"
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	obs := run(t, startLive(t, o, srv), "Think briefly about what 17 * 23 is, then call the alpha tool once, then state the number.")
	events, blocks, deltas := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range obs.events {
		events[str(e["type"])] = true
		if s := str(at(e, "content_block", "type")); s != "" {
			blocks[s] = true
		}
		if s := str(at(e, "delta", "type")); s != "" {
			deltas[s] = true
		}
	}
	for _, want := range []string{"message_start", "message_delta", "message_stop", "content_block_start", "content_block_delta", "content_block_stop"} {
		if !events[want] {
			t.Errorf("no %s stream_event arrived; got %v", want, events)
		}
	}
	for _, want := range []string{"text", "thinking", "tool_use"} {
		if !blocks[want] {
			t.Errorf("no %s content_block; got %v", want, blocks)
		}
	}
	for _, want := range []string{"text_delta", "thinking_delta", "signature_delta", "input_json_delta"} {
		if !deltas[want] {
			t.Errorf("no %s delta; got %v", want, deltas)
		}
	}
}

func TestMessageDeltaUsageCarriesThinkingTokensNestedUnderOutputTokensDetails(t *testing.T) {
	// The bridge maps this onto pi's usage.reasoning. The nesting is the whole contract: a flat
	// thinking_tokens, or a reasoning_tokens, would make the bridge report nothing on every thinking turn.
	o := providerOptions(t)
	o.IncludePartialMessages, o.Effort, o.MaxTurns, o.NoSessionPersistence = true, "medium", 1, true
	obs := run(t, startLive(t, o, nil), "Think briefly about what 17 * 23 is, then state just the number.")
	var usages []map[string]any
	for _, e := range obs.events {
		if e["type"] == "message_delta" {
			if u, ok := e["usage"].(map[string]any); ok {
				usages = append(usages, u)
			}
		}
	}
	if len(usages) == 0 {
		t.Fatal("no message_delta carried usage")
	}
	nested := 0
	for _, u := range usages {
		thinking, ok := at(u, "output_tokens_details", "thinking_tokens").(float64)
		if !ok {
			continue
		}
		nested++
		if thinking <= 0 {
			t.Errorf("a thinking turn must report a positive count: %v", u)
		}
		if out, _ := u["output_tokens"].(float64); thinking > out {
			t.Errorf("thinking_tokens must stay a subset of output_tokens: %v", u)
		}
		if _, flat := u["thinking_tokens"]; flat {
			t.Errorf("a flat thinking_tokens would mean the shape changed: %v", u)
		}
		if _, never := u["reasoning_tokens"]; never {
			t.Errorf("reasoning_tokens has never existed; a value means the shape changed: %v", u)
		}
	}
	if nested == 0 {
		t.Fatalf("no message_delta reported output_tokens_details.thinking_tokens: %v", usages)
	}
}

func TestAStreamedPromptKeepsTheQueryOpenPastResultUntilInputEnds(t *testing.T) {
	// The CLI does not exit on its own after result while stdin is open: that parked process is what lets the
	// bridge write a steer mid-turn, and why it must end input itself or the child never terminates.
	o := providerOptions(t)
	o.MaxTurns, o.NoSessionPersistence = 1, true
	p := startLive(t, o, nil)
	if obs := run(t, p, "Reply with just: OK"); obs.result == nil {
		t.Fatal("no result message arrived")
	}
	select {
	case <-p.Done():
		t.Fatalf("the child exited on its own after result with stdin open: %v", p.Wait())
	case <-time.After(5 * time.Second):
	}
	if err := p.EndInput(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the child did not exit after stdin ended")
	}
}

// --- the in-process MCP server ---

func TestMcpMessageMethodsStayWithinTheServedSet(t *testing.T) {
	// Go analogue of "the SDK treats our McpServer as an opaque endpoint": the Node SDK half has no
	// counterpart here, but the server may be minimal only while the CLI sends nothing beyond these methods.
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	run(t, startLive(t, providerOptions(t), srv), "Call the alpha tool once, then stop.")
	if len(srv.callList()) == 0 {
		t.Fatal("no tool call happened; the server was never exercised")
	}
	allowed := map[string]bool{"initialize": true, "notifications/initialized": true, "tools/list": true, "tools/call": true}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, m := range srv.methods {
		if !allowed[m] {
			t.Errorf("the CLI now sends mcp_message method %q beyond the served set; all: %v", m, srv.methods)
		}
	}
}

func TestInitializeResultAcceptedByCLI(t *testing.T) {
	// S2: the CLI sends the MCP initialize before it answers our control initialize; the reply echoing
	// protocolVersion with capabilities {"tools":{}} is accepted, so the tool appears in init and is callable.
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha")}}
	o := run(t, startLive(t, providerOptions(t), srv), "Call the alpha tool once, then stop.")
	srv.mu.Lock()
	params := srv.initParams
	srv.mu.Unlock()
	if params == nil {
		t.Fatal("the CLI never sent an MCP initialize")
	}
	if params["protocolVersion"] != "2025-11-25" || at(params, "clientInfo", "name") != "claude-code" {
		t.Errorf("MCP initialize params changed: %v", params)
	}
	t.Logf("MCP initialize params: %v", params)
	tools, ok := at(o.init, "tools").([]any)
	servers, ok2 := at(o.init, "mcp_servers").([]any)
	if !ok || !ok2 {
		t.Fatalf("system/init lacks the tools or mcp_servers list: %v", o.init)
	}
	if !slicesContain(tools, "mcp__custom-tools__alpha") {
		t.Errorf("init.tools lacks the served tool: %v", o.init["tools"])
	}
	for _, s := range servers {
		if at(s, "name") == "custom-tools" && at(s, "status") != "connected" {
			t.Errorf("custom-tools status = %v, want connected", at(s, "status"))
		}
	}
	if len(srv.callList()) == 0 {
		t.Error("the accepted server was never called")
	}
}

func TestJSONSchemaIsServedVerbatimNestedObjectsAndAnyOfConstSurvive(t *testing.T) {
	schema := `{"type":"object","properties":{"edit":{"type":"object","properties":{"path":{"type":"string"},"replacement":{"type":"object","properties":{"from":{"type":"string"},"to":{"type":"string"}},"required":["from","to"]}},"required":["path","replacement"]},"kind":{"anyOf":[{"const":"fast"},{"const":"slow"}]}},"required":["edit"]}`
	srv := &bareServer{tools: []mcpTool{{"apply_edit", "Apply a structured edit.", json.RawMessage(schema)}}}
	run(t, startLive(t, providerOptions(t), srv), "Call apply_edit with edit.path='a.txt', edit.replacement.from='X', edit.replacement.to='Y', kind='fast'.")
	calls := srv.callList()
	if len(calls) != 1 {
		t.Fatalf("expected one apply_edit call, got %d", len(calls))
	}
	var got, want any
	_ = json.Unmarshal(calls[0].Args, &got)
	_ = json.Unmarshal([]byte(`{"edit":{"path":"a.txt","replacement":{"from":"X","to":"Y"}},"kind":"fast"}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the nested schema did not reach the model intact: %s", calls[0].Args)
	}
}

// --- session transcripts and --resume ---

func resumeOptions(t *testing.T, cwd, sessionID string) Options {
	o := providerOptionsIn(t, cwd)
	o.Resume, o.MaxTurns = sessionID, 2
	return o
}

func TestResumeRereadsTheJSONLFromDiskOnEveryCall(t *testing.T) {
	// syncSharedSession's rebuild path overwrites the session file in place under the same UUID; that is
	// only correct if CC caches nothing by UUID.
	cwd, id := scratchDir(t), newUUID(t)
	seed := func(token string) {
		s, err := ccsession.Create(ccsession.Options{ProjectPath: cwd, Model: liveModel, SessionID: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddUserMessage("Please remember: the token is " + token + "."); err != nil {
			t.Fatal(err)
		}
		if err := s.AddAssistantMessage([]ccsession.Block{ccsession.TextBlock{Type: "text", Text: "Got it, the token is " + token + "."}}, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
	}
	ask := func() string {
		p := startLive(t, resumeOptions(t, cwd, id), nil)
		// End this child before the next resume: a parked one could still flush into the session.
		defer func() { _ = p.EndInput(); _, _ = boundedWait(p) }()
		return assistantText(run(t, p, "What token did I ask you to remember? Reply with just the word."))
	}
	seed("FOXGLOVE")
	if first := ask(); !strings.Contains(strings.ToLower(first), "foxglove") {
		t.Fatalf("first resume did not see FOXGLOVE: %q", first)
	}
	seed("SANDPIPER")
	second := strings.ToLower(ask())
	if !strings.Contains(second, "sandpiper") {
		t.Errorf("rewrite between resumes was ignored: %q", second)
	}
	if strings.Contains(second, "foxglove") {
		t.Errorf("CC served stale content for the same UUID: %q", second)
	}
}

func TestArbitrarySanitizedToolUseIdsInAnImportedTranscriptResumeFine(t *testing.T) {
	// convert.SanitizeToolID only strips characters outside [A-Za-z0-9_-]; the result keeps pi's id shape
	// rather than CC's toolu_* form.
	cwd, id := scratchDir(t), newUUID(t)
	s, err := ccsession.Create(ccsession.Options{ProjectPath: cwd, Model: liveModel, SessionID: id})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ImportMessages([]ccsession.Message{
		{Role: "user", Content: "Read the vault file."},
		{Role: "assistant", Content: []ccsession.Block{ccsession.ToolUseBlock{Type: "tool_use", ID: "pi_call_0__weird", Name: "Read", Input: map[string]any{"file_path": "/tmp/vault.txt"}}}},
		{Role: "user", Content: []ccsession.Block{ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: "pi_call_0__weird", Content: "The vault code is PLATYPUS."}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	o := resumeOptions(t, cwd, id)
	answer := assistantText(run(t, startLive(t, o, nil), "What was the vault code from the file you read? One word."))
	if !strings.Contains(strings.ToLower(answer), "platypus") {
		t.Fatalf("CC did not resume a transcript with non-toolu_ ids: %q", answer)
	}
}

func TestCCWritesEachToolResultOfAParallelTurnAsItsOwnTranscriptRecord(t *testing.T) {
	// Corrects the premise recorded in convert: CC's own transcript is one record per result, so the
	// single-message shape ConvertPiMessages emits is a RepairToolPairing requirement, not a copy of CC.
	o := providerOptions(t)
	srv := &bareServer{tools: []mcpTool{noArgTool("alpha"), noArgTool("beta")}}
	obs := run(t, startLive(t, o, srv), parallelPrompt)
	if n := len(srv.callList()); n != 2 {
		t.Fatalf("expected two parallel tool calls, got %d", n)
	}
	data, err := os.ReadFile(ccsession.SessionPath("", o.Cwd, str(obs.init["session_id"])))
	if err != nil {
		t.Fatal(err)
	}
	var perRecord []int
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil || rec["type"] != "user" {
			continue
		}
		blocks, _ := at(rec, "message", "content").([]any)
		n := 0
		for _, b := range blocks {
			if at(b, "type") == "tool_result" {
				n++
			}
		}
		if n > 0 {
			perRecord = append(perRecord, n)
		}
	}
	if !reflect.DeepEqual(perRecord, []int{1, 1}) {
		t.Fatalf("CC's transcript layout for parallel results changed: %v", perRecord)
	}
}

func TestRepairToolPairingKeepsEveryResultOnlyWhenTheyShareOneUserMessage(t *testing.T) {
	claudeOnPath(t) // part of the live suite; needs no child itself
	ids := []string{"t1", "t2", "t3"}
	var uses, combined []ccsession.Block
	split := []ccsession.Message{{Role: "user", Content: "go"}}
	for _, id := range ids {
		uses = append(uses, ccsession.ToolUseBlock{Type: "tool_use", ID: id, Name: "Read", Input: map[string]any{}})
		combined = append(combined, ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: id, Content: "RESULT-" + id})
	}
	assistant := ccsession.Message{Role: "assistant", Content: uses}
	split = append(split, assistant)
	for _, r := range combined {
		split = append(split, ccsession.Message{Role: "user", Content: []ccsession.Block{r}})
	}
	single := []ccsession.Message{{Role: "user", Content: "go"}, assistant, {Role: "user", Content: combined}}
	resultsOf := func(msgs []ccsession.Message) (out []string) {
		for _, m := range ccsession.RepairToolPairing(msgs) {
			blocks, _ := m.Content.([]ccsession.Block)
			for _, b := range blocks {
				if r, ok := b.(ccsession.ToolResultBlock); ok {
					out = append(out, fmt.Sprint(r.Content))
				}
			}
		}
		return
	}
	if got := resultsOf(single); !reflect.DeepEqual(got, []string{"RESULT-t1", "RESULT-t2", "RESULT-t3"}) {
		t.Errorf("single message: %v", got)
	}
	placeholder := false
	for _, c := range resultsOf(split) {
		placeholder = placeholder || !strings.HasPrefix(c, "RESULT-")
	}
	if !placeholder {
		t.Errorf("RepairToolPairing now tolerates split results (%v); ConvertPiMessages could stop collecting them", resultsOf(split))
	}
}

// --- environment suppression ---

func TestEnableClaudeaiMcpServersZeroSuppressesClaudeAiCloudMcpServers(t *testing.T) {
	o := providerOptions(t)
	o.MaxTurns, o.StrictMcpConfig = 1, false
	isCloud := func(init map[string]any) (out []any) {
		servers, _ := init["mcp_servers"].([]any)
		for _, s := range servers {
			if strings.HasPrefix(str(at(s, "name")), "claude.ai ") {
				out = append(out, s)
			}
		}
		return
	}
	if cloud := isCloud(rawInit(t, o, "")); len(cloud) == 0 {
		t.Skip("no claude.ai cloud MCP servers configured for this account; nothing to suppress")
	}
	if after := isCloud(rawInit(t, o, "0")); len(after) != 0 {
		t.Fatalf("cloud MCP servers survived the env gate: %v", after)
	}
}

func TestStrictMcpConfigSuppressesFilesystemMcpServers(t *testing.T) {
	o := providerOptions(t)
	o.MaxTurns, o.StrictMcpConfig = 1, false
	before := initOnly(t, startLive(t, o, nil))
	if servers, _ := before["mcp_servers"].([]any); len(servers) == 0 {
		t.Skip("no filesystem MCP servers configured; nothing to suppress")
	}
	o.StrictMcpConfig = true
	after := initOnly(t, startLive(t, o, nil))
	if servers, _ := after["mcp_servers"].([]any); len(servers) != 0 {
		t.Fatalf("filesystem MCP servers survived --strict-mcp-config: %v", servers)
	}
}

func TestThinkingDisplaySummarizedIsStillAnAcceptedFlagValue(t *testing.T) {
	// A liveness check: an invalid value makes the CLI exit 1 (`full` does).
	o := providerOptions(t)
	o.Effort, o.MaxTurns, o.NoSessionPersistence = "medium", 1, true
	summarized := "summarized"
	o.ExtraArgs = []ExtraArg{{Key: "thinking-display", Value: &summarized}}
	obs := run(t, startLive(t, o, nil), "Reply with just: OK")
	if obs.result == nil || obs.result["subtype"] != "success" {
		t.Fatalf("CC rejected --thinking-display summarized: %v", obs.result)
	}
}

// --- captured request contracts ---

// stubAPI answers every /v1/messages with a canned "OK" stream and records the request bodies.
type stubAPI struct {
	*httptest.Server
	mu       sync.Mutex
	requests []map[string]any
}

func newStubAPI(t *testing.T) *stubAPI {
	s := &stubAPI{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/messages") {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.requests = append(s.requests, body)
		n := len(s.requests)
		s.mu.Unlock()
		event := func(name string, v map[string]any) string {
			return fmt.Sprintf("event: %s\ndata: %s\n\n", name, mustJSON(v))
		}
		w.Header().Set("content-type", "text/event-stream")
		fmt.Fprint(w,
			event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_stub_%d", n), "type": "message", "role": "assistant", "content": []any{}, "model": body["model"], "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}})+
				event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})+
				event("ping", map[string]any{"type": "ping"})+
				event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "OK"}})+
				event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})+
				event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 1}})+
				event("message_stop", map[string]any{"type": "message_stop"}))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *stubAPI) last() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return nil
	}
	return s.requests[len(s.requests)-1]
}

// presetRequests keeps only our own requests, by a preset anchor, so background side requests cannot be
// compared by mistake.
func (s *stubAPI) presetRequests() (out []map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.requests {
		if strings.Contains(systemText(r), "You are a Claude agent, built on Anthropic's Claude Agent SDK") {
			out = append(out, r)
		}
	}
	return
}

func systemText(body map[string]any) string {
	var sb strings.Builder
	blocks, _ := body["system"].([]any)
	for _, b := range blocks {
		sb.WriteString(str(at(b, "text")))
		sb.WriteString("\n")
	}
	return sb.String()
}

// sansCacheControl strips cache_control markers: breakpoint directives, not cache-keyed content.
func sansCacheControl(v any) any {
	switch c := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range c {
			if k != "cache_control" {
				out[k] = sansCacheControl(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(c))
		for i, x := range c {
			out[i] = sansCacheControl(x)
		}
		return out
	}
	return v
}

func count(v any, sub string) int {
	return strings.Count(string(mustJSON(map[string]any{"v": v})), sub)
}

func TestClaudeMdExcludesPreventsNativeAgentsMdFromDuplicatingForwardedInstructions(t *testing.T) {
	api := newStubAPI(t)
	marker := "project-instructions-" + newUUID(t)
	for _, excluded := range []bool{false, true} {
		o := providerOptions(t)
		if err := os.WriteFile(filepath.Join(o.Cwd, "AGENTS.md"), []byte(marker), 0o644); err != nil {
			t.Fatal(err)
		}
		o.MaxTurns, o.NoSessionPersistence = 1, true
		o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL}
		globs := []any{"**/CLAUDE.md", "**/.claude/rules/**"}
		if excluded {
			globs = append(globs, "**/AGENTS.md")
		}
		o.Settings = map[string]any{"claudeMdExcludes": globs}
		o.AppendSystemPrompt = marker // the claude_code preset plus an appended block, as the bridge sends it
		obs := run(t, startLive(t, o, nil), "Reply OK.")
		if obs.result == nil || obs.result["subtype"] != "success" {
			t.Fatalf("excluded=%v: result = %v", excluded, obs.result)
		}
		req := api.last()
		if req == nil {
			t.Fatal("CC sent no request")
		}
		if n := count(req["system"], marker); n != 1 {
			t.Errorf("excluded=%v: forwarded instructions appear %d times in system, want 1", excluded, n)
		}
		want := 1
		if excluded {
			want = 0
		}
		if n := count(req["messages"], marker); n != want {
			t.Errorf("excluded=%v: AGENTS.md marker appears %d times in messages, want %d", excluded, n, want)
		}
	}
}

func TestIncludeGitInstructionsFalseStripsGitStatusAndKeepsThePresetStaticAcrossGitTransitions(t *testing.T) {
	// The preset embeds a gitStatus snapshot, and the bridge re-invokes CC every turn, so a git transition
	// rewrites it and busts the prompt cache. Pin both sides: without the setting the snapshot is present
	// and a transition moves it; with it the snapshot is gone and the system blocks plus the leading user
	// message are identical across a transition.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	api := newStubAPI(t)
	repo := scratchDir(t)
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=probe", "GIT_AUTHOR_EMAIL=p@x", "GIT_COMMITTER_NAME=probe", "GIT_COMMITTER_EMAIL=p@x")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	// Unsigned: a signing key behind an agent that asks would block the test on the user's answer.
	git("-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "init")
	opts := func(settings map[string]any, resume string) Options {
		o := providerOptionsIn(t, repo)
		o.MaxTurns, o.Settings, o.Resume = 1, settings, resume
		o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL}
		return o
	}
	turn := func(o Options) *observed { return run(t, startLive(t, o, nil), "Reply OK.") }
	firstMsg := func(r map[string]any) any { return sansCacheControl(at(r, "messages", 0)) }

	// Control: the default preset carries the snapshot in the leading user message and a transition moves it.
	turn(opts(nil, ""))
	if req := api.last(); req == nil || !strings.Contains(string(mustJSON(req)), "gitStatus") {
		t.Fatal("the preset no longer carries a gitStatus block; this test's negative side is obsolete")
	}
	if err := os.WriteFile(filepath.Join(repo, "ctrl-new.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	turn(opts(nil, ""))
	c := api.presetRequests()
	if len(c) < 2 {
		t.Fatalf("want two preset requests from the control turns, got %d", len(c))
	}
	c1, c2 := c[len(c)-2], c[len(c)-1]
	if !strings.Contains(string(mustJSON(at(c1, "messages", 0))), "gitStatus") || !strings.Contains(string(mustJSON(at(c2, "messages", 0))), "gitStatus") {
		t.Fatal("the git snapshot no longer rides in the leading user message; re-point this control")
	}
	if reflect.DeepEqual(firstMsg(c1), firstMsg(c2)) {
		t.Fatal("a git transition did not move the git snapshot without the setting; the break this test guards no longer exists")
	}

	// With the setting: baseline, a git transition, then resume.
	off := map[string]any{"includeGitInstructions": false}
	base := turn(opts(off, ""))
	if base.result == nil || base.result["subtype"] != "success" {
		t.Fatalf("baseline result = %v", base.result)
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	turn(opts(off, str(base.result["session_id"])))
	p := api.presetRequests()
	if len(p) < 4 {
		t.Fatalf("want four preset requests after the setting's two turns, got %d", len(p))
	}
	t1, t2 := p[len(p)-2], p[len(p)-1]
	for _, body := range []map[string]any{t1, t2} {
		if strings.Contains(string(mustJSON(map[string]any{"system": body["system"], "messages": body["messages"]})), "gitStatus") {
			t.Error("a gitStatus block survived includeGitInstructions:false")
		}
	}
	// Block 0 of system is a per-request billing header, hence [1:].
	s1, _ := sansCacheControl(t1["system"]).([]any)
	s2, _ := sansCacheControl(t2["system"]).([]any)
	if len(s1) < 1 || len(s2) < 1 || !reflect.DeepEqual(s1[1:], s2[1:]) {
		t.Error("system prompt changed across a git transition despite includeGitInstructions:false")
	}
	if !reflect.DeepEqual(firstMsg(t1), firstMsg(t2)) {
		t.Error("leading user message changed across a git transition despite includeGitInstructions:false")
	}
}

func TestGetUsageAnswersWithKeyedWindows(t *testing.T) {
	// The footer's usage status reads get_usage's rate_limits.five_hour, seven_day and model_scoped
	// (display_name, utilization in percent, ISO resets_at), not limits[], which the server sometimes omits.
	// The CLI answers before any prompt.
	p := startLive(t, providerOptions(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	raw, err := p.Usage(ctx)
	if err != nil {
		t.Fatalf("get_usage: %v", err)
	}
	var reply map[string]any
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("get_usage reply: %v", err)
	}
	if v, present := reply["rate_limits"]; present && v == nil {
		// Seen on 2.1.353 (2026-12-21): for some minutes every reply was rate_limits:null with
		// rate_limits_available:true, answered in 0.1 s, then the keyed windows came back. The footer
		// falls back to the event's windows then (TestPlanUsageStatus).
		t.Skipf("get_usage has no windows right now: %s", raw)
	}
	limits, ok := at(reply, "rate_limits").(map[string]any)
	if !ok {
		t.Fatalf("get_usage reply has no rate_limits: %s", raw)
	}
	window := func(name string, w any) {
		if w == nil { // a window the account has not opened is null (seen for five_hour on 2.1.319)
			t.Logf("%s is null", name)
			return
		}
		if _, ok := at(w, "utilization").(float64); !ok {
			t.Errorf("%s lacks a numeric utilization: %v", name, w)
		}
		if _, err := time.Parse(time.RFC3339, str(at(w, "resets_at"))); err != nil {
			t.Errorf("%s resets_at is not RFC 3339: %v", name, w)
		}
	}
	window("five_hour", limits["five_hour"])
	window("seven_day", limits["seven_day"])
	scoped, ok := limits["model_scoped"].([]any)
	if !ok {
		t.Errorf("rate_limits.model_scoped is not a list: %v", limits["model_scoped"])
	}
	for _, w := range scoped {
		if str(at(w, "display_name")) == "" {
			t.Errorf("a model_scoped window has no display_name: %v", w)
		}
		window("model_scoped", w)
	}
	if _, present := limits["cedar_ember"]; !present {
		t.Error("rate_limits no longer carries cedar_ember, the reset-grant block")
	}
	if t.Failed() {
		t.Logf("get_usage reply: %s", raw)
	}
}

func TestFastModeNeedsTheSettingsOptInUnderTheSDK(t *testing.T) {
	// The bridge's fast mode is fastMode:true in --settings. Without it an SDK session reports fast mode
	// off with reason sdk_opt_in_required; with it, init reports it on for a model that has fast mode.
	// Needs a fast-mode model (Opus 5.5 here), so it spends a little Opus quota.
	for _, tc := range []struct {
		settings map[string]any
		want     string
	}{{nil, "off"}, {map[string]any{"fastMode": true}, "on"}} {
		o := providerOptions(t)
		o.Model, o.Settings = "claude-opus-5-5", tc.settings
		if got := initOnly(t, startLive(t, o, nil))["fast_mode_state"]; got != tc.want {
			t.Errorf("settings %v: init fast_mode_state = %v, want %q", tc.settings, got, tc.want)
		}
	}
}

// The bridge's child env turns feature-flag evaluation off (CLAUDE_CODE_DISABLE_FEATURE_FLAGS, and
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC implies it too), so every GrowthBook flag and experiment
// (tengu_*) resolves to its built-in default: Claude Code's debug log reports the session-notices flag
// as disabled rather than read from a payload or the disk cache. Probed on 2.1.319: without the
// variables the same line reads `flag=true(payload)`.
func TestDisableFeatureFlagsTurnsFlagEvaluationOff(t *testing.T) {
	api := newStubAPI(t)
	o := providerOptions(t)
	o.MaxTurns, o.NoSessionPersistence = 1, true
	o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL}
	o.DebugFile = filepath.Join(o.Cwd, "cc-debug.log")
	obs := run(t, startLive(t, o, nil), "Reply OK.")
	if obs.result == nil || obs.result["subtype"] != "success" {
		t.Fatalf("result = %v", obs.result)
	}
	log, err := os.ReadFile(o.DebugFile)
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`\[session-notices\][^\n]*`).Find(log)
	if line == nil {
		t.Fatal("the debug log no longer carries a [session-notices] line; re-point this contract at another flag read")
	}
	if !strings.Contains(string(line), "flag=false(disabled)") {
		t.Errorf("flag evaluation is not reported as disabled: %s", line)
	}
}

// outputStyle:"default" in --settings overrides a user-level output style (pi-claude-bridge #220): the
// persona text of a style in CLAUDE_CONFIG_DIR/output-styles no longer reaches the system prompt.
func TestOutputStyleDefaultOverridesAUserLevelOutputStyle(t *testing.T) {
	api := newStubAPI(t)
	configDir := t.TempDir()
	marker := "probe-style-" + newUUID(t)
	if err := os.MkdirAll(filepath.Join(configDir, "output-styles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "output-styles", "probe.md"), []byte("---\nname: Probe\ndescription: probe\n---\n"+marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), []byte(`{"outputStyle":"Probe"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, overridden := range []bool{false, true} {
		o := providerOptions(t)
		o.MaxTurns, o.NoSessionPersistence = 1, true
		o.SettingSourcesSet, o.SettingSources = true, []string{"user"}
		o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL, "ANTHROPIC_API_KEY=stub", "CLAUDE_CONFIG_DIR=" + configDir}
		if overridden {
			o.Settings = map[string]any{"outputStyle": "default"}
		}
		obs := run(t, startLive(t, o, nil), "Reply OK.")
		if obs.result == nil || obs.result["subtype"] != "success" {
			t.Fatalf("overridden=%v: result = %v", overridden, obs.result)
		}
		req := api.last()
		if req == nil {
			t.Fatal("CC sent no request")
		}
		if got := strings.Contains(string(mustJSON(req)), marker); got == overridden {
			if overridden {
				t.Errorf("the user's output style survived outputStyle:default")
			} else {
				t.Fatal("CC did not load the user-level output style; this test's control is obsolete")
			}
		}
	}
}

// Claude Code never sends an empty tool result: live it substitutes "Command failed with no
// output" for an errored one and "(<tool> completed with no output)" otherwise (pi-claude-bridge
// #227); the bridge writes the same placeholders when it imports pi's history. Pinned from the
// session file, which records the tool_result blocks as CC sent them.
func TestEmptyToolResultsAreSubstitutedLive(t *testing.T) {
	srv := &bareServer{tools: []mcpTool{noArgTool("spaces"), noArgTool("fails")}}
	srv.respond = func(name string) ([]any, bool) {
		return []any{map[string]any{"type": "text", "text": "   "}}, name == "fails"
	}
	o := providerOptions(t)
	obs := run(t, startLive(t, o, srv), "Call the spaces tool and the fails tool, both once, then say done.")
	if len(srv.callList()) == 0 {
		t.Skip("model declined to call the tools; nothing to pin")
	}
	records, err := ccsession.ReadTranscript(str(obs.result["session_id"]), o.Cwd, "")
	if err != nil {
		t.Fatal(err)
	}
	blocks := ccsession.ToolResultBlocks(records)
	got := map[string]string{}
	for _, tu := range obs.toolUses {
		var block struct {
			Content any  `json:"content"`
			IsError bool `json:"is_error"`
		}
		_ = json.Unmarshal(blocks[tu.ID], &block)
		got[tu.Name] = fmt.Sprintf("%v|%t", block.Content, block.IsError)
	}
	for name, want := range map[string]*regexp.Regexp{
		"mcp__custom-tools__fails":  regexp.MustCompile(`^Command failed with no output(\n.*)?\|true$`),
		"mcp__custom-tools__spaces": regexp.MustCompile(`^\(mcp__custom-tools__spaces completed with no output\)(\n.*)?\|false$`),
	} {
		if v, ok := got[name]; !ok {
			t.Logf("%s was not called", name)
		} else if !want.MatchString(v) {
			t.Errorf("%s recorded %q", name, v)
		}
	}
}

// --fork-session --resume-session-at <uuid> --session-id <new> forks a session at a record into a new
// file, and --session-id alone names a fresh launch (the sync's fork and clean-start paths).
func TestForkSessionAndSessionIDFlags(t *testing.T) {
	o := providerOptions(t)
	o.MaxTurns = 1
	first := run(t, startLive(t, o, nil), "Reply with the single word APPLE.")
	if first.result == nil || first.result["subtype"] != "success" {
		t.Fatalf("result = %v", first.result)
	}
	source := str(first.result["session_id"])
	records, err := ccsession.ReadTranscript(source, o.Cwd, "")
	if err != nil {
		t.Fatal(err)
	}
	forkAt := ""
	for _, r := range records {
		if r.Type == "assistant" {
			forkAt = r.UUID
		}
	}
	if forkAt == "" {
		t.Fatal("no assistant record to fork at")
	}

	fork := providerOptionsIn(t, o.Cwd)
	fork.MaxTurns, fork.Resume, fork.ForkSession, fork.ResumeSessionAt, fork.SessionID = 1, source, true, forkAt, newUUID(t)
	forked := run(t, startLive(t, fork, nil), "What word did you reply with? Answer with that word only.")
	if got := str(at(forked.init, "session_id")); got != fork.SessionID {
		t.Fatalf("the fork runs as %s, want its target %s", got, fork.SessionID)
	}
	forkedRecords, err := ccsession.ReadTranscript(fork.SessionID, o.Cwd, "")
	if err != nil {
		t.Fatal(err)
	}
	if ccsession.FindBoundary(forkedRecords, forkAt) < 0 {
		t.Fatal("the forked file does not carry the source record it was forked at")
	}
	if !strings.Contains(strings.ToUpper(assistantText(forked)), "APPLE") {
		t.Errorf("the fork lost the source conversation: %q", assistantText(forked))
	}

	fresh := providerOptionsIn(t, o.Cwd)
	fresh.MaxTurns, fresh.SessionID = 1, newUUID(t)
	if got := str(initOnly(t, startLive(t, fresh, nil))["session_id"]); got != fresh.SessionID {
		t.Fatalf("a fresh launch runs as %s, want --session-id %s", got, fresh.SessionID)
	}
}

func TestAuthStatusJSONNamesTheSubscriptionType(t *testing.T) {
	// The bridge detects the plan from `claude auth status --json`. Needs a claude.ai login.
	sub, err := SubscriptionType(context.Background(), claudeOnPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if sub == "" {
		t.Skip("not logged in with a Claude subscription")
	}
	if !slicesContain([]any{"pro", "max", "team", "enterprise", "ultra"}, sub) {
		t.Errorf("subscriptionType %q is not a known plan", sub)
	}
}

// The provider sends PiG's whole system prompt, as the claude_code preset's append or, with
// provider.systemPromptPreset off, as the system prompt itself (pi-claude-bridge #262). Anthropic reads
// some system prompts as a third-party app's and bills them to Extra Usage with plan limits left, or
// refuses them with "out of extra usage" when there is none (pi 1.4.0's prompt was one). The fixture is
// the default prompt PiG 0.9.5 renders (no context files or skills), paths normalised; refresh it when PiG rewords its prompt.
func TestPigSystemPromptStaysOnThePlan(t *testing.T) {
	prompt, err := os.ReadFile("testdata/pig-0.9.5-default-prompt.txt")
	if err != nil {
		t.Fatal(err)
	}
	arms := []struct {
		name string
		with func(*Options)
	}{
		{"control", func(*Options) {}},
		{"append", func(o *Options) { o.AppendSystemPrompt = string(prompt) }},
		{"plain", func(o *Options) { o.SystemPrompt, o.SystemPromptSet = string(prompt), true }},
	}
	for _, arm := range arms {
		t.Run(arm.name, func(t *testing.T) {
			o := providerOptions(t)
			o.MaxTurns = 1
			arm.with(&o)
			got := run(t, startLive(t, o, nil), "Reply with just: OK")
			var limits []any
			for _, f := range got.frames {
				if f["type"] == "rate_limit_event" {
					limits = append(limits, f["rate_limit_info"])
					if at(f, "rate_limit_info", "overageInUse") == true {
						t.Errorf("the request was billed to Extra Usage: %v", f["rate_limit_info"])
					}
				}
			}
			t.Logf("rate limit events: %v", limits)
			if got.result == nil || got.result["subtype"] != "success" || got.result["is_error"] == true {
				t.Fatalf("result = %v", got.result)
			}
		})
	}
}

// A resumed session that ends at a tool result (after a mid-turn compaction or a restart) gets a
// synthetic "No response requested." assistant reply ahead of a prompt sent on stdin. With the prompt
// written into the session file and ResumeInterruptedTurn set, Claude Code answers it as it is, images
// included, and still has the SDK MCP tools and the appended system prompt (pi-claude-bridge #274, #306).
func TestAnInlinePromptAfterAToolResultResumesWithoutASyntheticReply(t *testing.T) {
	const filler = "No response requested."
	const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	const marker = "SYSTEM-MARKER-306"
	prompt := []any{
		map[string]any{"type": "text", "text": "INLINE-PROMPT-274"},
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
	}
	cwd := scratchDir(t)
	turn := func(inline bool) (request map[string]any, disk string, replayed bool) {
		api := newStubAPI(t)
		s, err := ccsession.Create(ccsession.Options{ProjectPath: cwd, Model: liveModel})
		if err != nil {
			t.Fatal(err)
		}
		steps := []error{
			s.AddUserMessage("Read marker."),
			s.AddAssistantMessage([]ccsession.Block{ccsession.ToolUseBlock{Type: "tool_use", ID: "toolu_274", Name: "mcp__custom-tools__probe", Input: json.RawMessage(`{}`)}}, ""),
			s.AddToolResultBlocks([]ccsession.Block{ccsession.ToolResultBlock{Type: "tool_result", ToolUseID: "toolu_274", Content: "MARKER_OK"}}),
		}
		if inline {
			steps = append(steps, s.AddUserMessage(prompt))
		}
		for _, err := range append(steps, s.Save()) {
			if err != nil {
				t.Fatal(err)
			}
		}
		inlineUUID := s.LastUUID()
		o := providerOptionsIn(t, cwd)
		o.Resume, o.MaxTurns, o.ResumeInterruptedTurn = s.ID(), 1, inline
		o.AppendSystemPrompt = marker
		o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL}
		o.ExtraArgs = []ExtraArg{{Key: "replay-user-messages"}}
		p := startLive(t, o, &bareServer{tools: []mcpTool{noArgTool("probe")}})
		if !inline {
			if err := p.WriteUser(UserMessage{Content: prompt}); err != nil {
				t.Fatal(err)
			}
		}
		obs := collect(t, p, nil)
		_ = p.EndInput()
		_, _ = boundedWait(p)
		for _, f := range obs.frames {
			replayed = replayed || (f["type"] == "user" && f["isReplay"] == true && f["uuid"] == inlineUUID)
		}
		// Ours are the requests carrying the session, whatever side requests Claude Code makes.
		var requests []map[string]any
		api.mu.Lock()
		for _, r := range api.requests {
			if count(r["messages"], "MARKER_OK") > 0 {
				requests = append(requests, r)
			}
		}
		api.mu.Unlock()
		if len(requests) != 1 {
			t.Fatalf("inline=%t: %d requests, want 1; result = %v", inline, len(requests), obs.result)
		}
		data, err := os.ReadFile(s.Path())
		if err != nil {
			t.Fatal(err)
		}
		return requests[0], string(data), replayed
	}
	has := func(v any, sub string) bool { return count(v, sub) > 0 }
	hasProbe := func(body map[string]any) bool { return has(body["tools"], `"mcp__custom-tools__probe"`) }

	control, _, _ := turn(false)
	if !has(control["messages"], filler) {
		t.Error("a prompt on stdin after a tool result no longer gets the filler; the inline resume may be unnecessary")
	}
	body, disk, replayed := turn(true)
	if has(body["messages"], filler) || strings.Contains(disk, filler) {
		t.Error("Claude Code inserted a synthetic reply ahead of the inline prompt")
	}
	for _, want := range []string{"MARKER_OK", "INLINE-PROMPT-274", tinyPNG} {
		if !has(body["messages"], want) {
			t.Errorf("the request lacks %s", want)
		}
	}
	if n := strings.Count(disk, "INLINE-PROMPT-274"); n != 1 {
		t.Errorf("the inline prompt is on disk %d times, want 1", n)
	}
	if !replayed {
		t.Error("Claude Code did not replay the inline prompt's uuid")
	}
	if !hasProbe(body) {
		t.Error("the inline resume ran without the SDK MCP tools")
	}
	if !has(body["system"], marker) {
		t.Error("the inline resume ran without the appended system prompt")
	}
}

// CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off keeps Claude Code's "<total_tokens>" budget line and its
// countdowns out of the request. The control arm runs the same child without the variable, which
// BuildEnv does not allow, so both arms spawn it by hand.
func TestTotalTokensReminderOffDropsTheTokenCountdown(t *testing.T) {
	request := func(off bool) map[string]any {
		api := newStubAPI(t)
		o := providerOptions(t)
		o.MaxTurns, o.NoSessionPersistence = 1, true
		o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL}
		ctx, cancel := context.WithTimeout(context.Background(), liveTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, o.Executable, BuildArgs(o)...)
		cmd.Dir = o.Cwd
		for _, kv := range BuildEnv(os.Environ(), o) {
			if off || !strings.HasPrefix(kv, "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		stdin, _ := cmd.StdinPipe()
		stdout, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		user, _ := marshalFrame(UserMessage{Content: "Say OK."})
		fmt.Fprintf(stdin, "%s\n%s\n", BuildInitialize(o, "init1"), user)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(nil, 16<<20)
		for sc.Scan() {
			var f map[string]any
			if json.Unmarshal(sc.Bytes(), &f) == nil && isResult(f) {
				if req := api.last(); req != nil {
					return req
				}
				break
			}
		}
		t.Fatalf("off=%t: no request reached the API", off)
		return nil
	}
	if count(request(false), "total_tokens") == 0 {
		t.Skipf("Claude Code adds no <total_tokens> budget for %s here; the variable may be unnecessary", liveModel)
	}
	if n := count(request(true), "total_tokens"); n != 0 {
		t.Errorf("CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off left %d total_tokens mentions in the request", n)
	}
}

// The isolated one-off calls (compaction, branch summaries) load the user's settings for what
// authenticates and routes a request, env and apiKeyHelper, but none of the user's customizations:
// --safe-mode drops CLAUDE.md, hooks and custom output styles and keeps settings.json's env
// (pi-claude-bridge #284). The stub's address reaches Claude Code only through that env.
func TestSafeModeKeepsSettingsEnvAndDropsCustomizations(t *testing.T) {
	api := newStubAPI(t)
	configDir := t.TempDir()
	marker := "probe-memory-" + newUUID(t)
	hookRan := filepath.Join(configDir, "hook-ran")
	settings := mustJSON(map[string]any{
		"env": map[string]any{"ANTHROPIC_BASE_URL": api.URL, "ANTHROPIC_API_KEY": "stub"},
		"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{
			map[string]any{"type": "command", "command": "touch " + hookRan}}}}},
	})
	for name, body := range map[string][]byte{"settings.json": settings, "CLAUDE.md": []byte(marker + "\n")} {
		if err := os.WriteFile(filepath.Join(configDir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, safe := range []bool{false, true} {
		_ = os.Remove(hookRan)
		api.mu.Lock()
		before := len(api.requests)
		api.mu.Unlock()
		o := providerOptions(t)
		o.MaxTurns, o.NoSessionPersistence = 1, true
		o.SettingSourcesSet, o.SettingSources = true, []string{"user"}
		o.Env = []string{"CLAUDE_CONFIG_DIR=" + configDir, "ANTHROPIC_BASE_URL=", "ANTHROPIC_API_KEY="}
		if safe {
			o.ExtraArgs = []ExtraArg{{Key: "safe-mode"}, {Key: "disable-slash-commands"}}
		}
		obs := run(t, startLive(t, o, nil), "Reply OK.")
		if obs.result == nil || obs.result["subtype"] != "success" {
			t.Fatalf("safe=%v: result = %v", safe, obs.result)
		}
		api.mu.Lock()
		reached := len(api.requests) > before
		api.mu.Unlock()
		if !reached {
			t.Fatalf("safe=%v: the request did not reach the address in settings.json's env", safe)
		}
		_, err := os.Stat(hookRan)
		hooked, remembered := err == nil, strings.Contains(string(mustJSON(api.last())), marker)
		if !safe && !(hooked && remembered) {
			t.Fatalf("control: hook ran = %t, CLAUDE.md loaded = %t; this test's control is obsolete", hooked, remembered)
		}
		if safe && (hooked || remembered) {
			t.Errorf("--safe-mode: hook ran = %t, CLAUDE.md loaded = %t", hooked, remembered)
		}
	}
}

// provider.disableAllHooks is disableAllHooks:true in --settings, and provider.userSettings false is
// an empty --setting-sources: either keeps the hooks of ~/.claude/settings.json out of a bridge turn
// (pi-claude-bridge #317, #252).
func TestUserHooksStayOutWithDisableAllHooksOrNoUserSettings(t *testing.T) {
	api := newStubAPI(t)
	configDir := t.TempDir()
	hookRan := filepath.Join(configDir, "hook-ran")
	settings := mustJSON(map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": "touch " + hookRan}}}}}})
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), settings, 0o644); err != nil {
		t.Fatal(err)
	}
	ran := func(with func(*Options)) bool {
		_ = os.Remove(hookRan)
		o := providerOptions(t)
		o.MaxTurns, o.NoSessionPersistence = 1, true
		o.SettingSourcesSet, o.SettingSources = true, []string{"user"}
		o.Env = []string{"ANTHROPIC_BASE_URL=" + api.URL, "ANTHROPIC_API_KEY=stub", "CLAUDE_CONFIG_DIR=" + configDir}
		with(&o)
		if obs := run(t, startLive(t, o, nil), "Reply OK."); obs.result == nil || obs.result["subtype"] != "success" {
			t.Fatalf("result = %v", obs.result)
		}
		_, err := os.Stat(hookRan)
		return err == nil
	}
	if !ran(func(*Options) {}) {
		t.Fatal("Claude Code did not run the user-level hook; this test's control is obsolete")
	}
	if ran(func(o *Options) { o.Settings = map[string]any{"disableAllHooks": true} }) {
		t.Error("the user's hook ran despite disableAllHooks:true")
	}
	if ran(func(o *Options) { o.SettingSources = []string{} }) {
		t.Error("the user's hook ran with no setting sources")
	}
}
