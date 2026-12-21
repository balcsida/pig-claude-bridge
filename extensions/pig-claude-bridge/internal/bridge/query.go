package bridge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/convert"
)

// PendingToolCall is an MCP handler parked until pi delivers the tool's result.
type PendingToolCall struct {
	ToolName string
	Resolve  func(convert.McpResult)
	// reply identifies the handler call that registered the entry.
	reply chan convert.McpResult
}

// rateLimitRejection is the last rejection seen on a query: Claude Code sends it
// just before the failure it caused. Nil ResetsAt means absent.
type rateLimitRejection struct {
	RateLimitType string
	ResetsAt      *float64
}

// QueryContext is all per-query and per-turn mutable state (query-state.ts
// QueryContext). Reentrant queries each get their own.
//
// Locking: every field is guarded by mu except
//   - historyStale, guarded by Bridge.mu (markRebuildForSession sets it while it
//     walks Bridge.contexts);
//   - piSessionID, set before the context is registered in Bridge.contexts and
//     read-only afterwards, so Bridge.mu readers need no further lock.
type QueryContext struct {
	mu sync.Mutex

	// Query-scoped.
	activeQuery     ccproto.Client
	currentPiStream *sdk.ModelEventStream
	// model is the model the query started with (the TypeScript's consumeQuery
	// model): usage cost and the served-window log use it, though a later call
	// continuing the query can carry another one.
	model map[string]any
	// customToolNameToPi maps the SDK's tool names to pi's for this query.
	customToolNameToPi map[string]string
	// completedStreams are the streams that got their terminal event (markStreamComplete).
	completedStreams map[*sdk.ModelEventStream]struct{}
	// heldRateLimit is the latest rate_limit_event not yet reported; CC sends it
	// after message_stop, so it waits for the next call's stream.
	heldRateLimit    *RateLimitInfo
	pendingToolCalls map[string]PendingToolCall
	pendingResults   map[string]convert.McpResult
	// turnToolCallIDs are the tool_use ids emitted this turn; they route a
	// delivered result to the owning query. Not reset by resetTurnState.
	turnToolCallIDs []string
	// dispatchedToolCalls are the tool_use ids Claude Code called our MCP handler for.
	// A result for a call pi got that is not in here, and is not a web call, is one
	// Claude Code rejected itself.
	dispatchedToolCalls map[string]bool
	// promptStream is how steers reach CC mid-turn.
	promptStream *PromptStream
	// pendingSteerUUIDs are steers written or awaiting a write, not yet incorporated
	// into a turn, oldest first: CC runs queued input in order.
	pendingSteerUUIDs []string

	// piToolInMessage are the API message ids that hold a pi tool call, and
	// hiddenWebCalls the verdict per web tool_use id: true keeps the call inside
	// Claude Code (piToolNameLocked).
	piToolInMessage map[string]bool
	hiddenWebCalls  map[string]bool
	// hold is closed to wake the frame loop waiting in holdForPi; nil while none waits.
	hold chan struct{}
	// recording is this query's live coverage of pi's history.
	recording *LiveRecording
	// assistantSteps are the complete SDK blocks keyed by API message id; they survive
	// resetTurnState and late echoes after the tool-call stream has ended.
	assistantSteps         map[string]*assistantStep
	lastAssistantMessageID string
	turnAssistantIDs       []string
	turnEmissionRecorded   bool
	// turnOpener is the input that opens CC's next turn: the query's prompt, then
	// after each result the oldest steer still pending. Cleared by that turn's first output.
	turnOpener string
	sawResult  bool
	// commitRecording captures this query's progress into the session mirror before
	// it is killed, discarded or completed; nil until the query has started.
	commitRecording func(dirty bool)
	// bindRunSignal binds a later run's cancellation to this query; ctx is nil-safe
	// (the TypeScript signal may be undefined).
	bindRunSignal func(ctx context.Context, runStream *sdk.ModelEventStream)
	// abort ends the query as an abort does; nil until the query has started.
	abort func()
	// rateLimitRejection is nil when none was seen.
	rateLimitRejection *rateLimitRejection
	piSessionID        string
	historyStale       bool // guarded by Bridge.mu, see above
	// abandoned: abandonQuery killed this query (a history rewrite, or a tool call
	// Claude Code rejected); its end must not touch the session or the pi stream. A
	// rewrite's replacement owns both; a rejection committed its final recording.
	abandoned bool

	// Per-turn (reset together by resetTurnState).
	turnOutput          map[string]any
	turnStarted         bool
	turnSawStreamEvent  bool
	turnSawToolCall     bool
	turnStreamMessageID string
	turnStreamOpen      bool
	// turnStreamBlockStart is len(turnBlocks) at message_start.
	turnStreamBlockStart int
	// turnFallbackMessageID is the API message id of the non-streaming fallback being
	// delivered from `assistant` messages, one block per message, all under this id.
	turnFallbackMessageID string
}

// assistantStep is one API message's completed blocks, as the SDK echoed them (index.ts AssistantStep).
type assistantStep struct {
	content []any
	uuid    string
	seen    map[string]bool
	emitted *emittedStep
}

// emittedStep is the assistant message pi was given, shared by the API messages that made it up.
type emittedStep struct {
	digest   string
	index    int
	template map[string]any
	ids      []string
}

func newQueryContext() *QueryContext {
	q := &QueryContext{
		pendingToolCalls:    map[string]PendingToolCall{},
		pendingResults:      map[string]convert.McpResult{},
		dispatchedToolCalls: map[string]bool{},
		assistantSteps:      map[string]*assistantStep{},
		piToolInMessage:     map[string]bool{},
		hiddenWebCalls:      map[string]bool{},
	}
	q.recording, _ = NewLiveRecording(nil, nil)
	return q
}

// isAbandoned reports whether discardRewrittenQuery killed c's query.
func (c *QueryContext) isAbandoned() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.abandoned
}

// addPendingSteer and removePendingSteer keep the queued steers in write order. The
// caller holds q.mu; removePendingSteer reports whether the uuid was pending.
func (c *QueryContext) addPendingSteer(uuid string) {
	c.pendingSteerUUIDs = append(c.pendingSteerUUIDs, uuid)
}

func (c *QueryContext) removePendingSteer(uuid string) bool {
	for i, u := range c.pendingSteerUUIDs {
		if u == uuid {
			c.pendingSteerUUIDs = append(c.pendingSteerUUIDs[:i:i], c.pendingSteerUUIDs[i+1:]...)
			return true
		}
	}
	return false
}

// turnBlocks returns the current turn's content blocks; resetTurnState must have run.
func (c *QueryContext) turnBlocks() ([]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turnOutput == nil {
		return nil, errors.New("turnBlocks accessed before resetTurnState")
	}
	return c.blocksLocked(), nil
}

// releasePendingToolCalls answers every parked MCP handler with reason and drops
// the turn's queued results. Handlers are resolved, never dropped: one left
// waiting on a dead subprocess keeps CC's tools/call open and wedges pi's turn.
func (c *QueryContext) releasePendingToolCalls(reason string) {
	c.mu.Lock()
	pending := c.pendingToolCalls
	c.pendingToolCalls = map[string]PendingToolCall{}
	c.pendingResults = map[string]convert.McpResult{}
	c.mu.Unlock()
	for _, p := range pending {
		p.Resolve(convert.McpResult{Content: convert.McpContent{{"type": "text", "text": reason}}})
	}
}

// resetTurnState starts a fresh turn. turnToolCallIDs survives: it persists across
// tool-result deliveries within one assistant message so results keep routing here.
func (c *QueryContext) resetTurnState(model map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turnOutput = newAssistantOutput(model, "", "stop", "")
	c.turnStarted = false
	c.turnSawStreamEvent = false
	c.turnSawToolCall = false
	c.turnStreamMessageID = ""
	c.turnStreamOpen = false
	c.turnStreamBlockStart = 0
	c.turnFallbackMessageID = ""
	c.lastAssistantMessageID = ""
	c.turnAssistantIDs = nil
	c.turnEmissionRecorded = false
}

// newAssistantOutput is an assistant message for model with zeroed usage (index.ts
// newAssistantOutput): a non-empty text becomes its one text block, a non-empty
// errorMessage is set.
func newAssistantOutput(model map[string]any, text, stopReason, errorMessage string) map[string]any {
	content := []any{}
	if text != "" {
		content = []any{map[string]any{"type": "text", "text": text}}
	}
	out := map[string]any{
		"role":     "assistant",
		"content":  content,
		"api":      model["api"],
		"provider": model["provider"],
		"model":    model["id"],
		"usage": map[string]any{
			"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0,
			"cost": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0},
		},
		"stopReason": stopReason,
		"timestamp":  time.Now().UnixMilli(),
	}
	if errorMessage != "" {
		out["errorMessage"] = errorMessage
	}
	return out
}

var errPromptStreamClosed = errors.New("prompt stream closed")

type promptItem struct {
	msg     ccproto.UserMessage
	ack     chan error // buffered 1, settled once
	settled bool
}

// PromptStream is the long-lived input queue feeding Claude Code's stdin (prompt-stream.ts).
// The single writer loop calls Next; Push returns once the writer has finished
// with the message, i.e. when it comes back to Next, mirroring the generator
// resuming past its yield. Callers wait on that before releasing an MCP tool
// result, which travels the same stdin FIFO.
type PromptStream struct {
	mu       sync.Mutex
	queue    []*promptItem
	inflight *promptItem // handed out by Next, not yet acked
	wake     chan struct{}
	done     bool
	failure  error
}

func newPromptStream() *PromptStream {
	return &PromptStream{wake: make(chan struct{}, 1)}
}

func (p *PromptStream) kick() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// settle resolves an item's ack once; callers hold p.mu.
func (it *promptItem) settle(err error) {
	if it.settled {
		return
	}
	it.settled = true
	it.ack <- err
}

// Push enqueues msg and waits until the writer is done with it. It errors, never
// hangs, once the stream is ended, failed or abandoned. If ctx ends first the
// message may still be written; only the wait is abandoned.
func (p *PromptStream) Push(ctx context.Context, msg ccproto.UserMessage) error {
	p.mu.Lock()
	if p.failure != nil {
		err := p.failure
		p.mu.Unlock()
		return err
	}
	if p.done {
		p.mu.Unlock()
		return errPromptStreamClosed
	}
	it := &promptItem{msg: msg, ack: make(chan error, 1)}
	p.queue = append(p.queue, it)
	p.mu.Unlock()
	p.kick()
	select {
	case err := <-it.ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Next hands the writer the next message, first acking the previous one. It
// returns false once the stream is ended and drained, failed, or ctx is
// cancelled (abandonment: pending acks are rejected as closed). The writer calls
// Next until it returns false: only that next call acks the message it holds, so a
// writer that stops early leaves that Push waiting until Fail (the query's
// teardown) or the pusher's ctx.
func (p *PromptStream) Next(ctx context.Context) (ccproto.UserMessage, bool) {
	p.mu.Lock()
	if p.inflight != nil {
		// A cancelled ctx means the writer is abandoning, not finishing, the message.
		if ctx.Err() != nil {
			p.inflight.settle(errPromptStreamClosed)
		} else {
			p.inflight.settle(nil)
		}
		p.inflight = nil
	}
	for {
		if p.failure != nil {
			p.done = true
			p.mu.Unlock()
			return ccproto.UserMessage{}, false
		}
		if ctx.Err() != nil {
			p.closeLocked()
			p.mu.Unlock()
			return ccproto.UserMessage{}, false
		}
		if len(p.queue) > 0 {
			it := p.queue[0]
			p.queue = p.queue[1:]
			p.inflight = it
			p.mu.Unlock()
			return it.msg, true
		}
		if p.done {
			p.mu.Unlock()
			return ccproto.UserMessage{}, false
		}
		p.mu.Unlock()
		select {
		case <-p.wake:
		case <-ctx.Done():
		}
		p.mu.Lock()
	}
}

// closeLocked marks the stream closed and rejects what nothing will drain.
func (p *PromptStream) closeLocked() {
	p.done = true
	for _, it := range p.queue {
		it.settle(errPromptStreamClosed)
	}
	p.queue = nil
}

// End closes the input: queued messages still drain, then Next returns false.
func (p *PromptStream) End() {
	p.mu.Lock()
	p.done = true
	p.mu.Unlock()
	p.kick()
}

// Fail abandons the input, rejecting every queued and in-flight ack. The first
// failure wins: the query's cleanup fails the stream again with a generic
// reason that would otherwise mask the real cause.
func (p *PromptStream) Fail(err error) {
	if err == nil {
		err = errors.New("prompt stream failed")
	}
	p.mu.Lock()
	if p.failure != nil {
		p.mu.Unlock()
		return
	}
	p.failure = err
	for _, it := range p.queue {
		it.settle(err)
	}
	p.queue = nil
	if p.inflight != nil {
		p.inflight.settle(err)
	}
	p.mu.Unlock()
	p.kick()
}

// userMessage builds a user frame. UUID stays empty: ordinary messages need no
// dedup, and steering callers add their own.
func userMessage(content any, priority string) ccproto.UserMessage {
	return ccproto.UserMessage{Content: content, Priority: priority}
}

// ownsTurnToolCall reports whether id is a tool call pi was given this turn.
func (c *QueryContext) ownsTurnToolCall(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.turnToolCallIDs, id)
}
