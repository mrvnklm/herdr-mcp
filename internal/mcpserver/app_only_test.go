package mcpserver

import (
	"strings"
	"testing"

	"github.com/mrvnklm/herdr-mcp/internal/core"
)

func TestAppOnlyExposesOnlyTheAppTools(t *testing.T) {
	names := listToolNames(t, connectTestClient(t, newAppServer(t, &fakeCore{}, Options{AppOnly: true})))
	if len(names) != 5 {
		t.Fatalf("app-only exposes %d tools, want the 5 app_* tools: %v", len(names), names)
	}
	for name := range names {
		if !strings.HasPrefix(name, "app_") {
			t.Fatalf("app-only exposes %s", name)
		}
	}
}

func TestAppOnlyInstructionsDoNotMentionPanes(t *testing.T) {
	text := serverInstructions(Options{AppOnly: true, Core: core.NewWithRunner((&fakeCore{}).run)})
	for _, word := range []string{"agent_", "session_", "w1:p2", "pane"} {
		if strings.Contains(text, word) {
			t.Fatalf("app-only instructions mention %q: %s", word, text)
		}
	}
}

func TestAppOnlyNeedsAppAndNoSessionTools(t *testing.T) {
	for _, options := range []Options{
		{AppOnly: true},
		{AppOnly: true, Core: core.NewWithRunner((&fakeCore{}).run), SessionActions: true},
		{AppOnly: true, Core: core.NewWithRunner((&fakeCore{}).run), SessionNew: true},
	} {
		if _, err := New(options); err == nil {
			t.Fatalf("New accepted %+v", options)
		}
	}
}
