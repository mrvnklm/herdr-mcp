package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testSession = "0a1b2c3d-0000-4000-8000-000000000001"

// localExec stands in for hc exec: it runs the command here, with home as HOME.
func localExec(home string) Runner {
	return func(ctx context.Context, args ...string) ([]byte, error) {
		argv := args[slices.Index(args, "--")+1:]
		command := exec.CommandContext(ctx, argv[0], argv[1:]...)
		command.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		return command.Output()
	}
}

// transcriptHome holds one running Claude, pid 42, with this transcript.
func transcriptHome(t *testing.T, sessionFile, transcript string) string {
	t.Helper()
	if _, err := os.Stat("/usr/bin/jq"); err != nil {
		t.Skip("needs /usr/bin/jq")
	}
	home := t.TempDir()
	for path, content := range map[string]string{
		".claude/sessions/42.json":                        sessionFile,
		".claude/projects/-a b/" + testSession + ".jsonl": transcript,
		".claude/projects/-a b/other.jsonl":               "{}",
	} {
		path = filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// Record shapes as Claude Code 2.1.358 writes them, cut down to the fields read.
const testTranscript = `cut off by tail"}]},"timestamp":"2026-12-29T09:00:00.000Z"}
17
{"type":"user","timestamp":"2026-12-29T10:00:00.000Z","origin":{"kind":"human"},"message":{"content":"Bau \"das\" <b>jetzt</b>"}}
{"type":"user","timestamp":"2026-12-29T10:00:01.000Z","isMeta":true,"message":{"content":[{"type":"text","text":"META"}]}}
{"type":"user","timestamp":"2026-12-29T10:00:02.000Z","isCompactSummary":true,"message":{"content":"SUMMARY"}}
{"type":"user","timestamp":"2026-12-29T10:00:03.000Z","origin":{"kind":"task-notification"},"message":{"content":"<task-notification>REPORT"}}
{"type":"user","timestamp":"2026-12-29T10:00:03.000Z","message":{"content":"Another Claude session sent a message: PEER"}}
{"type":"assistant","timestamp":"2026-12-29T10:00:04.000Z","isSidechain":true,"message":{"content":[{"type":"text","text":"SIDECHAIN"}]}}
{"type":"assistant","timestamp":"2026-12-29T10:00:05.000Z","message":{"content":[{"type":"thinking","thinking":"THOUGHT"}]}}
{"type":"assistant","timestamp":"2026-12-29T10:00:06.000Z","message":{"content":[{"type":"text","text":"Ich fange an."},{"type":"tool_use","name":"Bash","input":{"command":"SECRET=1 make","description":"Tests laufen lassen"}}]}}
{"type":"user","timestamp":"2026-12-29T10:00:07.000Z","message":{"content":[{"type":"tool_result","content":"RESULT"}]}}
{"type":"assistant","timestamp":"2026-12-29T10:00:08.000Z","isVirtual":true,"message":{"content":[{"type":"tool_use","name":"VIRTUAL","input":{}}]}}
{"type":"assistant","timestamp":"2026-12-29T10:00:08.000Z","message":{"content":[{"type":"tool_use","name":"Poll","input":{}}]}}
{"type":"assistant","timestamp":"2026-12-29T10:00:09.000Z","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/x"}}]}}
{"type":"user","timestamp":"2026-12-29T10:01:00.000Z","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}
{"type":"user","timestamp":"2026-12-29T10:02:00.000Z","origin":{"kind":"human"},"message":{"content":[{"type":"image","source":{"data":"QUJD"}},{"type":"text","text":"so?"}]}}
{"type":"user","timestamp":"2026-12-29T10:03:00.000Z","message":{"content":"<command-message>finish</command-message>\n<command-name>/finish</command-name>\n<command-args>bau es</command-args>"}}
{"type":"user","timestamp":"2026-12-29T10:03:01.000Z","message":{"content":"<command-name>/mcp</command-name>\n<command-args></command-args>"}}
{"type":"assistant","message":null}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:04:00.000Z","content":"read already"}
{"type":"queue-operation","operation":"remove","timestamp":"2026-12-29T10:04:01.000Z","reason":"absorbed_mid_turn","content":"read already"}
{"type":"attachment","timestamp":"2026-12-29T10:04:00.000Z","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":"read already"}}
{"type":"attachment","timestamp":"2026-12-29T10:04:02.000Z","attachment":{"type":"queued_command","commandMode":"task-notification","origin":{"kind":"task-notification"},"prompt":"NOTIFICATION"}}
{"type":"attachment","timestamp":"2026-12-29T10:04:02.000Z","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"peer"},"prompt":"PEER"}}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:04:05.000Z","content":"taken back"}
{"type":"queue-operation","operation":"popAll","timestamp":"2026-12-29T10:04:06.000Z","content":"taken back"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:04:03.000Z","content":"lost with its process"}
{"type":"system","subtype":"turn_duration","timestamp":"2026-12-29T10:04:04.000Z"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:04:07.000Z","content":"removed"}
{"type":"queue-operation","operation":"remove","timestamp":"2026-12-29T10:04:08.000Z","content":"removed"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:04:09.000Z","content":"kept as meta"}
{"type":"user","timestamp":"2026-12-29T10:04:10.000Z","isMeta":true,"message":{"content":"kept as meta"}}
{"type":"user","timestamp":"2026-12-29T10:04:11.000Z","origin":{"kind":"human"},"message":{"content":"<hc from=\"t7\">OTHER</hc>"}}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:05:00.000Z","content":"<event kind=\"repl-eval\"></event>"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:05:01.000Z","content":"[Cross-session idle notice]"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:05:02.000Z","content":"<hc from=\"t7\">OTHER</hc>"}
{"type":"queue-operation","operation":"dequeue","timestamp":"2026-12-29T10:05:03.000Z"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:05:04.000Z","content":"<b>bold</b> and waiting"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:06:00.000Z","content":"still waiting"}
{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:07:00.000Z","content":"just taken"}
{"type":"queue-operation","operation":"remove","timestamp":"2026-12-29T10:07:01.000Z","reason":"absorbed_mid_turn","content":"just taken"}
`

func TestHistoryReadsOnlyWhatPeopleAndClaudeWrote(t *testing.T) {
	home := transcriptHome(t, `{"pid":42,"sessionId":"`+testSession+`"}`, testTranscript)
	history, err := NewWithRunner(localExec(home)).History(context.Background(), "t1", 42, 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, message := range history.Messages {
		line := message.Who + "|" + message.Text
		if message.Pending {
			line = "pending " + line
		}
		got = append(got, message.At.Format("15:04:05 ")+line)
	}
	want := []string{
		`10:00:00 user|Bau "das" <b>jetzt</b>`,
		"10:00:06 claude|Ich fange an.",
		"10:00:06 tools|Edit",
		"10:01:00 user|[Request interrupted by user]",
		"10:02:00 user|[image]\nso?",
		"10:03:00 user|/finish bau es",
		"10:03:01 user|/mcp",
		"10:04:00 user|read already",
		"10:05:04 pending |<b>bold</b> and waiting",
		"10:06:00 pending |still waiting",
		"10:07:00 pending |just taken",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if history.Messages[2].Runs != 2 || history.Partial {
		t.Fatalf("history = %+v", history)
	}
}

// Each record alone must take the text out of the queue, and none of the texts
// that programs queue may show up.
func TestHistoryTellsWhatStillWaits(t *testing.T) {
	enqueue := func(text string) string {
		return `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-29T10:00:00.000Z","content":"` + text + `"}` + "\n"
	}
	cases := map[string]struct {
		transcript string
		want       int
	}{
		"waiting":              {enqueue("a"), 1},
		"turn ended":           {enqueue("a") + `{"type":"system","subtype":"turn_duration"}`, 0},
		"turn goes on":         {enqueue("a") + `{"type":"system","subtype":"informational"}`, 1},
		"taken back":           {enqueue("a") + `{"type":"queue-operation","operation":"popAll","content":"a"}`, 0},
		"removed":              {enqueue("a") + `{"type":"queue-operation","operation":"remove","content":"a"}`, 0},
		"read, not yet stored": {enqueue("a") + `{"type":"queue-operation","operation":"remove","reason":"absorbed_mid_turn","content":"a"}`, 1},
		"read with images":     {enqueue("[Image #1] a") + `{"type":"attachment","timestamp":"2026-12-29T10:00:01.000Z","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":[{"type":"text","text":"[Image #1] a"},{"type":"image"},{"type":"image"}]}}`, 0},
		"event":                {enqueue("<event kind='x'>"), 0},
		"task-notification":    {enqueue("<task-notification>"), 0},
		"cross-session":        {enqueue("<cross-session-message from='x'>"), 0},
		"agent-message":        {enqueue("<agent-message from='x'>"), 0},
		"hc from a terminal":   {enqueue("<hc from='t7'>"), 0},
		"cross-session notice": {enqueue("[Cross-session idle notice]"), 0},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			home := transcriptHome(t, `{"pid":42,"sessionId":"`+testSession+`"}`, testCase.transcript)
			history, err := NewWithRunner(localExec(home)).History(context.Background(), "t1", 42, 50)
			if err != nil {
				t.Fatal(err)
			}
			waiting := 0
			for _, message := range history.Messages {
				if message.Pending {
					waiting++
				}
			}
			if waiting != testCase.want {
				t.Fatalf("%d waiting: %+v", waiting, history.Messages)
			}
		})
	}
}

func TestHistoryRefusesWhatItCannotAssign(t *testing.T) {
	cases := map[string]string{
		"no id":         `{"pid":42}`,
		"not an id":     `{"pid":42,"sessionId":"other"}`,
		"a glob":        `{"pid":42,"sessionId":"*"}`,
		"no transcript": `{"pid":42,"sessionId":"0a1b2c3d-0000-4000-8000-000000000002"}`,
	}
	for name, sessionFile := range cases {
		t.Run(name, func(t *testing.T) {
			home := transcriptHome(t, sessionFile, testTranscript)
			if history, err := NewWithRunner(localExec(home)).History(context.Background(), "t1", 42, 5); err == nil {
				t.Fatalf("history = %+v", history)
			}
		})
	}
	home := transcriptHome(t, `{"pid":42,"sessionId":"`+testSession+`"}`, testTranscript)
	copied := filepath.Join(home, ".claude/projects/-copy", testSession+".jsonl")
	if err := errors.Join(os.Mkdir(filepath.Dir(copied), 0o755), os.WriteFile(copied, []byte(testTranscript), 0o600)); err != nil {
		t.Fatal(err)
	}
	if history, err := NewWithRunner(localExec(home)).History(context.Background(), "t1", 42, 5); err == nil {
		t.Fatalf("picked one of two transcripts: %+v", history)
	}
	never := NewWithRunner(func(context.Context, ...string) ([]byte, error) { t.Fatal("reached hc"); return nil, nil })
	if _, err := never.History(context.Background(), "vps/t1", 42, 5); err == nil {
		t.Fatal("accepted a machine nobody allowed")
	}
	if _, err := never.History(context.Background(), "t1", 0, 5); err == nil {
		t.Fatal("accepted no pid")
	}
}

func TestHistoryRunsOnTheMachineOfTheSession(t *testing.T) {
	var calls [][]string
	client := NewWithRunner(recordingRunner("", &calls), "laptop")
	for _, address := range []string{"t1", "laptop/t1"} {
		if _, err := client.History(context.Background(), address, 42, 5); err != nil {
			t.Fatal(err)
		}
	}
	if slices.Contains(calls[0], "--on") || strings.Join(calls[1][3:7], " ") != "--on laptop -- /bin/bash" {
		t.Fatalf("calls = %q", calls)
	}
}

func TestParseHistory(t *testing.T) {
	event := func(kind, text string) string { return `{"kind":"` + kind + `","text":"` + text + `"}` + "\n" }
	user, tool, queue := event("user", "a"), event("tool", "Bash"), event("enqueue", "a")
	const far, empty = `{"kind":"size","size":99999999}` + "\n", `{"kind":"empty"}` + "\n"
	cases := map[string]struct {
		out     string
		count   int
		want    string
		partial bool
	}{
		"tools do not count":       {user + tool + event("user", "b") + tool + tool, 1, "b tools:2", false},
		"older ones out of reach":  {far + user, 5, "a", true},
		"enough within reach":      {far + user + event("claude", "b"), 2, "a b", false},
		"taken as the next prompt": {queue + user, 5, "a", false},
		"Claude says the same":     {queue + event("claude", "a"), 5, "a a?", false},
		"left the queue":           {queue + event("settled", "a"), 5, "", false},
		"the turn ended":           {queue + empty + event("claude", "b"), 5, "b", false},
		"another one left":         {queue + event("settled", "b"), 5, "a?", false},
		"the same text again":      {queue + queue + user, 5, "a a?", false},
		"a cut line":               {`ser","text":"x"}` + "\n" + user, 5, "a", false},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			history := parseHistory([]byte(testCase.out), testCase.count)
			var got []string
			for _, message := range history.Messages {
				text := message.Text
				if message.Who == Tools {
					text = "tools:" + string(rune('0'+message.Runs))
				}
				if message.Pending {
					text += "?"
				}
				got = append(got, text)
			}
			if strings.Join(got, " ") != testCase.want || history.Partial != testCase.partial {
				t.Fatalf("got %q, partial %v", got, history.Partial)
			}
		})
	}
}
