// Added in this fork. See "What this fork adds" in README.md.

package core

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// hc read has no history while an agent works, because Claude Code redraws
// its screen. The conversation itself is in Claude Code's transcript, so
// History reads that, on the machine the session runs on.

//go:embed history.sh
var historyScript string

//go:embed history.jq
var historyFilter string

const (
	// historyWindow is how much of the end of a transcript is read. Measured
	// 2026-12-29: transcripts reach 937 MB, 16 MB held fewer than 20 messages
	// for 21 of 46 sessions, and filtering 64 MB takes about 2 s.
	historyWindow = 64 << 20
	// historyTimeout bounds the script; hc ends it on the other machine too.
	historyTimeout = 15 * time.Second
)

// Who said a Message. Tools stands for a run of tool calls between two texts.
const (
	User   = "user"
	Claude = "claude"
	Tools  = "tools"
)

// Message is one text of a conversation, or a run of tool calls.
type Message struct {
	Who  string
	At   time.Time
	Text string // for Tools the last call
	More int    // characters cut from the end of Text
	Runs int    // for Tools the number of calls
	// Pending is a text in the queue that the session has not read yet. At is
	// then when it was queued, and Who is empty: the queue does not record it.
	Pending bool
}

// History is the end of a conversation, oldest first. Partial says that older
// messages exist but lie before the part of the transcript that was read.
type History struct {
	Messages []Message
	Partial  bool
}

// History returns the last count texts of the conversation of the Claude with
// process id pid, in the terminal at address. The caller checks that this
// Claude is the terminal's foreground program.
func (c *Client) History(ctx context.Context, address string, pid, count int) (History, error) {
	if err := c.CheckAddress(address); err != nil {
		return History{}, err
	}
	if pid <= 0 {
		return History{}, errors.New("hc gave no process id for this session")
	}
	args := []string{"exec", "--timeout", strconv.Itoa(int(historyTimeout.Seconds()))}
	if machine := MachineOf(address); machine != "" {
		args = append(args, "--on", machine)
	}
	args = append(args, "--", "/bin/bash", "-c", historyScript, "history", strconv.Itoa(pid), strconv.Itoa(historyWindow), historyFilter)
	out, err := c.output(ctx, historyTimeout+2*time.Second, args...)
	if err != nil {
		return History{}, err
	}
	return parseHistory(out, count), nil
}

func parseHistory(out []byte, count int) History {
	var messages, queued []Message
	var size int64
	// Claude Code does not record an end for every text in its queue, so none
	// is counted: a text waits until it shows up or its turn ends.
	settle := func(text string) {
		// The queue holds only the text of a message, not its images.
		for strings.HasSuffix(text, "\n[image]") {
			text = strings.TrimSuffix(text, "\n[image]")
		}
		if at := slices.IndexFunc(queued, func(q Message) bool { return q.Text == text }); at >= 0 {
			queued = slices.Delete(queued, at, at+1)
		}
	}
	lines := bufio.NewScanner(bytes.NewReader(out))
	lines.Buffer(nil, maxOutput)
	for lines.Scan() {
		var event struct {
			Kind string
			At   time.Time
			Text string
			More int
			Size int64
		}
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue
		}
		message := Message{Who: event.Kind, At: event.At, Text: strings.TrimSpace(event.Text), More: event.More}
		switch event.Kind {
		case "size":
			size = event.Size
		case User:
			messages = append(messages, message)
			settle(message.Text)
		case Claude:
			messages = append(messages, message)
		case "tool":
			if last := len(messages) - 1; last >= 0 && messages[last].Who == Tools {
				messages[last].Runs++
				messages[last].Text = message.Text
				continue
			}
			message.Who, message.Runs = Tools, 1
			messages = append(messages, message)
		case "enqueue":
			message.Who, message.Pending = "", true
			queued = append(queued, message)
		case "settled":
			settle(message.Text)
		case "empty":
			queued = nil
		}
	}
	messages = append(messages, queued...)
	texts := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Who == Tools {
			continue
		}
		if texts++; texts == count {
			return History{Messages: messages[i:]}
		}
	}
	return History{Messages: messages, Partial: size > historyWindow}
}
