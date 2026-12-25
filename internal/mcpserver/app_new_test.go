package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/mrvnklm/herdr-mcp/internal/core"
)

const appTestSpace = "sp0123456789abcdef0123456789abcdef"

// appSource is an hc get answer for a Claude session placed in the app. Claude
// runs in another folder than the terminal was launched in, as after "cd".
func appSource(state string) string {
	return strings.NewReplacer(
		`"labels":{`, `"labels":{"herdr.space":"`+appTestSpace+`","herdr.tab":"tb00000000000000000000000000000001",`,
		`"name":"2.1.328"`, `"name":"2.1.328","cwd":"/Users/someone/project/api"`,
	).Replace(appTerminal("t1", state))
}

func appStarting() string {
	return `{"address":"t9","cwd":"/Users/someone/project/api","state":"live","status":null,"foreground":null}`
}

func appExited() string {
	return `{"address":"t9","cwd":"/Users/someone/project/api","state":"finished","status":null,"foreground":null,"exit_code":1}`
}

func newAppNewServer(t *testing.T, fake *fakeCore) *Server {
	t.Helper()
	if fake.terminals == nil {
		fake.terminals = map[string]string{"t1": appSource("working")}
	}
	if fake.started == nil {
		fake.started = []string{appTerminal("t9", "idle")}
	}
	server := newAppServer(t, fake, Options{AppOnly: true, AppNew: true})
	server.appNewReadyWait = 50 * time.Millisecond
	server.appNewPoll = time.Millisecond
	return server
}

func callAppNew(t *testing.T, server *Server, arguments map[string]any) *mcp.CallToolResult {
	t.Helper()
	return callSessionTool(t, connectTestClient(t, server), appNewTool, arguments)
}

func TestAppNewNeedsItsFlagAndTheApp(t *testing.T) {
	without := listToolNames(t, connectTestClient(t, newAppServer(t, &fakeCore{}, Options{AppOnly: true})))
	if _, found := without[appNewTool]; found {
		t.Fatal("app_new registered without --app-new")
	}
	tool, found := listToolNames(t, connectTestClient(t, newAppNewServer(t, &fakeCore{})))[appNewTool]
	if !found {
		t.Fatal("app_new missing with --app-new")
	}
	if tool.Annotations.ReadOnlyHint || *tool.Annotations.DestructiveHint {
		t.Fatalf("annotations = %+v", tool.Annotations)
	}
	if _, err := New(Options{AppNew: true}); err == nil {
		t.Fatal("--app-new accepted without --app")
	}
	client := core.NewWithRunner((&fakeCore{}).run)
	for _, appOnly := range []bool{true, false} {
		if strings.Contains(serverInstructions(Options{Core: client, AppOnly: appOnly}), appNewTool) {
			t.Fatal("instructions name app_new without --app-new")
		}
		if !strings.Contains(serverInstructions(Options{Core: client, AppOnly: appOnly, AppNew: true}), appNewTool) {
			t.Fatal("instructions do not name app_new")
		}
	}
}

// The new session gets the space and the folder of the running one, a tab of
// its own and nothing else: no prompt, no argument of the caller.
func TestAppNewStartsClaudeBesideTheSource(t *testing.T) {
	fake := &fakeCore{}
	result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
	text := allText(result)
	if result.IsError || !strings.Contains(text, `"target":"t9"`) || !strings.Contains(text, `"status":"idle"`) || !strings.Contains(text, "app_prompt") {
		t.Fatalf("result = %s", text)
	}
	runs := fake.recorded("run")
	if len(runs) != 1 {
		t.Fatalf("runs = %q", runs)
	}
	tab := ""
	for i, argument := range runs[0] {
		if strings.HasPrefix(argument, "herdr.tab=") {
			tab, runs[0][i] = argument, "TAB"
		}
	}
	if !regexp.MustCompile(`^herdr\.tab=tb[0-9a-f]{32}$`).MatchString(tab) || strings.HasSuffix(tab, "tb00000000000000000000000000000001") {
		t.Fatalf("tab = %q", tab)
	}
	want := []string{"run", "--json", "--bg", "--keep", "--no-parent", "--cwd", "/Users/someone/project/api",
		"--label", "herdr.space=" + appTestSpace, "--label", "TAB", "--", "zsh", "-lic", "exec claude"}
	if !slices.Equal(runs[0], want) {
		t.Fatalf("run = %q", runs[0])
	}
	if sends := fake.recorded("send"); len(sends) != 0 {
		t.Fatalf("typed into a session: %q", sends)
	}
}

// Only a folder in which Claude verifiably runs right now is used.
func TestAppNewRefusesASourceWithoutClaude(t *testing.T) {
	source := appSource("idle")
	for name, terminal := range map[string]string{
		"a shell":              strings.Replace(appSource(""), `"argv":["claude"`, `"argv":["zsh"`, 1),
		"Claude has exited":    strings.Replace(source, `"argv":["claude"`, `"argv":["zsh"`, 1),
		"finished":             strings.Replace(source, `"state":"live"`, `"state":"finished"`, 1),
		"not in the app":       strings.Replace(source, appTestSpace, "", 1),
		"a made-up space":      strings.Replace(source, appTestSpace, "sp1,herdr.tab=x", 1),
		"no folder":            strings.Replace(source, "/Users/someone/project/api", "", 1),
		"a folder with ..":     strings.Replace(source, "/Users/someone/project/api", "/Users/someone/../other", 1),
		"another agent":        strings.Replace(source, `"argv":["claude"`, `"argv":["codex"`, 1),
		"no foreground at all": `{"address":"t1","state":"live","status":{"app":"claude-code","state":"idle"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeCore{terminals: map[string]string{"t1": terminal}}
			result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
			if !result.IsError || !strings.Contains(resultText(result), "Nothing was started") || len(fake.recorded("run")) != 0 {
				t.Fatalf("result = %s, runs = %q", resultText(result), fake.recorded("run"))
			}
		})
	}
}

func TestAppNewTakesNothingButATarget(t *testing.T) {
	fake := &fakeCore{}
	server := newAppNewServer(t, fake)
	for _, arguments := range []map[string]any{
		{},
		{"target": "vps/t1"},
		{"target": "t1", "cwd": "/etc"},
		{"target": "t1", "text": "hello"},
		{"target": "t1", "label": "x"},
		{"target": "t1", "args": []string{"--continue"}},
	} {
		if result := callAppNew(t, server, arguments); !result.IsError {
			t.Fatalf("%v accepted", arguments)
		}
	}
	if len(fake.calls) != 0 {
		t.Fatalf("reached hc: %q", fake.calls)
	}
}

func TestAppNewWaitsUntilClaudeTakesInput(t *testing.T) {
	fake := &fakeCore{started: []string{appStarting(), appStarting(), appTerminal("t9", "idle")}}
	text := allText(callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"}))
	if !strings.Contains(text, `"status":"idle"`) || !strings.Contains(text, "ready") {
		t.Fatalf("result = %s", text)
	}
}

// A trust or login screen is the user's to answer.
func TestAppNewReportsAQuestionInsteadOfAnsweringIt(t *testing.T) {
	fake := &fakeCore{started: []string{appTerminal("t9", "blocked")}}
	result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
	text := allText(result)
	if result.IsError || !strings.Contains(text, "dialog open") || !strings.Contains(text, "do not answer") {
		t.Fatalf("result = %s", text)
	}
}

func TestAppNewSaysWhenClaudeIsStillStarting(t *testing.T) {
	fake := &fakeCore{started: []string{appStarting()}}
	result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
	text := allText(result)
	if result.IsError || !strings.Contains(text, "t9") || !strings.Contains(text, "still starting") || len(fake.recorded("rm")) != 0 {
		t.Fatalf("result = %s", text)
	}
}

func TestAppNewRemovesASessionThatEndedAtOnce(t *testing.T) {
	fake := &fakeCore{started: []string{appStarting(), appExited()}}
	result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
	if !result.IsError || !strings.Contains(resultText(result), "ended right away") {
		t.Fatalf("result = %s", resultText(result))
	}
	if removed := fake.recorded("rm"); len(removed) != 1 || removed[0][len(removed[0])-1] != "t9" {
		t.Fatalf("rm = %q", removed)
	}
}

// A run that did not answer in time may still have started a session; a
// second try would start another one.
func TestAppNewSaysWhetherASessionMayExist(t *testing.T) {
	for _, testCase := range []struct {
		err  error
		want string
	}{
		{&core.Error{Kind: "spawn_failed", Message: "no such directory"}, "Nothing was started"},
		{fmt.Errorf("hc run did not answer in time: %w", context.DeadlineExceeded), "may have started"},
		{&core.Error{Kind: "unavailable", Message: "the core restarted while this ran"}, "may have started"},
	} {
		fake := &fakeCore{runError: testCase.err}
		result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
		if !result.IsError || !strings.Contains(resultText(result), testCase.want) {
			t.Fatalf("%v: result = %s", testCase.err, resultText(result))
		}
	}
}

// Every start counts, a failed one too; a refused target does not.
func TestAppNewIsLimitedPerHour(t *testing.T) {
	fake := &fakeCore{runError: errors.New("hc run failed")}
	server := newAppNewServer(t, fake)
	for range 5 {
		callAppNew(t, server, map[string]any{"target": "t2"})
	}
	for range 3 {
		callAppNew(t, server, map[string]any{"target": "t1"})
	}
	result := callAppNew(t, server, map[string]any{"target": "t1"})
	if !result.IsError || !strings.Contains(resultText(result), "limit") || len(fake.recorded("run")) != 3 {
		t.Fatalf("result = %s, runs = %d", resultText(result), len(fake.recorded("run")))
	}
	if server.appNewAllowed(time.Now().Add(59*time.Minute)) == nil {
		t.Fatal("the limit expired within the hour")
	}
	if err := server.appNewAllowed(time.Now().Add(61 * time.Minute)); err != nil {
		t.Fatalf("the limit did not expire: %v", err)
	}
}

func TestAppNewLeavesALogLine(t *testing.T) {
	server := newAppNewServer(t, &fakeCore{})
	var lines []string
	server.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	callAppNew(t, server, map[string]any{"target": "t1"})
	if len(lines) != 1 || !strings.Contains(lines[0], "t9") || !strings.Contains(lines[0], "t1") {
		t.Fatalf("log = %q", lines)
	}
}

// hc --keep replaces a program killed by a signal with a shell, so the
// terminal stays live without Claude (measured 2026-12-25, hc 0.1.21).
func TestAppNewReportsAClaudeKilledWhileStarting(t *testing.T) {
	fake := &fakeCore{started: []string{appStarting(), `{"address":"t9","state":"live","status":null,"signal":9,"foreground":{"argv":["/bin/zsh","-l"]}}`}}
	result := callAppNew(t, newAppNewServer(t, fake), map[string]any{"target": "t1"})
	if !result.IsError || !strings.Contains(resultText(result), "only a shell") {
		t.Fatalf("result = %s", allText(result))
	}
}

// Once hc runs, a hang-up no longer stops the start; before that it does.
func TestAppNewSeesAStartThroughForACallerWhoHungUp(t *testing.T) {
	fake := &fakeCore{}
	server := newAppNewServer(t, fake)
	ctx, cancel := context.WithCancel(context.Background())
	server.core = core.NewWithRunner(func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "run" {
			cancel()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return fake.run(ctx, args...)
	})
	if result := server.appNew(ctx, []byte(`{"target":"t1"}`)); result.IsError || !strings.Contains(allText(result), "is ready") {
		t.Fatalf("result = %s", allText(result))
	}
}

func TestAppNewStartsNothingForACallerWhoHungUp(t *testing.T) {
	fake := &fakeCore{}
	server := newAppNewServer(t, fake)
	ctx, cancel := context.WithCancel(context.Background())
	server.core = core.NewWithRunner(func(ctx context.Context, args ...string) ([]byte, error) {
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return fake.run(ctx, args...)
	})
	if result := server.appNew(ctx, []byte(`{"target":"t1"}`)); !result.IsError || len(fake.recorded("run")) != 0 {
		t.Fatalf("result = %s, runs = %q", allText(result), fake.recorded("run"))
	}
}
