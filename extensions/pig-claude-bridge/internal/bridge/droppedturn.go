package bridge

import (
	"strings"

	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/convert"
	"github.com/balcsida/pig-claude-bridge/extensions/pig-claude-bridge/internal/digest"
)

// sentTurn is the trailing user messages one request ended with.
type sentTurn struct {
	index   int
	digests []string
	texts   []string
	dropped int
}

const droppedTurnsBeforeWarning = 3

// noticeDroppedTurn notices when pi never keeps the user messages a request ended
// with: an extension's context hook appending a message to every request
// (pi-claude-bridge #246). Claude Code records each copy and puts its cache marker
// on it, so cutting the copy out on the next request leaves nothing cached past
// the system prompt. pi hands the provider a plain user message, so the warning
// can only quote it, not name the extension.
func (b *Bridge) noticeDroppedTurn(host Host, piSessionID string, messages []map[string]any) {
	start := turnStart(messages)
	turn := messages[start:]
	digests, err := digest.Messages(turn)
	if err != nil {
		return // the sync reports a message it cannot digest
	}
	texts := make([]string, len(turn))
	for i, m := range turn {
		text, isString := m["content"].(string)
		if !isString {
			text = convert.MessageContentToText(m["content"])
		}
		texts[i] = text
	}
	rewritten := b.hasRewriteMark(piSessionID)

	b.mu.Lock()
	previous, seen := b.sentTurns[piSessionID]
	// A retry neither adds to nor breaks the streak; a rewrite (compaction, /tree) resets it.
	dropped := 0
	if seen && start == previous.index && !rewritten {
		dropped = previous.dropped
	}
	quote := ""
	if seen && start > previous.index && !rewritten {
		for i, d := range previous.digests {
			now := messages[previous.index+i]
			if kept, err := digest.Message(now); now["role"] == "user" && err == nil && kept == d {
				continue
			}
			dropped = previous.dropped + 1
			text := strings.Join(strings.Fields(previous.texts[i]), " ")
			b.debugf("provider: pi did not keep a message the previous request sent (%d in a row): %s [%s]", dropped, truncateRunes(text, 80), short(piSessionID))
			if dropped == droppedTurnsBeforeWarning {
				quote = text
				if len([]rune(text)) > 60 {
					quote = truncateRunes(text, 60) + "..."
				}
			}
			break
		}
	}
	b.sentTurns[piSessionID] = sentTurn{index: start, digests: digests, texts: texts, dropped: dropped}
	b.mu.Unlock()

	if quote != "" {
		host.Notify(`Claude bridge: an extension adds a message to every request without saving it ("`+quote+`"), so every request rewrites the whole prompt cache. `+
			"Disable that extension, or ask its author to save the message instead of adding it in a context hook. "+
			`See "Extensions that add a message to every request" in the pig-claude-bridge README.`, "warning")
	}
}
