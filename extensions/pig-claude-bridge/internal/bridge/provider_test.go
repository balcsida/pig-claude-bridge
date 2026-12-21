package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccsession"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/config"
)

// fakeHost is the per-call PiG adapter.
type fakeHost struct {
	mu        sync.Mutex
	notices   []string
	sessionID string
	cwd       string
	mode      string
}

func (h *fakeHost) Notify(message, level string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notices = append(h.notices, level+": "+message)
}
func (h *fakeHost) SessionID() (string, error) { return h.sessionID, nil }
func (h *fakeHost) Cwd() string                { return h.cwd }
func (h *fakeHost) AgentDir() string           { return "" }
func (h *fakeHost) ConfigDirName() string      { return ".pig" }
func (h *fakeHost) Mode() string               { return h.mode }
func (h *fakeHost) noticeList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.notices...)
}

// spawn is one Claude Code process the bridge started.
type spawn struct {
	opts     ccproto.Options
	handlers ccproto.Handlers
	client   *fakeClient
	// records are the transcript records the fake has written (see recordTranscript);
	// prefix is what the bridge had written to the file before the fake started.
	records    []fakeRecord
	prefix     []byte
	prefixRead bool
}

// recordTranscript keeps the session records Claude Code would write for what the fake
// receives and echoes: a user record for each stdin message under its uuid, and a
// record for each echoed assistant or user frame under the frame's uuid. The sync
// resolves cuts against these. Scripts emit their echoes at spawn, before the prompt
// is written, so a stdin record is placed after the last stdin record rather than
// at the end: Claude Code writes the input before anything that answers it.
func (h *providerHarness) recordTranscript(s *spawn, typ, uuid string, message any, fromStdin bool) {
	if uuid == "" || s.opts.Cwd == "" {
		return
	}
	id := ccSession(s)
	path := ccsession.SessionPath("", s.opts.Cwd, id)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !s.prefixRead {
		// A session the bridge prewrote (an import, a prefix write) is the file's prefix.
		s.prefix, _ = os.ReadFile(path)
		s.prefixRead = true
	}
	rec := fakeRecord{typ: typ, uuid: uuid, message: message, stdin: fromStdin}
	at := len(s.records)
	if fromStdin {
		at = 0
		for i, r := range s.records {
			if r.stdin {
				at = i + 1
			}
		}
	}
	s.records = append(s.records[:at], append([]fakeRecord{rec}, s.records[at:]...)...)
	out := append([]byte{}, s.prefix...)
	var parent any
	if last := lastRecordUUID(s.prefix); last != "" {
		parent = last
	}
	for _, r := range s.records {
		line, _ := json.Marshal(map[string]any{"type": r.typ, "uuid": r.uuid, "parentUuid": parent, "sessionId": id, "message": r.message})
		out = append(append(out, line...), '\n')
		parent = r.uuid
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, out, 0o644)
}

type fakeRecord struct {
	typ, uuid string
	message   any
	stdin     bool
}

// lastRecordUUID is the uuid of the last record in a JSONL prefix, "" when none.
func lastRecordUUID(prefix []byte) string {
	lines := strings.Split(strings.TrimSpace(string(prefix)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var head struct {
			UUID string `json:"uuid"`
		}
		if json.Unmarshal([]byte(lines[i]), &head) == nil && head.UUID != "" {
			return head.UUID
		}
	}
	return ""
}

// toolResultEcho is the user frame Claude Code echoes once a tool result reached it.
func toolResultEcho(id string) map[string]any {
	return map[string]any{"type": "user", "parent_tool_use_id": nil, "uuid": fmt.Sprintf("echo-%d", echoSeq.Add(1)),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "file"}}}}
}

// providerHarness serves provider calls with scripted fake processes. The claude
// binary is a stub script that only prints a version.
type providerHarness struct {
	t         *testing.T
	b         *Bridge
	host      *fakeHost
	exe       string
	agentDir  string
	claudeDir string

	mu      sync.Mutex
	spawned []*spawn
	scripts []func(*spawn)
}

func writeStubClaude(t *testing.T, version string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho \""+version+" (Claude Code)\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// newProviderHarness builds a Bridge on throwaway dirs. mutate adjusts the Deps
// (the provider config is non-nil and names the stub binary and the max plan).
func newProviderHarness(t *testing.T, mutate func(*Deps)) *providerHarness {
	t.Helper()
	h := &providerHarness{t: t, host: &fakeHost{}, claudeDir: t.TempDir(), agentDir: t.TempDir()}
	h.exe = writeStubClaude(t, "2.1.999")
	t.Setenv("CLAUDE_CONFIG_DIR", h.claudeDir)
	t.Setenv("CLAUDE_BRIDGE_DEBUG_PATH", "")
	plan := "max"
	d := Deps{
		AgentDir: h.agentDir, ConfigDirName: ".pig",
		Config: config.Config{Provider: &config.ProviderConfig{PathToClaudeCodeExecutable: &h.exe, Plan: &plan}},
		Spawn:  h.spawn,
	}
	if mutate != nil {
		mutate(&d)
	}
	h.b = New(d)
	t.Cleanup(func() {
		h.mu.Lock()
		spawned := append([]*spawn(nil), h.spawned...)
		h.mu.Unlock()
		for _, s := range spawned {
			_ = s.client.Close(context.Background())
		}
		h.b.queries.Wait()
	})
	return h
}

func (h *providerHarness) spawn(_ context.Context, o ccproto.Options, hd ccproto.Handlers) (ccproto.Client, error) {
	s := &spawn{opts: o, handlers: hd, client: newFakeClient()}
	s.client.onWritten = func(msg ccproto.UserMessage) {
		h.recordTranscript(s, "user", msg.UUID, map[string]any{"role": "user", "content": msg.Content}, true)
	}
	s.client.onEmit = func(frame map[string]any) {
		if uuid := str(frame["uuid"]); (frame["type"] == "assistant" || frame["type"] == "user") && uuid != "" {
			h.recordTranscript(s, str(frame["type"]), uuid, frame["message"], false)
		}
	}
	h.mu.Lock()
	h.spawned = append(h.spawned, s)
	var script func(*spawn)
	if len(h.scripts) > 0 {
		script, h.scripts = h.scripts[0], h.scripts[1:]
	}
	h.mu.Unlock()
	if script == nil {
		return nil, errors.New("no fake script queued")
	}
	script(s)
	return s.client, nil
}

// script queues what the next spawned process does at start.
func (h *providerHarness) script(fn func(*spawn)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.scripts = append(h.scripts, fn)
}

func (h *providerHarness) spawns() []*spawn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*spawn(nil), h.spawned...)
}

func (h *providerHarness) lastSpawn() *spawn {
	s := h.spawns()
	return s[len(s)-1]
}

// call is a provider call. tools may be nil.
func (h *providerHarness) call(ctx context.Context, sessionID string, messages []map[string]any, tools ...any) *sdk.ModelEventStream {
	h.t.Helper()
	stream, err := h.b.StreamSimple(ctx, h.host, testModel, map[string]any{"messages": messages, "tools": tools}, map[string]any{"sessionId": sessionID})
	if err != nil {
		h.t.Fatal(err)
	}
	return stream
}

func (h *providerHarness) waitLive(n int) {
	h.t.Helper()
	waitFor(h.t, "live queries", func() bool { return len(h.b.liveContexts()) == n })
}

// liveFor is the live query serving piSessionID.
func (h *providerHarness) liveFor(piSessionID string) *QueryContext {
	h.t.Helper()
	var found *QueryContext
	waitFor(h.t, "query of "+piSessionID, func() bool {
		for _, c := range h.b.liveContexts() {
			if c.piSessionID == piSessionID {
				found = c
				return true
			}
		}
		return false
	})
	return found
}

// --- scripted frames and pi-side messages ---

// initFrame is Claude Code's init: the session it resumed, else a new one.
// initFrame echoes the session Claude Code runs: the target named by --session-id (a
// fresh launch or a fork), else the one resumed, else id (a fake with no sync).
func initFrame(s *spawn, id string) map[string]any {
	switch {
	case s.opts.SessionID != "":
		id = s.opts.SessionID
	case s.opts.Resume != "":
		id = s.opts.Resume
	}
	// Claude Code creates the session file at init; the sync stats it before reusing.
	if path := ccsession.SessionPath("", s.opts.Cwd, id); s.opts.Cwd != "" {
		if _, err := os.Stat(path); err != nil {
			_ = os.MkdirAll(filepath.Dir(path), 0o755)
			_ = os.WriteFile(path, nil, 0o644)
		}
	}
	return map[string]any{"type": "system", "subtype": "init", "session_id": id}
}

// ccSession is the Claude Code session a spawn ran, as initFrame reports it.
func ccSession(s *spawn) string { return str(initFrame(s, "")["session_id"]) }

var echoSeq atomic.Int64

// assistantEcho is the completed assistant message Claude Code echoes after a
// stream, with the record uuid the recording pins the step to.
func assistantEcho(id string, content ...any) map[string]any {
	return map[string]any{"type": "assistant", "parent_tool_use_id": nil, "uuid": fmt.Sprintf("echo-%d", echoSeq.Add(1)),
		"message": map[string]any{"id": id, "model": "claude-haiku-4-5", "content": content}}
}

func textReplyFrames(text string) []any {
	return []any{
		cev(`{"type":"message_start","message":{"id":"msg_text","usage":{}}}`),
		cev(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		cev(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + jsonString(text) + `}}`),
		// Claude Code echoes the completed block before closing it.
		assistantEcho("msg_text", map[string]any{"type": "text", "text": text}),
		cev(`{"type":"content_block_stop","index":0}`),
		cev(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{}}`),
		cev(`{"type":"message_stop"}`),
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func resultFrame(text string) map[string]any {
	return map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": text}
}

// answers is a script: init, a text reply, a result, a clean exit.
func answers(id, text string) func(*spawn) {
	return func(s *spawn) {
		s.client.emit(initFrame(s, id))
		s.client.emit(textReplyFrames(text)...)
		s.client.emit(resultFrame(text))
		s.client.exit(0, "")
	}
}

// answersPrompt is answers that waits for the prompt, as Claude Code does. A test that
// reads the prompt needs it: a process that answers and exits first can end the query
// before the writer gets to the prompt, and then nothing is ever written.
func answersPrompt(id, text string) func(*spawn) {
	return func(s *spawn) {
		var once sync.Once
		s.client.mu.Lock()
		s.client.onWrite = func(ccproto.UserMessage) error {
			once.Do(func() { answers(id, text)(s) })
			return nil
		}
		s.client.mu.Unlock()
	}
}

// parksOnTool is a script: init, then a tool call the caller completes later.
func parksOnTool(id, toolCallID string) func(*spawn) {
	return func(s *spawn) {
		s.client.emit(initFrame(s, id))
		s.client.emit(toolUseFrames(toolCallID)...)
	}
}

// finish ends a parked process the way Claude Code does after its last result.
func finish(s *spawn, text string) {
	s.client.emit(resultFrame(text))
	s.client.exit(0, "")
}

var clock = 0

func nextTimestamp() int { clock++; return clock }

func userMsg(text string) map[string]any {
	return map[string]any{"role": "user", "content": text, "timestamp": nextTimestamp()}
}

func assistantMsg(content []any, stopReason string) map[string]any {
	return map[string]any{
		"role": "assistant", "content": content, "api": "claude-bridge", "provider": "claude-bridge", "model": "claude-bridge/opus",
		"usage": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0,
			"cost": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}},
		"stopReason": stopReason, "timestamp": nextTimestamp(),
	}
}

func sayMsg(text string) map[string]any {
	return assistantMsg([]any{map[string]any{"type": "text", "text": text}}, "stop")
}

func toolCallMsg(id string) map[string]any {
	return assistantMsg([]any{map[string]any{"type": "toolCall", "id": id, "name": "read", "arguments": map[string]any{"path": "a"}}}, "toolUse")
}

func toolResultMsg(id string) map[string]any {
	return map[string]any{"role": "toolResult", "toolCallId": id, "toolName": "read", "isError": false, "timestamp": nextTimestamp(),
		"content": []any{map[string]any{"type": "text", "text": "file"}}}
}

func msgs(m ...map[string]any) []map[string]any { return m }

var readTool = map[string]any{"name": "read", "description": "Read a file", "parameters": map[string]any{
	"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []any{"path"}}}

// finalOf waits for the stream's terminal message.
func finalOf(t *testing.T, s *sdk.ModelEventStream) map[string]any {
	t.Helper()
	done := make(chan map[string]any, 1)
	go func() { done <- s.Result() }()
	return receive(t, done, "the stream to end")
}

// eventsOf collects the events up to the terminal one.
func eventsOf(t *testing.T, s *sdk.ModelEventStream) []map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var events []map[string]any
	for e := range s.Events(ctx) {
		events = append(events, e)
	}
	if ctx.Err() != nil {
		t.Fatal("the stream never ended")
	}
	return events
}

func replyText(message map[string]any) string {
	var sb strings.Builder
	for _, blk := range list(message["content"]) {
		if b := obj(blk); b["type"] == "text" {
			sb.WriteString(str(b["text"]))
		}
	}
	return sb.String()
}

// firstPrompt is the text of the first user message written to the process.
func firstPrompt(t *testing.T, s *spawn) string {
	t.Helper()
	waitFor(t, "the prompt to be written", func() bool { return len(s.client.writes()) > 0 })
	blocks, _ := s.client.writes()[0].Content.([]any)
	return str(obj(blocks[0])["text"])
}

// inlinePrompt is the prompt the sync wrote into s's session file for Claude Code to
// resume (pi-claude-bridge #274): the file's last user record, with nothing sent on stdin.
func (h *providerHarness) inlinePrompt(s *spawn) string {
	h.t.Helper()
	if !s.opts.ResumeInterruptedTurn || len(s.client.writes()) != 0 {
		h.t.Fatalf("not an inline resume: ResumeInterruptedTurn=%t, stdin writes=%d", s.opts.ResumeInterruptedTurn, len(s.client.writes()))
	}
	data, err := os.ReadFile(h.sessionFile(s.opts.Resume, s.opts.Cwd))
	if err != nil {
		h.t.Fatal(err)
	}
	prompt := ""
	for line := range strings.Lines(string(data)) {
		var record struct {
			Type    string
			Message struct{ Content any }
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Type == "user" {
			prompt, _ = record.Message.Content.(string)
		}
	}
	return prompt
}

// sessionFile is where Claude Code's session id lives for cwd.
func (h *providerHarness) sessionFile(id, cwd string) string {
	return ccsession.SessionPath(h.claudeDir, cwd, id)
}

// mcpCall is Claude Code calling pi tool name over the spawn's SDK MCP server.
type spawnMcp struct{ s *spawn }

func (m spawnMcp) Handle(ctx context.Context, msg json.RawMessage) (json.RawMessage, bool, error) {
	return m.s.handlers.OnMcpMessage(ctx, "custom-tools", msg)
}

// --- the options handed to Spawn ---

// TestStreamSimpleBuildsProviderOptions asserts the Options reproduce the Node SDK's
// recorded argv, filtered env and initialize frame for the same inputs
// (internal/ccproto/testdata/sdk-argv-snapshot.json, entry "provider").
func TestStreamSimpleBuildsProviderOptions(t *testing.T) {
	h := newProviderHarness(t, func(d *Deps) { d.Config.Provider.ForceTwoHundredK = []string{"claude-opus-5-5"} })
	cwd := t.TempDir()
	h.host.cwd, h.host.sessionID = cwd, "pi-options"
	h.b.OnSessionStart(h.host, "startup", "")
	h.script(answers("cc-options", "ok"))
	model := map[string]any{"api": "anthropic-messages", "provider": "anthropic", "id": "claude-opus-5-5"}

	stream, err := h.b.StreamSimple(context.Background(), h.host, model,
		map[string]any{"systemPrompt": "APPEND", "messages": msgs(userMsg("hi")), "tools": []any{readTool}},
		map[string]any{"sessionId": "pi-options", "reasoning": "high"})
	if err != nil {
		t.Fatal(err)
	}
	finalOf(t, stream)

	got := h.lastSpawn().opts
	opus := "claude-opus-5-5"
	summarized := "summarized"
	want := ccproto.Options{
		Executable: h.exe, Cwd: cwd, Effort: "high", Tools: []string{}, ToolsSet: true, PermissionMode: "bypassPermissions",
		IncludePartialMessages: true, SettingSourcesSet: true, SettingSources: []string{"user"},
		Settings: map[string]any{
			"autoMemoryEnabled": false, "includeGitInstructions": false, "outputStyle": "default",
			"claudeMdExcludes": []string{"**/CLAUDE.md", "**/AGENTS.md", "**/.claude/rules/**"},
		},
		SDKMcpServers: []string{"custom-tools"}, AppendSystemPrompt: "APPEND",
		ExtraArgs: []ccproto.ExtraArg{{Key: "model", Value: &opus}, {Key: "replay-user-messages"}, {Key: "strict-mcp-config"}, {Key: "thinking-display", Value: &summarized}},
		// A clean start names the session the sync minted.
		SessionID: got.SessionID,
	}
	if !uuidPattern.MatchString(got.SessionID) {
		t.Fatalf("a clean start must name its session: %q", got.SessionID)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("options\n got  %+v\n want %+v", got, want)
	}

	raw, err := os.ReadFile("../ccproto/testdata/sdk-argv-snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		Name       string
		Argv       []string
		Env        map[string]string
		Initialize json.RawMessage
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	var snap *struct {
		Name       string
		Argv       []string
		Env        map[string]string
		Initialize json.RawMessage
	}
	for i := range entries {
		if entries[i].Name == "provider" {
			snap = &entries[i]
		}
	}
	if snap == nil {
		t.Fatal("no provider entry in the snapshot")
	}
	argv := ccproto.BuildArgs(got)
	// settingSources:["user"] postdates the snapshot (pi-claude-bridge #198); the want above pins it.
	argv = slices.DeleteFunc(argv, func(a string) bool { return a == "--setting-sources=user" || strings.HasPrefix(a, "--session-id=") })
	if len(argv) != len(snap.Argv) {
		t.Fatalf("argv\n got  %q\n want %q", argv, snap.Argv)
	}
	for i, w := range snap.Argv {
		if i > 0 && snap.Argv[i-1] == "--settings" {
			var a map[string]any
			var b any
			if json.Unmarshal([]byte(argv[i]), &a) != nil || json.Unmarshal([]byte(w), &b) != nil {
				t.Fatalf("--settings: got %s want %s", argv[i], w)
			}
			// outputStyle postdates the snapshot (pi-claude-bridge 5c4a268); TestStreamSimpleBuildsProviderOptions pins it above.
			delete(a, "outputStyle")
			if !reflect.DeepEqual(any(a), b) {
				t.Errorf("--settings: got %s want %s", argv[i], w)
			}
		} else if argv[i] != w {
			t.Errorf("argv[%d] = %q, want %q", i, argv[i], w)
		}
	}
	env := map[string]string{}
	for _, kv := range ccproto.BuildEnv(nil, got) {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	// The recorder builds env without process.env, where the TypeScript bridge sets this one.
	delete(env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC")
	for _, k := range ccproto.EnvAddedAfterSnapshot {
		delete(env, k)
	}
	if !reflect.DeepEqual(env, snap.Env) {
		t.Errorf("env\n got  %v\n want %v", env, snap.Env)
	}
	var wantInit bytes.Buffer
	if err := json.Compact(&wantInit, snap.Initialize); err != nil {
		t.Fatal(err)
	}
	if init := ccproto.BuildInitialize(got, "<id>"); !bytes.Equal(init, wantInit.Bytes()) {
		t.Errorf("initialize\n got  %s\n want %s", init, wantInit.Bytes())
	}
}

func TestStreamSimpleOptionsVariants(t *testing.T) {
	t.Run("strictMcpConfig false drops the flag, no tools means no SDK MCP server, no effort means no thinking display", func(t *testing.T) {
		off := false
		h := newProviderHarness(t, func(d *Deps) { d.Config.Provider.StrictMcpConfig = &off })
		h.script(answers("cc-variants", "ok"))
		finalOf(t, h.call(context.Background(), "pi-variants", msgs(userMsg("hi"))))
		o := h.lastSpawn().opts
		for _, a := range o.ExtraArgs {
			if a.Key == "strict-mcp-config" || a.Key == "thinking-display" {
				t.Fatalf("unexpected extra arg %s", a.Key)
			}
		}
		if o.SDKMcpServers != nil || o.Effort != "" || h.lastSpawn().handlers.OnMcpMessage != nil {
			t.Fatalf("options = %+v", o)
		}
	})
	t.Run("webTools hands Claude Code its web tools, and only the ones pi offers", func(t *testing.T) {
		h := newProviderHarness(t, webToolsOn)
		h.script(answers("cc-web", "ok"))
		finalOf(t, h.call(context.Background(), "pi-web", msgs(userMsg("hi")), readTool, webFetchTool))
		if o := h.lastSpawn().opts; !o.ToolsSet || !reflect.DeepEqual(o.Tools, []string{"WebFetch"}) {
			t.Fatalf("tools = %v (set=%t)", o.Tools, o.ToolsSet)
		}
	})
	t.Run("the session the sync resumes is passed to Claude Code", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(answers("cc-first", "one"))
		finalOf(t, h.call(context.Background(), "pi-resume", msgs(userMsg("hi"))))
		first := ccSession(h.lastSpawn())
		h.script(answers("cc-second", "two"))
		finalOf(t, h.call(context.Background(), "pi-resume", msgs(userMsg("hi"), sayMsg("one"), userMsg("again"))))
		if got := h.lastSpawn().opts; got.Resume != first || got.SessionID != "" || got.ForkSession {
			t.Fatalf("an unchanged history reuses the session: %+v", got)
		}
	})
	t.Run("debug adds the CLI debug file and forwards stderr lines into the bridge log", func(t *testing.T) {
		h := newProviderHarness(t, func(d *Deps) { d.Debug = true })
		h.script(answers("cc-debug", "ok"))
		finalOf(t, h.call(context.Background(), "pi-debug", msgs(userMsg("hi"))))
		s := h.lastSpawn()
		if s.opts.DebugFile == "" {
			t.Fatal("no debug file")
		}
		s.handlers.OnStderr("first line\r\nsecond line\n")
		log := readDebugLog(t, h.agentDir)
		if !strings.Contains(log, "[cli-stderr provider#1] first line") || !strings.Contains(log, "[cli-stderr provider#1] second line") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("a model whose id carries the long-context policy is sent with it", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(answers("cc-long", "ok"))
		model := map[string]any{"api": "anthropic-messages", "provider": "anthropic", "id": "claude-opus-5-5"}
		stream, _ := h.b.StreamSimple(context.Background(), h.host, model, map[string]any{"messages": msgs(userMsg("hi"))}, map[string]any{"sessionId": "pi-long"})
		finalOf(t, stream)
		if v := h.lastSpawn().opts.ExtraArgs[0].Value; v == nil || *v != "claude-opus-5-5[1m]" {
			t.Fatalf("model arg = %v", v)
		}
	})
}

// --- tool results ---

func TestStreamSimpleDeliversAToolResultToItsParkedQuery(t *testing.T) {
	h := newProviderHarness(t, nil)
	h.script(parksOnTool("cc-deliver", "toolu_1"))
	first := h.call(context.Background(), "pi-deliver", msgs(userMsg("read a")), readTool)
	if got := finalOf(t, first); got["stopReason"] != "toolUse" {
		t.Fatalf("first turn = %v", got["stopReason"])
	}
	s := h.lastSpawn()
	q := h.liveFor("pi-deliver")
	reply := callTool(context.Background(), spawnMcp{s}, "read", "toolu_1")
	waitParked(t, q, 1)

	history := msgs(userMsg("read a"), toolCallMsg("toolu_1"), toolResultMsg("toolu_1"))
	second := h.call(context.Background(), "pi-deliver", history, readTool)
	if got := receive(t, reply, "the tool reply"); got.Text != "file" || got.IsError {
		t.Fatalf("handler reply = %+v", got)
	}
	s.client.emit(toolResultEcho("toolu_1"))
	s.client.emit(textReplyFrames("done")...)
	finish(s, "done")
	if got := finalOf(t, second); replyText(got) != "done" {
		t.Fatalf("second turn = %v", got)
	}
	if len(h.spawns()) != 1 {
		t.Fatalf("spawns = %d, the result must not start a query", len(h.spawns()))
	}
	h.waitLive(0)
	if st := h.b.sessionStateFor("pi-deliver"); st == nil || st.CCSessionID != ccSession(s) {
		t.Fatalf("mirror = %+v", st)
	}
}

// --- unit-orphan-result-after-restart.mjs ---

func TestOrphanResultThroughTheProvider(t *testing.T) {
	// abortParked parks a query on a tool call and aborts it, as a user abort during a tool does.
	abortParked := func(t *testing.T, h *providerHarness, session, toolCallID string, ctx context.Context, cancel context.CancelFunc) {
		h.script(parksOnTool("cc-"+session, toolCallID))
		first := h.call(ctx, session, msgs(userMsg("read a")), readTool)
		finalOf(t, first)
		cancel()
		h.waitLive(0)
	}

	t.Run("after a restart, starts a fresh query that answers the turn", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(answers("cc-resumed", "answer after restart"))
		reply := finalOf(t, h.call(context.Background(), "pi-restarted", msgs(userMsg("read a"), toolCallMsg("toolu_1"), toolResultMsg("toolu_1"))))
		if len(h.spawns()) != 1 {
			t.Fatalf("spawns = %d, the result carries the turn into a fresh query", len(h.spawns()))
		}
		if got := h.inlinePrompt(h.lastSpawn()); !strings.Contains(got, "interrupted and resumed") {
			t.Fatalf("prompt = %q", got)
		}
		if replyText(reply) != "answer after restart" {
			t.Fatalf("reply = %q", replyText(reply))
		}
	})

	t.Run("after compaction rewrote the history, tells Claude Code its context was compacted", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.b.markRebuildForSession("pi-compacted", "session_compact:overflow")
		h.script(answers("cc-rebuilt", "continued"))
		finalOf(t, h.call(context.Background(), "pi-compacted", msgs(userMsg("read a"), toolCallMsg("toolu_7"), toolResultMsg("toolu_7"))))
		if len(h.spawns()) != 1 {
			t.Fatalf("spawns = %d", len(h.spawns()))
		}
		if got := h.inlinePrompt(h.lastSpawn()); !strings.Contains(got, "context was compacted") {
			t.Fatalf("prompt = %q", got)
		}
		if h.b.historyRewrittenFor("pi-compacted") {
			t.Fatal("the query consumed the session's mark")
		}
	})

	t.Run("after an abort, ends the turn without a query", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		abortParked(t, h, "pi-aborted", "toolu_2", ctx, cancel)

		// pi calls back with the run's context, which the abort left cancelled.
		reply := finalOf(t, h.call(ctx, "pi-aborted", msgs(userMsg("read a"), toolCallMsg("toolu_2"), toolResultMsg("toolu_2"))))
		if len(h.spawns()) != 1 {
			t.Fatalf("spawns = %d, no query starts for the orphaned result", len(h.spawns()))
		}
		if replyText(reply) != "" || reply["stopReason"] != "stop" {
			t.Fatalf("the turn ends empty, as before: %v", reply)
		}
	})

	t.Run("a session aborted earlier still resumes a later retry ending at a tool result", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		abortParked(t, h, "pi-retry", "toolu_5", ctx, cancel)

		// A later run (fresh context) retries after an overflow or quota error, with
		// history ending at a tool result no query is parked on.
		h.script(answers("cc-retry", "resumed"))
		reply := finalOf(t, h.call(context.Background(), "pi-retry", msgs(userMsg("read b"), toolCallMsg("toolu_6"), toolResultMsg("toolu_6"))))
		if len(h.spawns()) != 2 || replyText(reply) != "resumed" {
			t.Fatalf("spawns = %d reply = %q", len(h.spawns()), replyText(reply))
		}
	})

	t.Run("a parked query that fails resumes on pi's retry, even after an earlier abort (#192)", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		abortParked(t, h, "pi-failed", "toolu_8", ctx, cancel)

		// The query parks on a tool call, then fails (a quota error) once its result arrives.
		h.script(parksOnTool("cc-failing", "toolu_9"))
		ask := userMsg("read b")
		parked := finalOf(t, h.call(context.Background(), "pi-failed", msgs(ask), readTool))
		if parked["stopReason"] != "toolUse" {
			t.Fatalf("parked turn = %v", parked["stopReason"])
		}
		failing := h.lastSpawn()
		reply := callTool(context.Background(), spawnMcp{failing}, "read", "toolu_9")
		waitParked(t, h.liveFor("pi-failed"), 1)
		history := msgs(ask, parked, toolResultMsg("toolu_9"))
		failed := h.call(context.Background(), "pi-failed", history, readTool)
		receive(t, reply, "the tool reply")
		failing.client.exit(1, "rate limit (five_hour)")
		if got := finalOf(t, failed); got["stopReason"] != "error" {
			t.Fatalf("failing turn = %v", got["stopReason"])
		}
		h.waitLive(0)

		// pi retries the same history on a fresh context.
		h.script(answers("cc-retry", "answer after retry"))
		retry := finalOf(t, h.call(context.Background(), "pi-failed", history, readTool))
		if len(h.spawns()) != 3 || replyText(retry) != "answer after retry" {
			t.Fatalf("spawns = %d reply = %q", len(h.spawns()), replyText(retry))
		}
	})

	t.Run("an abort in one session does not orphan another session's resumed result", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		abortParked(t, h, "pi-other", "toolu_3", ctx, cancel)

		h.script(answers("cc-mine", "mine"))
		reply := finalOf(t, h.call(context.Background(), "pi-mine", msgs(userMsg("read a"), toolCallMsg("toolu_4"), toolResultMsg("toolu_4"))))
		if len(h.spawns()) != 2 || replyText(reply) != "mine" {
			t.Fatalf("spawns = %d reply = %q", len(h.spawns()), replyText(reply))
		}
	})
}

// --- unit-cross-session-turns.mjs ---

func TestCrossSessionConversationIsolation(t *testing.T) {
	const P, C = "pi-parent", "pi-child"

	t.Run("a foreground child in the parent's first turn cannot claim the parent's conversation", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		u1, a1, tr1, a2, u2 := userMsg("research X"), toolCallMsg("toolu_P1"), toolResultMsg("toolu_P1"), sayMsg("parent answer"), userMsg("now fix it")

		// The parent's first turn stays open until the child below has run, so the
		// child's completion lands inside the parent's turn.
		h.script(parksOnTool("cc-P", "toolu_P1"))
		p1 := h.call(context.Background(), P, msgs(u1), readTool)
		parent := h.lastSpawn()
		if got := finalOf(t, p1); got["stopReason"] != "toolUse" {
			t.Fatalf("parent turn 1 = %v", got["stopReason"])
		}
		h.script(answers("cc-C", "child answer"))
		finalOf(t, h.call(context.Background(), C, msgs(userMsg("child task"))))

		// pi delivers the parent's tool result into its parked query, which echoes it.
		reply := callTool(context.Background(), spawnMcp{parent}, "read", "toolu_P1")
		waitParked(t, h.liveFor(P), 1)
		p1b := h.call(context.Background(), P, msgs(u1, a1, tr1), readTool)
		receive(t, reply, "the tool reply")
		parent.client.emit(toolResultEcho("toolu_P1"))
		parent.client.emit(textReplyFrames("parent answer")...)
		finish(parent, "parent answer")
		finalOf(t, p1b)
		h.waitLive(0)

		h.script(answers("cc-P2", "ok"))
		finalOf(t, h.call(context.Background(), P, msgs(u1, a1, tr1, a2, u2)))
		if got := h.lastSpawn().opts.Resume; got != ccSession(parent) {
			t.Fatalf("the parent's turn 2 resumes %q, want its own conversation %s", got, ccSession(parent))
		}
	})

	t.Run("a background child finishing after the parent leaves the parent's conversation in place", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		u1, a2, u2 := userMsg("research X"), sayMsg("parent answer"), userMsg("now fix it")

		h.script(answers("cc-P", "parent answer"))
		finalOf(t, h.call(context.Background(), P, msgs(u1)))
		parentCC := ccSession(h.lastSpawn())
		if st := h.b.sessionStateFor(P); st == nil || st.CCSessionID != parentCC {
			t.Fatalf("mirror = %+v", st)
		}

		// A background child starts and parks; the parent proceeds without it.
		h.script(func(s *spawn) { s.client.emit(initFrame(s, "cc-C")) })
		child := h.call(context.Background(), C, msgs(userMsg("child task")))
		childProc := h.lastSpawn()

		h.script(answers("cc-P2", "ok"))
		finalOf(t, h.call(context.Background(), P, msgs(u1, a2, u2)))
		if got := h.lastSpawn().opts.Resume; got != parentCC {
			t.Fatalf("the parent keeps resuming its own conversation, got %q", got)
		}
		parentCC2 := ccSession(h.lastSpawn())

		childProc.client.emit(textReplyFrames("child answer")...)
		finish(childProc, "child answer")
		finalOf(t, child)
		h.waitLive(0)

		if st := h.b.sessionStateFor(P); st == nil || st.CCSessionID != parentCC2 {
			t.Fatalf("the child's completion reassigned the parent's conversation: %+v", st)
		}
		if st := h.b.sessionStateFor(C); st == nil || st.CCSessionID != ccSession(childProc) {
			t.Fatalf("the child keeps its own conversation, tagged with its session: %+v", st)
		}
	})

	t.Run("a parent error followed by a child turn does not hand the child the parent's conversation", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		u1, a2, u2 := userMsg("research X"), sayMsg("parent answer"), userMsg("now fix it")

		h.script(answers("cc-P", "parent answer"))
		finalOf(t, h.call(context.Background(), P, msgs(u1)))
		parentCC := ccSession(h.lastSpawn())
		h.script(answers("cc-C", "child answer"))
		finalOf(t, h.call(context.Background(), C, msgs(userMsg("child task"))))
		h.script(answers("cc-P2", "ok"))
		finalOf(t, h.call(context.Background(), P, msgs(u1, a2, u2)))
		if got := h.lastSpawn().opts.Resume; got != parentCC {
			t.Fatalf("the parent resumes %q after a child ran while it backed off", got)
		}
	})
}

// --- unit-rate-limit.mjs ---

func TestRateLimitEventsAreReportedOnTheCallThatOwnsTheStream(t *testing.T) {
	h := newProviderHarness(t, func(d *Deps) { d.Debug = true })
	usage := func(u float64) map[string]any {
		return map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{
			"status": "allowed", "rateLimitType": "five_hour",
			"unifiedWindows": map[string]any{"five_hour": map[string]any{"utilization": u, "resetsAt": 1789770600}},
		}}
	}
	header := func(v string) string { return `"` + rateLimitHeaderPrefix + `-5h-utilization":"` + v + `"` }

	h.script(func(s *spawn) {
		s.client.emit(initFrame(s, "cc-rate-limit"))
		s.client.emit(toolUseFrames("toolu_1")...)
		// Claude Code reports usage after message_stop, once the tool call has ended the stream.
		s.client.emit(usage(0.05), usage(0.1))
	})
	t.Run("reports each event before the next event of the call that owns the stream", func(t *testing.T) {
		first := h.call(context.Background(), "pi-rate-limit", msgs(userMsg("go")), readTool)
		finalOf(t, first)
		proc := h.lastSpawn()
		q := h.liveFor("pi-rate-limit")
		waitFor(t, "the newest event to be held", func() bool {
			q.mu.Lock()
			defer q.mu.Unlock()
			return q.heldRateLimit != nil && q.heldRateLimit.UnifiedWindows["five_hour"].Utilization != nil && *q.heldRateLimit.UnifiedWindows["five_hour"].Utilization == 0.1
		})
		if strings.Contains(readDebugLog(t, h.agentDir), "rate limit: headers") {
			t.Fatal("a call whose stream has ended hears nothing")
		}

		history := msgs(userMsg("go"), toolCallMsg("toolu_1"), toolResultMsg("toolu_1"))
		second := h.call(context.Background(), "pi-rate-limit", history, readTool)
		proc.client.emit(textReplyFrames("done")...)
		proc.client.emit(usage(0.2), resultFrame("done"))
		proc.client.exit(0, "")
		events := eventsOf(t, second)

		log := readDebugLog(t, h.agentDir)
		if strings.Contains(log, header("0.05")) {
			t.Fatalf("a newer event replaces a held one:\n%s", log)
		}
		i1, i2 := strings.Index(log, header("0.1")), strings.Index(log, header("0.2"))
		if i1 < 0 || i2 < i1 || strings.Count(log, "rate limit: headers") != 2 {
			t.Fatalf("the latest held event precedes the next call's first event, then the open stream's own:\n%s", log)
		}
		if got := eventTypes(events); got[len(got)-2] != "text_end" || got[len(got)-1] != "done" {
			t.Fatalf("events = %v", got)
		}
	})
}

// --- unit-finalized-immutable.mjs (the teardown of a turn still streaming) ---

func TestATurnStillStreamingThroughTheProvider(t *testing.T) {
	steerTurn := []any{
		map[string]any{"type": "user", "parent_tool_use_id": nil, "isReplay": true, "uuid": "steer", "message": map[string]any{"role": "user", "content": "steer"}},
		cev(`{"type":"message_start","message":{"id":"msg_steer","usage":{}}}`),
		cev(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{}}`),
		successFrame(),
	}
	cases := []struct {
		name       string
		end        func(*spawn, context.CancelFunc)
		stopReason string
	}{
		{"an abort", func(_ *spawn, cancel context.CancelFunc) { cancel() }, "aborted"},
		{"an SDK exception", func(s *spawn, _ context.CancelFunc) { s.client.exit(1, "CLI exited") }, "error"},
		{"an error result", func(s *spawn, _ context.CancelFunc) {
			s.client.emit(errorResultFrame())
			s.client.emit(steerTurn...)
			s.client.exit(0, "")
		}, "error"},
	}
	// streaming parks a query mid-text and waits until its text block is open.
	streaming := func(t *testing.T, h *providerHarness, session string, ctx context.Context, messages []map[string]any) (*sdk.ModelEventStream, *spawn) {
		h.script(func(s *spawn) {
			s.client.emit(initFrame(s, "cc-finalized"))
			s.client.emit(textStartFrames()...)
		})
		stream := h.call(ctx, session, messages, readTool)
		q := h.liveFor(session)
		waitFor(t, "the text block", func() bool {
			q.mu.Lock()
			defer q.mu.Unlock()
			return q.turnOutput != nil && len(list(q.turnOutput["content"])) > 0
		})
		return stream, h.lastSpawn()
	}
	for _, c := range cases {
		t.Run("reports "+c.name, func(t *testing.T) {
			h := newProviderHarness(t, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream, proc := streaming(t, h, "pi-streaming", ctx, msgs(userMsg("go")))
			c.end(proc, cancel)
			reply := finalOf(t, stream)
			h.waitLive(0)
			if reply["stopReason"] != c.stopReason || reply["errorMessage"] == nil || reply["errorMessage"] == "" {
				t.Fatalf("reply = %v", reply)
			}
		})
	}
	t.Run("a failing query commits its progress dirty instead of dropping the mirror", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		h.script(answers("cc-previous", "previous answer"))
		finalOf(t, h.call(context.Background(), "pi-finalized-mirror", msgs(userMsg("previous prompt"))))
		first := ccSession(h.lastSpawn())
		if st := h.b.sessionStateFor("pi-finalized-mirror"); st == nil || st.DirtyTail {
			t.Fatalf("a clean completion leaves a clean mirror: %+v", st)
		}
		messages := msgs(userMsg("previous prompt"), sayMsg("previous answer"), userMsg("go"))
		stream, proc := streaming(t, h, "pi-finalized-mirror", context.Background(), messages)
		proc.client.emit(errorResultFrame())
		proc.client.emit(steerTurn...)
		proc.client.exit(0, "")
		finalOf(t, stream)
		h.waitLive(0)
		st := h.b.sessionStateFor("pi-finalized-mirror")
		if st == nil || st.CCSessionID != first || !st.DirtyTail {
			t.Fatalf("the failed turn must keep the resumed session, dirty: %+v", st)
		}
	})
}

// --- unit-session-cwd.mjs ---

func TestStreamSimpleRunsClaudeCodeInTheCwdRegisteredAtSessionStart(t *testing.T) {
	h := newProviderHarness(t, nil)
	cwd := t.TempDir()
	h.host.cwd, h.host.sessionID = cwd, "s-web"
	h.b.OnSessionStart(h.host, "startup", "")
	h.script(answers("cc-web", "ok"))
	finalOf(t, h.call(context.Background(), "s-web", msgs(userMsg("hi"))))
	if got := h.lastSpawn().opts.Cwd; got != cwd {
		t.Fatalf("cwd = %q, want %q", got, cwd)
	}
}

// --- the provider entry itself ---

func TestStreamSimpleFailuresEndTheTurnOnTheStream(t *testing.T) {
	t.Run("a missing Claude Code binary notifies and fails the turn cleanly", func(t *testing.T) {
		h := newProviderHarness(t, func(d *Deps) {
			missing := filepath.Join(t.TempDir(), "no-such-claude")
			d.Config.Provider.PathToClaudeCodeExecutable = &missing
		})
		reply := finalOf(t, h.call(context.Background(), "pi-missing", msgs(userMsg("hi"))))
		if reply["stopReason"] != "error" || !strings.Contains(str(reply["errorMessage"]), "no-such-claude") {
			t.Fatalf("reply = %v", reply)
		}
		if n := h.host.noticeList(); len(n) != 1 || !strings.HasPrefix(n[0], "error: ") {
			t.Fatalf("notices = %v", n)
		}
		if len(h.spawns()) != 0 || len(h.b.liveContexts()) != 0 {
			t.Fatal("nothing may start or stay claimed")
		}
	})

	t.Run("no claude on PATH is reported the same way", func(t *testing.T) {
		h := newProviderHarness(t, func(d *Deps) { d.Config.Provider.PathToClaudeCodeExecutable = nil })
		t.Setenv("PATH", t.TempDir())
		reply := finalOf(t, h.call(context.Background(), "pi-nopath", msgs(userMsg("hi"))))
		if reply["stopReason"] != "error" || !strings.Contains(str(reply["errorMessage"]), "claude executable not found on PATH") {
			t.Fatalf("reply = %v", reply)
		}
	})

	t.Run("an older binary gives one notice, once per process, and the query continues", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		old := writeStubClaude(t, "2.1.100")
		h.b.deps.Config.Provider.PathToClaudeCodeExecutable = &old
		h.script(answers("cc-old-1", "one"))
		finalOf(t, h.call(context.Background(), "pi-old", msgs(userMsg("hi"))))
		h.script(answers("cc-old-2", "two"))
		finalOf(t, h.call(context.Background(), "pi-old", msgs(userMsg("hi"), sayMsg("one"), userMsg("again"))))
		n := h.host.noticeList()
		if len(n) != 1 || !strings.HasPrefix(n[0], "warning: Claude Code 2.1.100 is older than the supported "+ccproto.MinVersion) {
			t.Fatalf("notices = %v", n)
		}
		if len(h.spawns()) != 2 || h.spawns()[0].opts.Executable != old {
			t.Fatalf("spawns = %d", len(h.spawns()))
		}
	})

	t.Run("an abort stops the version probe, ends the turn as aborted and leaves nothing cached", func(t *testing.T) {
		slow := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		h := newProviderHarness(t, func(d *Deps) { d.Config.Provider.PathToClaudeCodeExecutable = &slow })
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		start := time.Now()
		reply := finalOf(t, h.call(ctx, "pi-probe", msgs(userMsg("hi"))))
		if reply["stopReason"] != "aborted" || time.Since(start) > 3*time.Second {
			t.Fatalf("reply = %v after %s", reply, time.Since(start))
		}
		h.b.mu.Lock()
		cached := h.b.executable
		h.b.mu.Unlock()
		if cached != "" || len(h.host.noticeList()) != 0 || len(h.spawns()) != 0 {
			t.Fatalf("cached %q, notices %v, spawns %d", cached, h.host.noticeList(), len(h.spawns()))
		}
	})

	t.Run("a Spawn failure fails the turn and leaves nothing claimed", func(t *testing.T) {
		h := newProviderHarness(t, func(d *Deps) {
			d.Spawn = func(context.Context, ccproto.Options, ccproto.Handlers) (ccproto.Client, error) {
				return nil, errors.New("exec format error")
			}
		})
		reply := finalOf(t, h.call(context.Background(), "pi-spawn", msgs(userMsg("hi"))))
		if reply["stopReason"] != "error" || !strings.Contains(str(reply["errorMessage"]), "exec format error") || len(h.b.liveContexts()) != 0 {
			t.Fatalf("reply = %v", reply)
		}
	})

	t.Run("a conversion error becomes the turn's error event", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		history := msgs(userMsg("one"), assistantMsg([]any{map[string]any{"type": "toolCall", "id": "t1", "name": "mcp__custom-tools__read", "arguments": map[string]any{}}}, "toolUse"), toolResultMsg("t1"), userMsg("two"))
		reply := finalOf(t, h.call(context.Background(), "pi-convert", history))
		if reply["stopReason"] != "error" || len(h.spawns()) != 0 {
			t.Fatalf("reply = %v", reply)
		}
	})

	t.Run("a panic in bridge code becomes one error event", func(t *testing.T) {
		h := newProviderHarness(t, func(d *Deps) { d.Config.StartupNoticeShown = ""; d.Config.Provider.Plan = nil })
		h.host.mode = "tui"
		stream, err := h.b.StreamSimple(context.Background(), panickingHost{h.host}, testModel, map[string]any{"messages": msgs(userMsg("hi"))}, nil)
		if err != nil {
			t.Fatal(err)
		}
		events := eventsOf(t, stream)
		if len(events) != 1 || events[0]["type"] != "error" || !strings.Contains(str(obj(events[0]["error"])["errorMessage"]), "claude bridge internal error: host exploded") {
			t.Fatalf("events = %v", events)
		}
	})

	t.Run("a cacheRetention none call is routed to the isolated query", func(t *testing.T) {
		h := newProviderHarness(t, func(d *Deps) { d.Debug = true })
		h.script(replies("the summary"))
		stream, _ := h.b.StreamSimple(context.Background(), h.host, testModel, map[string]any{"messages": msgs(userMsg("summarize"))}, map[string]any{"cacheRetention": "none"})
		reply := finalOf(t, stream)
		if content, _ := reply["content"].([]any); reply["stopReason"] != "stop" || len(content) != 1 || obj(content[0])["text"] != "the summary" {
			t.Fatalf("reply = %v", reply)
		}
		if spawns := h.spawns(); len(spawns) != 1 || !spawns[0].opts.NoSessionPersistence {
			t.Fatalf("spawns = %v", spawns)
		}
		// The TypeScript tags this process compact-summary (index.ts:611): CLI log names and [cli-stderr] lines carry it.
		if f := h.lastSpawn().opts.DebugFile; !strings.Contains(filepath.Base(f), "-compact-summary-1.log") {
			t.Fatalf("debug file = %q", f)
		}
	})
}

// panickingHost fails when the bridge notifies.
type panickingHost struct{ *fakeHost }

func (panickingHost) Notify(string, string) { panic("host exploded") }

// --- unit-system-prompt-provider.mjs ---

// PiG's whole prompt reaches Claude Code as PiG renders it: after Claude Code's own
// preset by default, alone with provider.systemPromptPreset off (pi-claude-bridge #262).
func TestTheWholeSystemPromptIsForwarded(t *testing.T) {
	transcript := msgs(
		map[string]any{"role": "system", "content": "", "timestamp": 0, "toolsAdded": []any{map[string]any{"name": "read", "description": "", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}},
		map[string]any{"role": "system", "content": "", "timestamp": 0, "sections": map[string]any{"preamble": "P", "tools": "T", "cwd": "/w"}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "go"}}, "timestamp": 0},
	)
	spawned := func(t *testing.T, mutate func(*Deps), sessionID string, prompt string) (*providerHarness, ccproto.Options) {
		h := newProviderHarness(t, mutate)
		h.script(answersPrompt("cc-"+sessionID, "ok"))
		piContext := map[string]any{"messages": transcript}
		if prompt != "" {
			piContext = map[string]any{"systemPrompt": prompt, "messages": msgs(userMsg("go"))}
		}
		stream, _ := h.b.StreamSimple(context.Background(), h.host, testModel, piContext, map[string]any{"sessionId": sessionID})
		if reply := finalOf(t, stream); reply["stopReason"] != "stop" {
			t.Fatalf("reply = %v", reply)
		}
		return h, h.lastSpawn().opts
	}

	t.Run("the replayed transcript prompt is the preset's append, with no hook recording it", func(t *testing.T) {
		h, o := spawned(t, nil, "pi-transcript", "")
		if o.AppendSystemPrompt != "P\n\nT\n\n/w" || o.SystemPromptSet {
			t.Fatalf("append = %q, plain = %t", o.AppendSystemPrompt, o.SystemPromptSet)
		}
		if got := firstPrompt(t, h.lastSpawn()); got != "go" {
			t.Fatalf("prompt = %q", got)
		}
		if len(o.SDKMcpServers) != 1 {
			t.Fatal("the transcript's tool set must reach the MCP server")
		}
	})

	t.Run("with the preset off it is the whole system prompt", func(t *testing.T) {
		off := false
		_, o := spawned(t, func(d *Deps) { d.Config.Provider.SystemPromptPreset = &off }, "pi-plain", "")
		if !o.SystemPromptSet || o.SystemPrompt != "P\n\nT\n\n/w" || o.AppendSystemPrompt != "" {
			t.Fatalf("plain = %t %q, append = %q", o.SystemPromptSet, o.SystemPrompt, o.AppendSystemPrompt)
		}
	})

	t.Run("a changed prompt, or the preset switched, imports the session anew", func(t *testing.T) {
		h := newProviderHarness(t, nil)
		turn := func(prompt string, history ...map[string]any) string {
			h.script(answersPrompt("cc-digest", "ok"))
			stream, _ := h.b.StreamSimple(context.Background(), h.host, testModel, map[string]any{"systemPrompt": prompt, "messages": msgs(history...)}, map[string]any{"sessionId": "pi-digest"})
			finalOf(t, stream)
			h.waitLive(0)
			return h.b.sessionStateFor("pi-digest").PromptDigest
		}
		first := turn("A", userMsg("one"))
		if same := turn("A", userMsg("one"), sayMsg("ok"), userMsg("two")); same != first {
			t.Fatal("an unchanged prompt changed the digest")
		}
		if changed := turn("B", userMsg("one"), sayMsg("ok"), userMsg("two"), sayMsg("ok"), userMsg("three")); changed == first {
			t.Fatal("a changed prompt kept the digest")
		}
		off := false
		h.b.deps.Config.Provider.SystemPromptPreset = &off
		if plain := turn("A", userMsg("one")); plain == first {
			t.Fatal("switching the preset off kept the digest")
		}
	})
}

// TestStreamSimpleHonoursAnAbortWhileClaudeCodeStarts: Claude Code that never answers
// initialize (user SessionStart hooks can take seconds) must not hold the turn past an abort.
func TestStreamSimpleHonoursAnAbortWhileClaudeCodeStarts(t *testing.T) {
	fake := newFakeClaude(t, "FAKECLAUDE_STALL_INIT=1")
	h := newProviderHarness(t, func(d *Deps) { d.Spawn = fake.spawn })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	streams := make(chan *sdk.ModelEventStream, 1)
	go func() { streams <- h.call(ctx, "pi-startup-abort", msgs(userMsg("hi"))) }()
	fake.awaitLaunch(t)
	cancel()
	stream := receive(t, streams, "StreamSimple to return after the abort")
	if reply := finalOf(t, stream); reply["stopReason"] != "aborted" || reply["errorMessage"] != "Operation aborted" {
		t.Fatalf("reply = %v", reply)
	}
	if len(h.b.liveContexts()) != 0 {
		t.Fatal("an aborted start-up left a live query behind")
	}
}

// The empty-prompt diagnostic carries the TypeScript's fields, so its diag parsers read it.
func TestEmptyPromptDiagnosticCarriesTheTypeScriptFields(t *testing.T) {
	h := newProviderHarness(t, nil)
	h.script(answers("cc-empty", "ok"))
	finalOf(t, h.call(context.Background(), "pi-empty", msgs(userMsg("hi"), sayMsg("hello"))))
	diag, err := os.ReadFile(config.DiagLogPath(h.agentDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"label":"empty_prompt"`, `"lastMsgRole":"assistant"`, `"isReentrant":false`, `"activeQueryExists":false`, `"sharedSession":`, `"messageRoles":"[0]user [1]assistant"`} {
		if !strings.Contains(string(diag), field) {
			t.Errorf("diag lacks %s:\n%s", field, diag)
		}
	}
}

// TestFastModeReachesClaudeCodeSettingsAndTogglesPerTurn pins provider.fastMode and
// SetFastMode: each turn spawns Claude Code with the mode current at that turn.
func TestFastModeReachesClaudeCodeSettingsAndTogglesPerTurn(t *testing.T) {
	on := true
	h := newProviderHarness(t, func(d *Deps) { d.Config.Provider.FastMode = &on })
	cwd := t.TempDir()
	h.host.cwd, h.host.sessionID = cwd, "pi-fast"
	h.b.OnSessionStart(h.host, "startup", "")
	model := map[string]any{"api": "anthropic-messages", "provider": "anthropic", "id": "claude-opus-5-5"}
	turn := func(id string, history ...map[string]any) any {
		h.script(answers(id, "ok"))
		stream, err := h.b.StreamSimple(context.Background(), h.host, model,
			map[string]any{"systemPrompt": "SYSTEM", "messages": msgs(history...)}, map[string]any{"sessionId": "pi-fast"})
		if err != nil {
			t.Fatal(err)
		}
		finalOf(t, stream)
		return h.lastSpawn().opts.Settings["fastMode"]
	}
	if got := turn("cc-fast-1", userMsg("hi")); got != true {
		t.Fatalf("fastMode with provider.fastMode=true = %v, want true", got)
	}
	h.b.SetFastMode(h.host, false)
	if got := turn("cc-fast-2", userMsg("hi"), sayMsg("ok"), userMsg("again")); got != nil {
		t.Fatalf("fastMode after SetFastMode(false) = %v, want absent", got)
	}
}
