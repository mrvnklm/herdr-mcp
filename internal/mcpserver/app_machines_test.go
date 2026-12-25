package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mrvnklm/herdr-mcp/internal/core"
)

const appMachineList = `{"machines":[{"name":"laptop","state":"%STATE%","why":"ssh me@laptop.internal: timed out"},{"name":"vps","state":"connected"}],"terminals":[
	{"address":"laptop/t1","agent":"claude-code","cwd":"/a","state":"live","status":"done","turn":2,"where":"alpha / 1"},
	{"address":"vps/t5","agent":"claude-code","cwd":"/v","state":"live","status":"done","turn":2,"where":"alpha / 2"},
	{"address":"t2","agent":"claude-code","cwd":"/b","state":"live","status":"done","turn":4,"where":"zeta / 1"}]}`

func newAppMachineServer(t *testing.T, fake *fakeCore, options Options) *Server {
	t.Helper()
	server := newAppServer(t, fake, options)
	server.core = core.NewWithRunner(fake.run, "laptop")
	return server
}

// Own sessions come first; those of another machine carry its name, and a
// machine nobody allowed does not show up at all.
func TestAppListShowsAllowedMachines(t *testing.T) {
	fake := &fakeCore{list: strings.ReplaceAll(appMachineList, "%STATE%", "connected")}
	text := resultText(callSessionTool(t, connectTestClient(t, newAppMachineServer(t, fake, Options{})), appListTool, map[string]any{}))
	if !strings.Contains(text, `"target":"laptop/t1"`) || !strings.Contains(text, `{"name":"laptop","state":"connected"}`) || strings.Contains(text, "vps") {
		t.Fatalf("result = %s", text)
	}
	if strings.Index(text, `"t2"`) > strings.Index(text, `"laptop/t1"`) {
		t.Fatalf("own sessions do not come first: %s", text)
	}
}

// Without the note Claude would take the missing sessions for closed ones.
// How the machine is reached stays inside.
func TestAppListSaysWhichMachineIsOffline(t *testing.T) {
	fake := &fakeCore{list: strings.ReplaceAll(appMachineList, "%STATE%", "unreachable")}
	text := allText(callSessionTool(t, connectTestClient(t, newAppMachineServer(t, fake, Options{})), appListTool, map[string]any{}))
	if !strings.Contains(text, "laptop is unreachable") || !strings.Contains(text, "missing") || strings.Contains(text, "laptop.internal") {
		t.Fatalf("result = %s", text)
	}
}

func TestAppListWithoutMachinesStaysAsItWas(t *testing.T) {
	fake := &fakeCore{list: strings.ReplaceAll(appMachineList, "%STATE%", "connected")}
	text := allText(callSessionTool(t, connectTestClient(t, newAppServer(t, fake, Options{})), appListTool, map[string]any{}))
	if strings.Contains(text, "laptop") || strings.Contains(text, "machines") || !strings.Contains(text, `"t2"`) {
		t.Fatalf("result = %s", text)
	}
}

func TestAppPromptReachesAnAllowedMachine(t *testing.T) {
	fake := &fakeCore{terminals: map[string]string{"laptop/t1": appTerminal("laptop/t1", "idle"), "vps/t1": appTerminal("vps/t1", "idle")}}
	session := connectTestClient(t, newAppMachineServer(t, fake, Options{}))
	if result := callSessionTool(t, session, appPromptTool, map[string]any{"target": "vps/t1", "text": "hello"}); !result.IsError || len(fake.calls) != 0 {
		t.Fatalf("vps/t1: %s, calls %q", allText(result), fake.calls)
	}
	if result := callSessionTool(t, session, appPromptTool, map[string]any{"target": "laptop/t1", "text": "hello"}); result.IsError {
		t.Fatalf("laptop/t1: %s", allText(result))
	}
	sends := fake.recorded("send")
	if len(sends) != 1 || sends[0][len(sends[0])-2] != "laptop/t1" {
		t.Fatalf("sends = %q", sends)
	}
}

// A laptop that just fell asleep still counts as connected for about 45 s
// (hc 0.1.21) while its sessions are already gone from the list.
func TestAppListDoubtsAConnectedMachineWithoutSessions(t *testing.T) {
	fake := &fakeCore{list: `{"machines":[{"name":"laptop","state":"connected"}],"terminals":[{"address":"t2","agent":"claude-code","state":"live","status":"done"}]}`}
	text := allText(callSessionTool(t, connectTestClient(t, newAppMachineServer(t, fake, Options{})), appListTool, map[string]any{}))
	if !strings.Contains(text, "laptop listed no sessions") || !strings.Contains(text, "do not report them as ended") {
		t.Fatalf("result = %s", text)
	}
}

// Asleep comes back on its own; these three need the user.
func TestAppListNamesWhatTheUserHasToDo(t *testing.T) {
	for state, want := range map[string]string{
		"needs_login":  "hc machine login laptop",
		"needs_update": "hc machine update laptop",
		"":             "hc machine add",
	} {
		list := `{"machines":[{"name":"laptop","state":"` + state + `"}],"terminals":[]}`
		if state == "" {
			list = `{"machines":null,"terminals":[]}`
		}
		text := allText(callSessionTool(t, connectTestClient(t, newAppMachineServer(t, &fakeCore{list: list}, Options{})), appListTool, map[string]any{}))
		if !strings.Contains(text, want) || strings.Contains(text, "asleep") {
			t.Fatalf("%q: %s", state, text)
		}
	}
}

// hc says "unavailable" at once when it knows the line is down and nothing
// at all, for longer than a call may take, while the line hangs.
func TestAppToolsSayThatAMachineIsOffline(t *testing.T) {
	for _, failure := range []error{
		&core.Error{Kind: "unavailable", Message: "laptop is unreachable: cannot reach me@laptop.internal: timed out"},
		fmt.Errorf("hc get did not answer in time: %w", context.DeadlineExceeded),
	} {
		session := connectTestClient(t, newAppMachineServer(t, &fakeCore{getError: failure}, Options{AppNew: true}))
		for tool, want := range map[string]string{appGetTool: "", appPromptTool: "Nothing was sent", appNewTool: "Nothing was started"} {
			arguments := map[string]any{"target": "laptop/t1"}
			if tool == appPromptTool {
				arguments["text"] = "hello"
			}
			text := allText(callSessionTool(t, session, tool, arguments))
			if !strings.Contains(text, "laptop does not answer") || !strings.Contains(text, want) || strings.Contains(text, "laptop.internal") {
				t.Fatalf("%s: %s", tool, text)
			}
		}
	}
}

func TestAppGetSaysThatAMachineNeedsALogin(t *testing.T) {
	fake := &fakeCore{getError: &core.Error{Kind: "unavailable", Message: "laptop needs a login typed by a person"}}
	text := allText(callSessionTool(t, connectTestClient(t, newAppMachineServer(t, fake, Options{})), appGetTool, map[string]any{"target": "laptop/t1"}))
	if !strings.Contains(text, "hc machine login laptop") || strings.Contains(text, "asleep") {
		t.Fatalf("result = %s", text)
	}
}

// The line can break between looking at a session and typing into it. The
// answer keeps the doubt and leaves out how the machine is reached.
func TestAFailureOnTheWayKeepsTheTargetInside(t *testing.T) {
	broken := &core.Error{Kind: "unavailable", Message: "laptop is unreachable: cannot reach me@laptop.internal: timed out"}
	fake := &fakeCore{
		terminals: map[string]string{"laptop/t1": strings.Replace(appSource("idle"), `"address":"t1"`, `"address":"laptop/t1"`, 1)},
		sendError: broken, runError: broken,
	}
	session := connectTestClient(t, newAppMachineServer(t, fake, Options{AppNew: true}))
	for tool, want := range map[string]string{appPromptTool: "may still have arrived", appNewTool: "may have started anyway"} {
		arguments := map[string]any{"target": "laptop/t1"}
		if tool == appPromptTool {
			arguments["text"] = "hello"
		}
		if text := allText(callSessionTool(t, session, tool, arguments)); !strings.Contains(text, want) || strings.Contains(text, "laptop.internal") {
			t.Fatalf("%s: %s", tool, text)
		}
	}
}

func TestAppNewStartsOnTheMachineOfItsSource(t *testing.T) {
	fake := &fakeCore{
		terminals: map[string]string{"laptop/t1": strings.Replace(appSource("idle"), `"address":"t1"`, `"address":"laptop/t1"`, 1)},
		started:   []string{appTerminal("laptop/t9", "idle")},
		startedAt: "laptop/t9",
	}
	server := newAppMachineServer(t, fake, Options{AppOnly: true, AppNew: true})
	server.appNewReadyWait, server.appNewPoll = 50*time.Millisecond, time.Millisecond
	result := callAppNew(t, server, map[string]any{"target": "laptop/t1"})
	if result.IsError || !strings.Contains(allText(result), `"target":"laptop/t9"`) {
		t.Fatalf("result = %s", allText(result))
	}
	if runs := fake.recorded("run"); len(runs) != 1 || !strings.Contains(strings.Join(runs[0], " "), "--on laptop") {
		t.Fatalf("runs = %q", runs)
	}
}

func TestInstructionsNameTheMachines(t *testing.T) {
	with := serverInstructions(Options{AppOnly: true, Core: core.NewWithRunner(nil, "laptop")})
	without := serverInstructions(Options{AppOnly: true, Core: core.NewWithRunner(nil)})
	if !strings.Contains(with, "laptop/t1w") || strings.Contains(without, "laptop") || strings.Contains(without, "machine") {
		t.Fatalf("with = %s\nwithout = %s", with, without)
	}
}
