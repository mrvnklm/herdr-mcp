// Added in this fork. See "What this fork adds" in README.md.

package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mrvnklm/herdr-mcp/internal/core"
)

const (
	// appDefaultMessages come with app_read for a busy session, whose screen
	// has no history; appMaxMessages caps what a caller asks for.
	appDefaultMessages = 10
	appMaxMessages     = 50
	// appConversationRunes bounds the whole answer. Measured 2026-12-29: 20
	// messages are about 24,000 characters in the median session.
	appConversationRunes = 24000
	// appConversationBudget keeps app_read, screen included, below the
	// roughly 40 s after which a remote MCP client gives up.
	appConversationBudget = 20 * time.Second
)

// appConversation returns the last count messages of a session as text.
func (s *Server) appConversation(ctx context.Context, target string, count int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, appConversationBudget)
	defer cancel()
	terminal, err := s.core.Get(ctx, target)
	if err != nil {
		return "", err
	}
	if !terminal.RunsClaude() {
		return "", errors.New("Claude is not the foreground program")
	}
	history, err := s.core.History(ctx, target, terminal.Foreground.PID, count)
	if err != nil {
		return "", err
	}
	return conversationText(history), nil
}

// conversationText writes a conversation oldest first and drops the oldest
// messages when it gets too long.
func conversationText(history core.History) string {
	if len(history.Messages) == 0 {
		return "The conversation has no messages yet."
	}
	var parts []string
	room, dropped := appConversationRunes, false
	for i := len(history.Messages) - 1; i >= 0; i-- {
		part := messageText(history.Messages[i])
		if room -= utf8.RuneCountInString(part); room < 0 && len(parts) > 0 {
			dropped = true
			break
		}
		parts = append([]string{part}, parts...)
	}
	head := "Last messages of the conversation, oldest first:"
	switch {
	case dropped:
		head += " (older ones left out for length)"
	case history.Partial:
		head += " (older ones exist but lie too far back to be read here)"
	}
	return head + "\n\n" + strings.Join(parts, "\n\n")
}

func messageText(message core.Message) string {
	at := message.At.Local().Format("2006-01-02 15:04")
	// Indented, no line of a message can pass for the head of another one.
	text := strings.ReplaceAll(message.Text, "\n", "\n  ")
	if message.More > 0 {
		text += fmt.Sprintf(" … [%d more characters]", message.More)
	}
	switch {
	case message.Who == core.Tools && message.Runs == 1:
		return fmt.Sprintf("[%s] (1 tool call: %s)", at, text)
	case message.Who == core.Tools:
		return fmt.Sprintf("[%s] (%d tool calls, the last: %s)", at, message.Runs, text)
	case message.Pending:
		return fmt.Sprintf("[queued %s, not read yet] %s", at, text)
	}
	return fmt.Sprintf("[%s] %s: %s", at, message.Who, text)
}
