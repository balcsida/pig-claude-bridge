package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/convert"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/models"
)

// IsolatedStream serves a one-off query (pi's compaction, branch-summary and
// AskClaude calls) on its own persistSession:false Claude Code process, with no
// session sync, no MCP server and no touch of the bridge's session state. tools and
// allowedTools are Claude Code's built-in tool set for the process: nil tools means
// none. ctx is the call's cancellation. A failure is the stream's one error event.
func (b *Bridge) IsolatedStream(ctx context.Context, host Host, model, piContext, options map[string]any, tag string, tools, allowedTools []string) (*sdk.ModelEventStream, error) {
	stream := sdk.CreateAssistantMessageEventStream()
	b.queries.Add(1)
	go func() {
		defer b.queries.Done()
		stream.Push(b.runIsolatedSummary(ctx, host, model, piContext, options, tag, tools, allowedTools))
	}()
	return stream, nil
}

// extractIsolatedSummaryPrompt is the lone user message's text, for calls that are
// not marked one-off and so must match the [system, user] compaction shape exactly.
func extractIsolatedSummaryPrompt(messages []map[string]any) (string, error) {
	if len(messages) != 1 || str(messages[0]["role"]) != "user" {
		roles := make([]string, len(messages))
		for i, m := range messages {
			roles[i] = str(m["role"])
		}
		return "", fmt.Errorf("isolatedStreamFn: expected exactly 1 user message, got %d (%s)", len(messages), strings.Join(roles, ","))
	}
	prompt, _ := extractUserPrompt(messages)
	if prompt == "" {
		return "", errors.New("isolatedStreamFn: summarization prompt is empty")
	}
	return prompt, nil
}

// runIsolatedSummary runs the query and returns its one terminal event. A panic
// becomes an error event, never an escape.
func (b *Bridge) runIsolatedSummary(ctx context.Context, host Host, model, piContext, options map[string]any, tag string, tools, allowedTools []string) (event map[string]any) {
	fail := func(message string) map[string]any {
		return map[string]any{"type": "error", "reason": "error", "error": newAssistantOutput(model, "", "error", message)}
	}
	aborted := func() map[string]any {
		b.debugf("compact summary: aborted")
		return map[string]any{"type": "error", "reason": "aborted", "error": newAssistantOutput(model, "", "aborted", "Operation aborted")}
	}
	defer func() {
		if r := recover(); r != nil {
			b.debugf("isolated: recovered from panic: %v\n%s", r, debug.Stack())
			event = fail(fmt.Sprintf("claude bridge internal error: %v", r))
		}
	}()

	if ctx.Err() != nil { // cancelled before it started: no Claude Code is launched
		return aborted()
	}
	// PiG delivers the summarization prompt folded into a leading system message
	// (issue #106): restore the prompt and tools fields; the prompt still reaches
	// Claude Code as its system prompt.
	piContext = convert.ToBridgeContext(piContext)
	messages := messagesOf(piContext)

	// Any one-off summarizer call (cacheRetention "none") may appear in a future pi
	// release, so route on the marker; other calls must match the compaction shape.
	var promptText string
	if str(options["cacheRetention"]) == "none" {
		promptText, _ = extractUserPrompt(messages)
		if promptText == "" {
			return fail("runIsolatedSummary: one-off summary without a user prompt (last message is not user?)")
		}
	} else {
		var err error
		if promptText, err = extractIsolatedSummaryPrompt(messages); err != nil {
			return fail(err.Error())
		}
	}
	exe, err := b.resolveExecutable(ctx, host)
	if err != nil {
		if ctx.Err() != nil {
			return aborted()
		}
		return fail(err.Error())
	}
	// D7: the most recent pending summary stands for the TypeScript's per-signal lookup.
	owner, ok := b.summarySessionFor()
	if !ok {
		owner = str(options["sessionId"])
	}
	cwd := b.sessionCwdFor(owner)
	cliModel := models.ClaudeCodeModelID(str(model["id"]), b.longContext)
	effort := effortForReasoning(model, options["reasoning"])
	thinkingOff := thinkingDisabledForReasoning(model, options["reasoning"])
	b.debugf("compact summary: spawn model=%s registeredModel=%v effort=%s thinkingDisabled=%t promptLen=%d", cliModel, model["id"], orDefault(effort), thinkingOff, len([]rune(promptText)))

	if tools == nil {
		tools = []string{}
	}
	env, err := providerEnv(options)
	if err != nil {
		return fail(err.Error())
	}
	debugFile, onStderr := b.cliDebugOptions(tag)
	opts := ccproto.Options{
		Executable: exe, Cwd: cwd, Env: env, Model: cliModel, Effort: effort, ThinkingDisabled: thinkingOff, MaxTurns: 1,
		Tools: tools, ToolsSet: true, AllowedTools: allowedTools,
		// User settings as on the provider path (auth through env and apiKeyHelper, model
		// routing), but none of the user's customizations: this is a one-off call with the
		// caller's own prompt. --safe-mode drops CLAUDE.md, skills, plugins, hooks and
		// custom output styles; outputStyle covers the built-in ones; --disable-slash-commands
		// keeps a prompt that starts with "/" literal (pi-claude-bridge #284). Pinned by
		// TestSafeModeKeepsSettingsEnvAndDropsCustomizations.
		SettingSourcesSet: true, SettingSources: b.deps.Config.Provider.SettingSources(), Skills: []string{},
		SystemPrompt: str(piContext["systemPrompt"]), SystemPromptSet: true,
		StrictMcpConfig: true, NoSessionPersistence: true,
		Settings: map[string]any{"outputStyle": "default"}, DebugFile: debugFile,
		ExtraArgs: []ccproto.ExtraArg{{Key: "safe-mode"}, {Key: "disable-slash-commands"}},
	}
	// The process lives no longer than this call, so the call's abort also stops its start-up.
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	client, err := b.deps.Spawn(runCtx, opts, ccproto.Handlers{OnStderr: onStderr})
	if err != nil {
		if ctx.Err() != nil {
			return aborted()
		}
		return fail(fmt.Sprintf("start Claude Code: %v", err))
	}
	var writer sync.WaitGroup
	writeErr := make(chan error, 1)
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		if err := client.Close(closeCtx); err != nil {
			b.debugf("isolated: closing Claude Code: %v", err)
		}
		writer.Wait()
	}()
	writer.Add(1)
	go func() {
		defer writer.Done()
		defer b.recoverHandler("isolated writer")
		if err := client.WriteUser(userMessage([]any{map[string]any{"type": "text", "text": promptText}}, "")); err != nil {
			writeErr <- fmt.Errorf("write user message: %w", err)
			return
		}
		if err := client.EndInput(); err != nil {
			b.debugf("isolated: closing Claude Code stdin: %v", err)
		}
	}()

	var assistantText, finalText, errorText string
	var usage map[string]any
	gotResult := false
	frames := client.Frames()
loop:
	for {
		var raw []byte
		select {
		case <-ctx.Done():
			b.killClient(client)
			return aborted()
		case err := <-writeErr:
			return fail(err.Error())
		case r, open := <-frames:
			if !open {
				if err := b.awaitExit(ctx, client); err != nil {
					return fail(err.Error())
				}
				break loop
			}
			raw = r
		}
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			b.debugf("isolated: skipping malformed frame: %v", err)
			continue
		}
		switch str(frame["type"]) {
		case "assistant":
			content, _ := obj(frame["message"])["content"].([]any)
			for _, block := range content {
				if bl := obj(block); str(bl["type"]) == "text" {
					assistantText += str(bl["text"])
				}
			}
		case "result":
			if gotResult {
				continue
			}
			gotResult = true
			b.logServedContextWindow("compact summary", frame, model)
			usage = obj(frame["usage"])
			if failure, failed := resultErrorText(frame); failed {
				errorText = failure
			} else if frame["subtype"] == "success" {
				if finalText = str(frame["result"]); finalText == "" {
					finalText = assistantText
				}
			}
		}
	}

	// ctx and the closed frames can be ready together; the abort wins either way.
	if ctx.Err() != nil {
		return aborted()
	}
	text := finalText
	if text == "" {
		text = assistantText
	}
	if errorText != "" || strings.TrimSpace(text) == "" {
		if errorText == "" {
			errorText = "Claude Code summary returned empty text"
		}
		b.debugf("compact summary: error %s", errorText)
		return fail(errorText)
	}
	b.debugf("compact summary: done textLen=%d", len([]rune(text)))
	output := newAssistantOutput(model, text, "stop", "")
	if usage != nil { // a one-off call costs tokens too
		// Not recordUsage: its "usage:" debug line is how a turn's prompt size is read from the log.
		updateUsage(output, parseSdkUsage(usage), model)
		b.debugf("compact summary: tokens %v", output["usage"])
	}
	return map[string]any{"type": "done", "reason": "stop", "message": output}
}
