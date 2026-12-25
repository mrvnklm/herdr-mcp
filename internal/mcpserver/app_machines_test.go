package mcpserver

import (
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

// A sleeping laptop is an everyday state, not a fault of herdr-core.
func TestAppToolsSayThatAMachineIsOffline(t *testing.T) {
	fake := &fakeCore{getError: &core.Error{Kind: "unavailable", Message: "laptop is unreachable: ssh me@laptop.internal: timed out"}}
	session := connectTestClient(t, newAppMachineServer(t, fake, Options{}))
	for tool, arguments := range map[string]map[string]any{
		appGetTool:    {"target": "laptop/t1"},
		appPromptTool: {"target": "laptop/t1", "text": "hello"},
	} {
		text := allText(callSessionTool(t, session, tool, arguments))
		if !strings.Contains(text, "laptop does not answer") || strings.Contains(text, "laptop.internal") {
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
