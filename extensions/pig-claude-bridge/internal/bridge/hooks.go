package bridge

import (
	"runtime/debug"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/ccproto"
)

// Event entry points the extension forwards from PiG (index.ts default export).
// Each takes the per-call host and never lets a panic reach it.

// recoverHandler contains a panic from an event handler: it becomes a debug line.
func (b *Bridge) recoverHandler(name string) {
	if r := recover(); r != nil {
		b.debugf("%s: recovered from panic: %v\n%s", name, r, debug.Stack())
	}
}

// hostSessionID is the pi session the host serves, "" when it cannot say.
func (b *Bridge) hostSessionID(host Host, event string) string {
	id, err := host.SessionID()
	if err != nil {
		b.debugf("%s: cannot read the session id: %v", event, err)
	}
	return id
}

// OnSessionStart remembers the session's cwd. Mirrors stay: each is keyed by its own
// pi session id, so switching sessions erases none of them. A fork or clone starts
// from its parent's mirror, so its first turn forks the parent's Claude Code session.
func (b *Bridge) OnSessionStart(host Host, reason, previousSessionFile string) {
	defer b.recoverHandler("session_start")
	b.showStatus(host)
	id := b.hostSessionID(host, "session_start")
	b.rememberSessionCwd(id, host.Cwd())
	b.mu.Lock()
	n := len(b.sessions)
	b.mu.Unlock()
	b.debugf("session_start:%s: retaining %d shared session(s)", reason, n)
	if reason == "fork" && previousSessionFile != "" && id != "" {
		if err := b.inheritSessionState(previousSessionFile, id); err != nil {
			b.debugf("session_start:fork: %v", err)
		}
	}
}

// OnSessionBeforeCompact marks the session whose compaction summary runs next.
func (b *Bridge) OnSessionBeforeCompact(host Host) {
	defer b.recoverHandler("session_before_compact")
	b.rememberSummarySession(b.hostSessionID(host, "session_before_compact"))
}

// OnSessionCompactFailed ends the summary operation of a compaction that failed or
// was aborted: session_compact never follows, and the pending summary would hand
// this session's cwd to a later summary from another session (D7).
func (b *Bridge) OnSessionCompactFailed(host Host) {
	defer b.recoverHandler("session_compact_failed")
	b.forgetSummarySession(b.hostSessionID(host, "session_compact_failed"))
}

// OnSessionBeforeTree marks the session whose branch summary runs next.
func (b *Bridge) OnSessionBeforeTree(host Host) {
	defer b.recoverHandler("session_before_tree")
	b.rememberSummarySession(b.hostSessionID(host, "session_before_tree"))
}

// OnBeforeAgentStart stashes the skills pi loaded for this run, which AskClaude
// offers to Claude Code. The provider needs nothing from here: it forwards the
// prompt pi rendered.
func (b *Bridge) OnBeforeAgentStart(options map[string]any) {
	defer b.recoverHandler("before_agent_start")
	var skills []map[string]any
	switch raw := options["skills"].(type) {
	case []map[string]any:
		skills = raw
	case []any:
		for _, s := range raw {
			if skill := obj(s); skill != nil {
				skills = append(skills, skill)
			}
		}
	}
	b.mu.Lock()
	b.lastSkills = skills
	b.mu.Unlock()
}

// OnAgentStart drops what the previous run left for this one.
func (b *Bridge) OnAgentStart(host Host) {
	defer b.recoverHandler("agent_start")
	// A terminating tool can end the previous run without consuming its rejection.
	if id, err := host.SessionID(); err == nil {
		b.takeRejectedToolCall(id)
	}
}

// OnSessionCompact and OnSessionTree: pi mutated its messages out from under the
// bridge. The next sync must REBUILD rather than REUSE, and a query parked at a tool
// boundary is discarded when its tool result arrives (the mark arms it). The
// rewrite belongs to the compacting session; others stay untouched. tag is the
// debug-log prefix, session_compact:<reason>:willRetry=<bool> as the event reports it.
func (b *Bridge) OnSessionCompact(host Host, tag string) {
	defer b.recoverHandler("session_compact")
	b.historyRewrittenBy(host, tag)
}

func (b *Bridge) OnSessionTree(host Host) {
	defer b.recoverHandler("session_tree")
	b.historyRewrittenBy(host, "session_tree")
}

func (b *Bridge) historyRewrittenBy(host Host, event string) {
	id := b.hostSessionID(host, event)
	b.markRebuildForSession(id, event)
	b.forgetSummarySession(id)
}

// OnSessionShutdown ends a pi session: its cwd and sync lock go, its parked queries
// are closed with their progress kept for a later resume (a tool that returns
// terminate: true ends pi's run with Claude Code still parked on its result, issue
// #210), and then every Claude Code child this process started is killed (D10),
// even when the host fails. Mirrors stay; they are keyed per pi session and persisted.
func (b *Bridge) OnSessionShutdown(host Host) {
	defer b.recoverHandler("session_shutdown")
	defer b.killLiveQueries()
	id := b.hostSessionID(host, "session_shutdown")
	b.forgetSessionCwd(id)
	b.mu.Lock()
	delete(b.syncLocks, id)
	b.mu.Unlock()
	b.closeSessionQueries(id)
	b.reportLeaks("session_shutdown")
}

// closeSessionQueries closes every query the shutting-down pi session still holds.
func (b *Bridge) closeSessionQueries(piSessionID string) {
	for _, q := range b.liveContexts() {
		if q.piSessionID != piSessionID {
			continue
		}
		q.mu.Lock()
		active, pending, ps := q.activeQuery != nil, len(q.pendingToolCalls), q.promptStream != nil
		q.mu.Unlock()
		if active {
			b.debugf("session_shutdown: closing parked query — pendingToolCalls=%d promptStream=%t", pending, ps)
		} else {
			b.debugf("WARNING: session_shutdown left a context with no query — pendingToolCalls=%d promptStream=%t", pending, ps)
		}
		b.discardRewrittenQuery(q, "Session shut down; this query was closed.")
	}
}

// killLiveQueries aborts every live query, then kills every Claude Code child still
// running (the SDK's killAll): one parked at a tool call does not exit when its stdin
// ends and keeps calling the API.
func (b *Bridge) killLiveQueries() {
	for _, q := range b.liveContexts() {
		q.mu.Lock()
		abort := q.abort
		q.mu.Unlock()
		if abort != nil {
			abort()
		}
	}
	ccproto.Shutdown()
}
