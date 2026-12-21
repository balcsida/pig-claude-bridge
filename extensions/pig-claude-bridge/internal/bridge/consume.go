package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/convert"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/mcptools"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/models"
)

// Goroutines of one query (port of index.ts consumeQuery and the lifecycle around it):
//   - the consume goroutine (runConsume) is the only reader of client.Frames() and
//     the only caller of the stream processors; it also tears the query down;
//   - the writer goroutine (pumpPrompt) is the only caller of client.WriteUser and
//     EndInput, fed by the PromptStream;
//   - MCP handler goroutines (toolCallHandler) are started by the client and park
//     on a per-call channel until deliverToolResults or releasePendingToolCalls
//     answers them.
// Locks: q.mu guards QueryContext state and is never held across Push, Notify,
// WriteUser, a channel operation or a call that takes Bridge.mu.

// consumeResult is how a consumed query ended.
type consumeResult struct {
	// CapturedSessionID is the id of the system/init frame, "" when none came.
	CapturedSessionID string
	// Failure is why the query ended in failure, nil for a normal end.
	Failure error
	// Abandoned: discardRewrittenQuery killed the query; its replacement owns the
	// session and the stream.
	Abandoned bool
}

// resultFailure is a failure Claude Code reported in an error result frame.
type resultFailure struct{ text string }

func (e *resultFailure) Error() string { return e.text }

// exitFailure is the Claude Code process exiting abnormally.
type exitFailure struct{ err error }

func (e *exitFailure) Error() string { return e.err.Error() }
func (e *exitFailure) Unwrap() error { return e.err }

const closeTimeout = 10 * time.Second

func (b *Bridge) registerContext(q *QueryContext) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.contexts[q] = struct{}{}
}

func (b *Bridge) unregisterContext(q *QueryContext) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.contexts, q)
}

// contextForToolResults finds the parked query of this pi session that a turn's
// results answer, by the tool call ids it parked, queued or emitted. nil when none
// matches. Tool-call ids repeat across sessions whenever one copies another's
// history (a fork, a worker seeded from its host), so an id alone could deliver one
// session's turn into another's Claude Code query (pi-claude-bridge #111).
func (b *Bridge) contextForToolResults(results []convert.McpResult, piSessionID string) *QueryContext {
	b.mu.Lock()
	live := make([]*QueryContext, 0, len(b.contexts))
	for c := range b.contexts {
		if c.piSessionID == piSessionID {
			live = append(live, c)
		}
	}
	b.mu.Unlock()
	for _, r := range results {
		id := r.ToolCallID
		if id == "" {
			continue
		}
		for _, c := range live {
			if c.ownsToolCall(id) {
				return c
			}
		}
	}
	return nil
}

func (c *QueryContext) ownsToolCall(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.pendingToolCalls[id]; ok {
		return true
	}
	if _, ok := c.pendingResults[id]; ok {
		return true
	}
	for _, t := range c.turnToolCallIDs {
		if t == id {
			return true
		}
	}
	return false
}

// resolveMcpTools lists the pi tools to serve over MCP, minus excludeToolName,
// with the name maps in both directions (each under the exact and the lower-cased
// SDK name, as Claude sometimes lowercases it). A pi tool named in webTools is not
// served: it is Claude Code's own tool of that name, listed in builtinTools (never
// nil) and mapped to itself.
func resolveMcpTools(piContext map[string]any, excludeToolName string, webTools []string) (mcpTools []map[string]any, builtinTools []string, customToolNameToSdk, customToolNameToPi map[string]string) {
	builtinTools, customToolNameToSdk, customToolNameToPi = []string{}, map[string]string{}, map[string]string{}
	for _, raw := range list(piContext["tools"]) {
		tool := obj(raw)
		name := str(tool["name"])
		if tool == nil || name == excludeToolName {
			continue
		}
		if slices.Contains(webTools, name) {
			builtinTools = append(builtinTools, name)
			customToolNameToSdk[name] = name
			customToolNameToSdk[strings.ToLower(name)] = name
			customToolNameToPi[name] = name
			continue
		}
		sdkName := convert.MCPToolPrefix + name
		mcpTools = append(mcpTools, tool)
		customToolNameToSdk[name] = sdkName
		customToolNameToSdk[strings.ToLower(name)] = sdkName
		customToolNameToPi[sdkName] = name
	}
	return mcpTools, builtinTools, customToolNameToSdk, customToolNameToPi
}

// buildMcpServer is the MCP server bridging pi's tools to Claude Code; its tool
// handlers park on q. nil when there are no tools.
func (b *Bridge) buildMcpServer(tools []map[string]any, q *QueryContext) (*mcptools.Server, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	defs := make([]mcptools.ToolDef, len(tools))
	for i, tool := range tools {
		name := str(tool["name"])
		schema, _ := tool["parameters"].(map[string]any)
		defs[i] = mcptools.ToolDef{Name: name, Description: str(tool["description"]), InputSchema: schema, Handler: b.toolCallHandler(q, name)}
	}
	return mcptools.NewServer(convert.MCPServerName, defs)
}

// toolCallHandler is the MCP handler for pi tool toolName. The handler and pi's
// result arrive in either order, hence the two maps: a result that landed first
// waits in pendingResults for the handler to claim, and a handler that came first
// parks in pendingToolCalls. The tool use id from the call's _meta pairs them.
func (b *Bridge) toolCallHandler(q *QueryContext, toolName string) func(ctx context.Context, toolUseID string, args map[string]any) (convert.McpResult, error) {
	return func(ctx context.Context, toolUseID string, _ map[string]any) (convert.McpResult, error) {
		q.mu.Lock()
		q.dispatchedToolCalls[toolUseID] = true
		if result, ok := q.pendingResults[toolUseID]; ok {
			delete(q.pendingResults, toolUseID)
			remaining := len(q.pendingResults)
			q.mu.Unlock()
			b.debugf("mcp handler: %s [%s] → resolved from queue (%d remaining)", toolName, toolUseID, remaining)
			return result, nil
		}
		reply := make(chan convert.McpResult, 1)
		q.pendingToolCalls[toolUseID] = PendingToolCall{ToolName: toolName, reply: reply, Resolve: func(r convert.McpResult) {
			select {
			case reply <- r:
			default:
			}
		}}
		q.mu.Unlock()
		b.debugf("mcp handler: %s [%s] → waiting", toolName, toolUseID)
		select {
		case r := <-reply:
			return r, nil
		case <-ctx.Done():
			// Claude Code cancelled the call, so a result resolved into it now goes nowhere,
			// as in the TypeScript. Drop this call's entry, not one a later call registered.
			q.mu.Lock()
			if p, ok := q.pendingToolCalls[toolUseID]; ok && p.reply == reply {
				delete(q.pendingToolCalls, toolUseID)
			}
			q.mu.Unlock()
			return convert.McpResult{}, ctx.Err()
		}
	}
}

// parseRateLimitInfo reads a rate_limit_event's rate_limit_info.
func parseRateLimitInfo(m map[string]any) RateLimitInfo {
	num := func(v any) *float64 {
		if f, ok := v.(float64); ok {
			return &f
		}
		return nil
	}
	info := RateLimitInfo{
		Status: str(m["status"]), ResetsAt: num(m["resetsAt"]), RateLimitType: str(m["rateLimitType"]),
		OverageStatus: str(m["overageStatus"]), OverageResetsAt: num(m["overageResetsAt"]),
		Utilization: num(m["utilization"]), SurpassedThreshold: num(m["surpassedThreshold"]),
	}
	info.IsUsingOverage, _ = m["isUsingOverage"].(bool)
	info.OverageInUse, _ = m["overageInUse"].(bool)
	if windows := obj(m["unifiedWindows"]); windows != nil {
		info.UnifiedWindows = map[string]*UsageWindow{}
		for name, raw := range windows {
			if w := obj(raw); w != nil {
				info.UnifiedWindows[name] = &UsageWindow{Utilization: num(w["utilization"]), ResetsAt: num(w["resetsAt"])}
			} else {
				info.UnifiedWindows[name] = nil
			}
		}
	}
	return info
}

// consumeQuery reads client's frames until the query ends and maps them to pi
// events on q.currentPiStream. Per turn, Claude Code sends stream_events (deltas)
// then an assistant message (completed blocks). On a tool_use the stream processors
// end the pi stream and the MCP handler parks Claude Code until pi delivers the
// result. ctx cancelled is an abort. It never panics: a panic is a Failure.
func (b *Bridge) consumeQuery(ctx context.Context, host Host, q *QueryContext, client ccproto.Client) (res consumeResult) {
	defer func() {
		if r := recover(); r != nil {
			b.debugf("consumeQuery: recovered from panic: %v\n%s", r, debug.Stack())
			res.Failure = fmt.Errorf("claude bridge internal error: %v", r)
		}
		q.mu.Lock()
		res.Abandoned = q.abandoned
		q.mu.Unlock()
	}()
	recordPath := os.Getenv("CLAUDE_BRIDGE_RECORD_STREAM")
	frames := client.Frames()
loop:
	for {
		var raw json.RawMessage
		select {
		case <-ctx.Done():
			break loop
		case r, open := <-frames:
			if !open {
				if err := b.awaitExit(ctx, client); err != nil {
					res.Failure = err
				}
				break loop
			}
			raw = r
		}
		// CLAUDE_BRIDGE_RECORD_STREAM=<path> appends every frame, one per line, so
		// replay fixtures can be captured from real Claude Code output.
		if recordPath != "" {
			b.recordFrame(recordPath, raw)
		}
		if ctx.Err() != nil {
			break
		}
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			b.debugf("consumeQuery: skipping malformed frame: %v", err)
			continue
		}
		b.holdForPi(ctx, q, frame)
		if ctx.Err() != nil || q.isAbandoned() {
			break
		}
		if rejected, err := b.toolCallRejection(q, frame); err != nil {
			res.Failure = err
			break
		} else if rejected {
			break
		}
		b.tapRecording(q, frame)
		b.reportHeldRateLimit(q)
		if ctx.Err() != nil || q.isAbandoned() {
			break
		}
		if b.consumeFrame(host, q, frame, &res) {
			break
		}
	}
	b.debugf("consumeQuery: frame loop exited, aborted=%t, capturedSessionId=%s", ctx.Err() != nil, short(res.CapturedSessionID))
	return res
}

func (b *Bridge) recordFrame(path string, raw json.RawMessage) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		b.debugf("consumeQuery: cannot record frame: %v", err)
		return
	}
	defer f.Close()
	_, _ = f.Write(append(append([]byte{}, raw...), '\n'))
}

// awaitExit waits for the process to exit once its frames ended. A nil return is a
// clean exit or an abort. The error carries the exit text and the stderr tail, once.
func (b *Bridge) awaitExit(ctx context.Context, client ccproto.Client) error {
	select {
	case <-client.Done():
	case <-ctx.Done():
	}
	// An abort wins over the exit it may have caused, as wasAborted does in the
	// TypeScript, whichever of the two the select saw first.
	if ctx.Err() != nil {
		return nil
	}
	err := client.Wait()
	if err == nil {
		return nil
	}
	text := err.Error()
	if tail := strings.TrimSpace(client.StderrTail()); tail != "" && !strings.Contains(text, tail) {
		text += "\nstderr: " + tail
	}
	return &exitFailure{err: errors.New(text)}
}

// consumeFrame handles one frame and reports whether the query is over.
func (b *Bridge) consumeFrame(host Host, q *QueryContext, frame map[string]any, res *consumeResult) (stop bool) {
	typ := str(frame["type"])
	if typ == "user" && topLevel(frame) {
		b.answerWebCalls(frame)
	}

	// Lifecycle frames come before the currentPiStream gate: everything below it is
	// content, which has nowhere to go once a turn ended on a tool call. A replay
	// acknowledgement (tapRecording) clears a queued steer even after its turn's
	// stream ended; it marks incorporation, not completion: the steer's MCP calls
	// still need stdin until the following result.
	switch typ {
	case "result":
		// The failure a result carries is the only record the turn failed at all; it
		// is handled before the gate so a failure at a tool boundary is not lost.
		q.mu.Lock()
		model := q.model
		q.mu.Unlock()
		b.logServedContextWindow("result", frame, model)
		failure, failed := resultErrorText(frame)
		q.mu.Lock()
		ps, steers := q.promptStream, len(q.pendingSteerUUIDs)
		q.mu.Unlock()
		// A result ends a turn, not necessarily the query: steers not yet replayed can
		// still start a later turn. Nothing else closes Claude Code's stdin.
		if (failed || steers == 0) && ps != nil {
			ps.End()
		}
		if failed {
			q.mu.Lock()
			// Consume the rejection with the failure it caused, so a later unrelated
			// failure on this query does not inherit the label.
			if q.rateLimitRejection != nil {
				failure = describeRateLimitFailure(*q.rateLimitRejection, failure)
				q.rateLimitRejection = nil
			} else if strings.Contains(failure, "out of extra usage") && !models.ExtraUsageByChoice(str(model["id"]), b.longContext) {
				// Extra Usage off or empty, and no plan window was rejected first.
				failure += " (" + thirdPartySuspect + ")"
			}
			// Only while the turn's stream is open: once ended, turnOutput is the
			// message pi already recorded.
			if q.turnOutput != nil && q.currentPiStream != nil {
				q.turnOutput["stopReason"] = "error"
				q.turnOutput["errorMessage"] = failure
			}
			q.mu.Unlock()
			b.debugf("consumeQuery: error result, subtype=%v, error=%s", frame["subtype"], failure)
			// The failure ends the query; Claude Code would still run a queued steer
			// whose stop reason would overwrite this one.
			res.Failure = &resultFailure{text: failure}
			return true
		}

	case "rate_limit_event":
		info := obj(frame["rate_limit_info"])
		shown, _ := json.Marshal(info)
		b.debugf("consumeQuery: rate_limit_event %s", truncateRunes(string(shown), 300))
		if info != nil {
			b.handleRateLimitEvent(host, q, parseRateLimitInfo(info))
		} else {
			b.reportHeldRateLimit(q)
		}
		return false
	}

	q.mu.Lock()
	open := q.currentPiStream != nil && q.turnOutput != nil
	q.mu.Unlock()
	if !open {
		return false
	}

	switch typ {
	case "stream_event":
		b.processStreamEvent(q, frame)
	case "assistant":
		// A completed echo can trail tool-result delivery. tapRecording recorded it for
		// its original step; it is never rendered again into the new pi stream.
		q.mu.Lock()
		step := q.assistantSteps[str(obj(frame["message"])["id"])]
		emitted := step != nil && step.emitted != nil
		q.mu.Unlock()
		if !emitted {
			b.processAssistantMessage(q, frame)
		}
	case "result":
		// The success path: push the result text when no stream event delivered it.
		func() {
			q.mu.Lock()
			defer q.mu.Unlock() // a panic below must not leave q.mu held for failQuery
			if b.resultFallbackHook != nil {
				b.resultFallbackHook()
			}
			if q.currentPiStream != nil && q.turnOutput != nil && !q.turnSawStreamEvent && frame["subtype"] == "success" {
				q.ensureTurnStartedLocked()
				text := str(frame["result"])
				idx := q.addBlockLocked(map[string]any{"type": "text", "text": text})
				q.emitLocked("text_start", idx, nil)
				q.emitLocked("text_delta", idx, map[string]any{"delta": text})
				q.emitLocked("text_end", idx, map[string]any{"content": text})
			}
		}()
	case "system":
		if id := str(frame["session_id"]); frame["subtype"] == "init" && id != "" {
			res.CapturedSessionID = id
		}
	case "user":
		// Prompt and tool-result echoes carry no content events; replay
		// acknowledgements were handled above the gate.
	default:
		b.debugf("consumeQuery: unhandled SDK message type %v", frame["type"])
	}
	return false
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// pumpPrompt is the writer goroutine: it moves the prompt stream's messages to
// Claude Code's stdin and closes stdin when the stream ends. A write error fails
// the stream so every in-flight Push settles.
func (b *Bridge) pumpPrompt(ctx context.Context, client ccproto.Client, ps *PromptStream) {
	for {
		msg, ok := ps.Next(ctx)
		if !ok {
			break
		}
		if err := client.WriteUser(msg); err != nil {
			b.debugf("provider: write to Claude Code stdin failed: %v", err)
			ps.Fail(fmt.Errorf("write user message: %w", err))
		}
	}
	if err := client.EndInput(); err != nil {
		b.debugf("provider: closing Claude Code stdin: %v", err)
	}
}

// runConsume runs a query to its end on the calling goroutine (start it with go):
// the writer goroutine, the frame loop, the failure or abort outcome, then the
// teardown that releases every parked handler. complete runs for a normal end only
// (nil is fine). A panic anywhere becomes the query's failure, never escapes.
func (b *Bridge) runConsume(ctx context.Context, host Host, q *QueryContext, client ccproto.Client, complete func(consumeResult)) {
	q.mu.Lock()
	ps := q.promptStream
	q.mu.Unlock()
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		defer b.recoverHandler("pumpPrompt")
		if ps != nil {
			b.pumpPrompt(ctx, client, ps)
		}
	}()

	func() {
		defer func() {
			if r := recover(); r != nil {
				b.debugf("provider: recovered from panic: %v\n%s", r, debug.Stack())
				b.failQuery(q, client, fmt.Errorf("claude bridge internal error: %v", r))
			}
		}()
		res := b.consumeQuery(ctx, host, q, client)
		b.debugf("provider: consumeQuery completed, stopReason=%v, aborted=%t", b.turnField(q, "stopReason"), ctx.Err() != nil)
		switch {
		case res.Abandoned:
			b.debugf("provider: discarded query completed, leaving session and stream to its replacement")
		case ctx.Err() != nil:
			b.finishAborted(q)
		case res.Failure != nil:
			b.failQuery(q, client, res.Failure)
		case complete != nil:
			complete(res)
		}
	}()

	b.teardownQuery(q, client, ps)
	<-pumpDone
}

func (b *Bridge) turnField(q *QueryContext, key string) any {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.turnOutput[key]
}

// finishAborted ends an aborted query; its final snapshot was committed by the abort
// itself. A turn whose stream already ended was returned to pi and is left alone.
func (b *Bridge) finishAborted(q *QueryContext) {
	b.debugf("provider: abort detected")
	q.mu.Lock()
	defer q.mu.Unlock()
	q.heldRateLimit = nil
	if q.currentPiStream == nil || q.turnOutput == nil {
		return
	}
	q.turnOutput["stopReason"] = "aborted"
	q.turnOutput["errorMessage"] = "Operation aborted"
	q.endStreamLocked(map[string]any{"type": "error", "reason": "aborted", "error": deepCopy(q.turnOutput)})
}

// failQuery ends a failed query with exactly one error event on the open stream,
// after committing its progress dirty: the next turn compares content and keeps what
// still matches. A turn whose stream already ended is left unchanged (issue #181).
func (b *Bridge) failQuery(q *QueryContext, client ccproto.Client, failure error) {
	b.debugf("provider: query error, error=%v", failure)
	q.mu.Lock()
	commit := q.commitRecording
	q.mu.Unlock()
	if commit != nil {
		commit(true)
	}
	q.mu.Lock()
	ps := q.promptStream
	if q.turnOutput != nil && q.currentPiStream != nil {
		q.turnOutput["stopReason"] = "error"
		// Prefer the cause consumeQuery recorded off the result itself.
		if q.turnOutput["errorMessage"] == nil {
			q.turnOutput["errorMessage"] = failure.Error()
		}
	}
	q.mu.Unlock()
	if ps != nil {
		ps.Fail(failure)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.currentPiStream != nil && q.turnOutput != nil {
		q.endStreamLocked(map[string]any{"type": "error", "reason": "error", "error": deepCopy(q.turnOutput)})
	}
}

// teardownQuery settles whatever the dead subprocess would leave awaiting: the
// prompt stream's acks, the parked handlers, the routing entry; then it closes the
// client. A later query that claimed q keeps what it claimed.
func (b *Bridge) teardownQuery(q *QueryContext, client ccproto.Client, ps *PromptStream) {
	if ps != nil {
		ps.Fail(errors.New("query ended"))
	}
	q.mu.Lock()
	if q.promptStream == ps {
		q.promptStream = nil
	}
	own := q.activeQuery == client || q.activeQuery == nil
	if own {
		q.activeQuery = nil
	}
	q.mu.Unlock()
	if own {
		q.releasePendingToolCalls("Query ended")
		b.endWebCalls(q, "Claude Code ended before the web tool returned")
		b.unregisterContext(q)
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	if err := client.Close(ctx); err != nil {
		b.debugf("provider: closing Claude Code: %v", err)
	}
}

// killClient stops the subprocess: interrupt asks the CLI to stop gracefully and
// close kills it; both are needed, interrupt alone lets the current API call finish.
func (b *Bridge) killClient(client ccproto.Client) {
	if client == nil {
		return
	}
	go func() {
		defer b.recoverHandler("killClient interrupt")
		ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_, _ = client.Interrupt(ctx)
	}()
	go func() {
		defer b.recoverHandler("killClient close")
		ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = client.Close(ctx)
	}()
}

// newRunBinder returns the binder for q.bindRunSignal and the unbind that ends it.
// A later run continuing q from a tool result brings its own context; only the
// latest is bound. Its abort counts only while that run's stream is live: hosts
// that cancel each request's context after it ends would otherwise kill the query
// parked at the next tool call. owner is the opening run's context, already wired
// to onAbort by the caller.
func (b *Bridge) newRunBinder(q *QueryContext, owner context.Context, onAbort func()) (bind func(ctx context.Context, runStream *sdk.ModelEventStream), unbind func()) {
	// bind runs on the provider-call goroutine, unbind at teardown. mu is held across a
	// whole bind, and closed keeps a bind that loses the race to unbind from registering.
	var mu sync.Mutex
	var stop func() bool
	closed := false
	stopLocked := func() {
		if stop != nil {
			stop()
			stop = nil
		}
	}
	unbind = func() {
		mu.Lock()
		defer mu.Unlock()
		closed = true
		stopLocked()
	}
	bind = func(ctx context.Context, runStream *sdk.ModelEventStream) {
		onRunAbort := func() {
			q.mu.Lock()
			_, ended := q.completedStreams[runStream]
			q.mu.Unlock()
			if !ended {
				onAbort()
			}
		}
		mu.Lock()
		stopLocked()
		if closed || ctx == nil || ctx == owner {
			mu.Unlock()
			return
		}
		if ctx.Err() == nil {
			stop = context.AfterFunc(ctx, onRunAbort)
			mu.Unlock()
			return
		}
		mu.Unlock()
		onRunAbort()
	}
	return bind, unbind
}

// drainForAbort settles everything that would otherwise be left awaiting a
// subprocess about to be killed: an in-flight prompt-stream Push would hang
// forever and take tool-result delivery with it.
func (b *Bridge) drainForAbort(q *QueryContext) {
	q.mu.Lock()
	ps := q.promptStream
	q.mu.Unlock()
	if ps != nil {
		ps.Fail(errors.New("Operation aborted"))
	}
	q.releasePendingToolCalls("Operation aborted")
	b.endWebCalls(q, "Operation aborted")
}

// discardRewrittenQuery drops a Claude Code query parked at a tool boundary whose
// conversation pi has since rewritten or replaced (/compact, tree navigation, a
// history edit, a fresh prompt from the same session; issue #101). Its progress is
// committed first, dirty, so the next sync keeps whatever still matches. Delivering
// the tool result into it would hand Claude Code the context pi just shrank; the
// caller takes the fresh-query path instead, where the sync imports pi's current
// history, this tool result included. reason is what the parked handlers are answered with.
func (b *Bridge) discardRewrittenQuery(q *QueryContext, reason string) {
	b.abandonQuery(q, reason, "conversation rewritten", "Conversation replaced")
	b.clearRewriteMark(q.piSessionID)
	b.debugf("provider: discarded parked query; its recorded prefix remains available for a fork")
}

// abandonQuery kills q after committing its progress: nothing of it touches the
// session or the pi stream afterwards. Parked handlers settle with reason, a queued
// stdin write fails with stdinError and an open stream ends with streamError,
// unless the turn already carries an error.
func (b *Bridge) abandonQuery(q *QueryContext, reason, stdinError, streamError string) {
	q.mu.Lock()
	commit := q.commitRecording
	q.mu.Unlock()
	if commit != nil {
		commit(true)
	}
	q.mu.Lock()
	discarded := q.activeQuery
	q.activeQuery = nil
	q.abandoned = true
	q.turnToolCallIDs = []string{}
	ps := q.promptStream
	q.promptStream = nil
	q.releaseHoldLocked()
	q.mu.Unlock()

	b.mu.Lock()
	// Leaving the routing set stops this result coming straight back here.
	delete(b.contexts, q)
	b.mu.Unlock()

	if ps != nil {
		ps.Fail(errors.New(stdinError))
	}
	// Settle the parked handlers before killing the CLI: one left awaiting a dead
	// subprocess never settles.
	q.releasePendingToolCalls(reason)
	b.endWebCalls(q, reason)
	b.killClient(discarded)
	q.mu.Lock()
	if q.currentPiStream != nil && q.turnOutput != nil {
		q.turnOutput["stopReason"] = "error"
		q.turnOutput["errorMessage"] = streamError
		q.endStreamLocked(map[string]any{"type": "error", "reason": "error", "error": deepCopy(q.turnOutput)})
	}
	q.mu.Unlock()
}

// rejectedToolCall is the error of a query that ended on a tool call Claude Code
// rejected while pi was running it.
type rejectedToolCall struct {
	toolCallID string
	err        string
}

// answersPiCall reports whether Claude Code's tool_result for id is the result pi
// holds for that call: one our MCP handler was called for, or a web call, which
// Claude Code runs itself.
func (q *QueryContext) answersPiCall(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, web := q.hiddenWebCalls[id]
	return q.dispatchedToolCalls[id] || web
}

// toolCallRejection handles Claude Code's own tool_result for a call pi was given
// that never reached our MCP handler: Claude Code rejected it (a permission rule, a
// hook, input that is not JSON), and would go on without pi's result, or retry a
// tool pi already ran (pi-claude-bridge #218). The query ends with that error; when
// pi is still running the tool, its next provider call takes the error from
// rejectedToolCalls. It never matches an unserved tool name (pi never gets that id),
// a web call, or what Claude Code writes for a dispatched call on interrupt.
func (b *Bridge) toolCallRejection(q *QueryContext, frame map[string]any) (rejected bool, err error) {
	if str(frame["type"]) != "user" || !topLevel(frame) {
		return false, nil
	}
	var result map[string]any
	for _, raw := range list(obj(frame["message"])["content"]) {
		block := obj(raw)
		if id := str(block["tool_use_id"]); block["type"] == "tool_result" && q.ownsTurnToolCall(id) && !q.answersPiCall(id) {
			result = block
			break
		}
	}
	if result == nil {
		return false, nil
	}
	id := str(result["tool_use_id"])
	q.mu.Lock()
	name := ""
	for _, step := range q.assistantSteps {
		for _, raw := range step.content {
			if block := obj(raw); block["type"] == "toolCall" && str(block["id"]) == id {
				name = str(block["name"])
			}
		}
	}
	running := q.currentPiStream == nil
	beforePi := false
	if q.turnOutput != nil {
		for _, raw := range list(q.turnOutput["content"]) {
			beforePi = beforePi || str(obj(raw)["id"]) == id
		}
	}
	q.mu.Unlock()
	if name == "" {
		return false, fmt.Errorf("Claude Code answered tool call %s, but its assistant message never arrived", id)
	}
	when := "after pi ran it"
	switch {
	case running:
		when = "after pi had started running it"
	case beforePi:
		when = "before pi started running it"
	}
	reason, _ := json.Marshal(strings.TrimSpace(toolResultText(result["content"])))
	message := fmt.Sprintf("Claude Code rejected pi's tool call %q %s. Claude Code said: %s", name, when, reason)
	b.debugf("consumeQuery: Claude Code rejected tool call [%s] %s, ending the query", id, when)
	if running {
		b.mu.Lock()
		b.rejectedToolCalls[q.piSessionID] = rejectedToolCall{toolCallID: id, err: message}
		b.mu.Unlock()
	}
	// Stops Claude Code before pi sees the error, so it cannot send another request
	// during teardown; an open stream fails with its blocks kept.
	b.abandonQuery(q, message, "tool call rejected", message)
	return true, nil
}

// takeRejectedToolCall removes and returns the rejection left for piSessionID.
func (b *Bridge) takeRejectedToolCall(piSessionID string) (rejectedToolCall, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.rejectedToolCalls[piSessionID]
	delete(b.rejectedToolCalls, piSessionID)
	return r, ok
}

func newUUID() string {
	var u [16]byte
	_, _ = rand.Read(u[:])
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	h := hex.EncodeToString(u[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// deliverToolResults releases this turn's tool results to their MCP handlers,
// after first pushing any steer to Claude Code.
//
// The order is mandatory. The steer and the MCP tool result travel back over the
// same stdin FIFO; waiting for the push ack (the writer is done with the message)
// before resolving any handler guarantees Claude Code enqueues the steer before it
// reads the tool result, so its post-tool-call drain sees it this turn. Resolve
// first and the steer silently degrades to follow-up semantics. Both the drain and
// the FIFO ordering are Claude Code internals.
//
// Results pair with handlers by tool use id. host may be nil (no stuck-handler notice).
// history is pi's conversation without system messages; it registers the results
// and any steer with the recording.
func (b *Bridge) deliverToolResults(ctx context.Context, host Host, q *QueryContext, results []convert.McpResult, steer []any, history []map[string]any) {
	contextLength := len(history)
	if err := q.recording.Results(history); err != nil {
		b.debugf("recording: tool results could not be digested: %v", err)
	}
	if len(steer) > 0 {
		b.pushSteer(ctx, q, steer, history)
	}

	type release struct {
		pending PendingToolCall
		result  convert.McpResult
	}
	var releases []release
	var logs []string
	q.mu.Lock()
	logs = append(logs, fmt.Sprintf("provider: tool results, %d results, %d waiting handlers, ctx.msgs=%d", len(results), len(q.pendingToolCalls), contextLength))
	for _, result := range results {
		id := result.ToolCallID
		if pending, ok := q.pendingToolCalls[id]; ok && id != "" {
			delete(q.pendingToolCalls, id)
			releases = append(releases, release{pending, result})
			shown, _ := json.Marshal(result.Content)
			errored := ""
			if result.IsError {
				errored = " (error)"
			}
			logs = append(logs, fmt.Sprintf("provider: resolving %s [%s]%s %s", pending.ToolName, id, errored, truncateRunes(string(shown), 200)))
		} else if id != "" {
			q.pendingResults[id] = result
			logs = append(logs, fmt.Sprintf("provider: queued result [%s] (%d pending)", id, len(q.pendingResults)))
		} else {
			logs = append(logs, "WARNING: tool result without toolCallId, cannot match")
		}
		if len(q.pendingToolCalls) > 0 && len(q.pendingResults) > 0 {
			logs = append(logs, fmt.Sprintf("BUG: both maps non-empty! handlers=%d results=%d", len(q.pendingToolCalls), len(q.pendingResults)))
		}
	}
	waiting := len(q.pendingToolCalls)
	q.mu.Unlock()

	for _, l := range logs {
		b.debugf("%s", l)
	}
	for _, r := range releases {
		r.pending.Resolve(r.result)
	}
	if waiting > 0 {
		b.debugf("WARNING: %d MCP handlers still waiting after delivering %d results", waiting, len(results))
		if host != nil {
			host.Notify(fmt.Sprintf("Claude bridge: %d tool handler(s) still waiting — provider may be stuck", waiting), "warning")
		}
	}
}

// pushSteer writes a steer to Claude Code's stdin and waits for the write. A steer
// that cannot be written leaves a coverage gap (no replay acknowledgement ever
// comes, so the next sync imports it from pi); the tool results are delivered anyway.
func (b *Bridge) pushSteer(ctx context.Context, q *QueryContext, steer []any, history []map[string]any) {
	parts := make([]string, len(steer))
	for i, raw := range steer {
		if blk := obj(raw); blk["type"] == "text" {
			parts[i] = str(blk["text"])
		} else {
			parts[i] = "[image]"
		}
	}
	text := strings.Join(parts, "\n")

	q.mu.Lock()
	ps := q.promptStream
	uuid := ""
	if ps != nil {
		uuid = newUUID()
		// Registered before the write: a result can arrive during it.
		q.addPendingSteer(uuid)
	}
	q.mu.Unlock()
	if ps == nil {
		b.debugf("WARNING: steer with no prompt stream, dropping: %s", truncateRunes(text, 60))
		return
	}
	if err := q.recording.Users(history, turnStart(history), uuid, false, true); err != nil {
		b.debugf("recording: steer could not be digested: %v", err)
	}
	msg := userMessage(steer, "next")
	msg.UUID = uuid
	if err := ps.Push(ctx, msg); err != nil {
		// The query is ending: further input would wedge tool-result delivery. No replay
		// acknowledgement means no coverage slot; the next sync imports the steer from pi.
		q.mu.Lock()
		q.removePendingSteer(uuid)
		q.mu.Unlock()
		b.debugf("provider: steer push rejected, delivering tool result anyway: %v", err)
		return
	}
	b.debugf("provider: steer written to CC stdin before tool result: %s", truncateRunes(text, 60))
}
