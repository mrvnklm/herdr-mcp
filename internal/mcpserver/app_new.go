// Added in this fork. See "What this fork adds" in README.md.

package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/mrvnklm/herdr-mcp/internal/core"
)

const (
	appNewTool = "app_new"
	// appNewPerHour is the brake on a loop or a prompt injection: every start
	// is a full Claude process on the host.
	appNewPerHour = 3
	// appNewBudget bounds the whole call; it stays below the roughly 40 s
	// after which a remote MCP client gives up.
	appNewBudget = 30 * time.Second
	// defaultAppNewReadyWait is how long the new Claude gets to take input or
	// show a question. Measured 2026-12-25: about 1 s.
	defaultAppNewReadyWait = 12 * time.Second
	defaultAppNewPoll      = 300 * time.Millisecond
)

// appSpacePattern is the label by which the desktop app groups tabs.
var appSpacePattern = regexp.MustCompile(`^sp[0-9a-f]{32}$`)

const appNewInstructions = " app_new starts a further Claude Code session beside a running one; use it only when the user asks for a new session."

func (s *Server) registerAppNew() {
	s.addAppTool(appNewTool, "agent.start",
		fmt.Sprintf("Start a new Claude Code session in the herdr desktop app, in a new tab beside a running Claude session, on the same machine and in the same directory. The running session is not touched. Only when the user asks for a new session; at most %d per hour. It starts without a prompt, but starting it already runs the hooks and MCP servers configured in that directory. Once it is ready, send the first prompt with app_prompt. Input: target (the running session) from app_list. Returns the target of the new session.", appNewPerHour),
		appSchema(map[string]any{"target": appTargetSchema}, "target"), s.appNew)
}

func (s *Server) appNew(ctx context.Context, arguments json.RawMessage) *mcp.CallToolResult {
	decoded, err := s.decodeAppArguments(appNewTool, arguments, "target")
	if err != nil {
		return errorResult(appNewTool, err)
	}
	// A client that hangs up stops the call only until hc runs; from then on
	// the start is seen through.
	start, cancel := context.WithTimeout(context.WithoutCancel(ctx), appNewBudget)
	defer cancel()

	source, err := s.core.Get(ctx, decoded.Target)
	if err != nil {
		return errorResult(appNewTool, fmt.Errorf("Nothing was started. %w", appCoreError(decoded.Target, err)))
	}
	space, cwd, err := appNewPlace(source)
	if err != nil {
		return errorResult(appNewTool, fmt.Errorf("%s %w. Nothing was started; tell the user.", decoded.Target, err))
	}
	if err := s.appNewAllowed(time.Now()); err != nil {
		return errorResult(appNewTool, err)
	}

	tab := make([]byte, 16)
	_, _ = rand.Read(tab) // never fails (crypto/rand, Go 1.24)
	// The login shell gives Claude the PATH and environment of a terminal the
	// user opens; exec leaves no shell behind that a prompt could reach.
	address, err := s.core.Run(start, core.MachineOf(decoded.Target), cwd,
		[]string{"herdr.space=" + space, "herdr.tab=tb" + hex.EncodeToString(tab)},
		"zsh", "-lic", "exec claude")
	if err != nil {
		// Any other kind, such as unavailable, can follow a start that worked.
		if contains([]string{"spawn_failed", "invalid_params", "config"}, core.Kind(err)) {
			return errorResult(appNewTool, fmt.Errorf("Nothing was started: %w. Tell the user instead of retrying.", err))
		}
		return errorResult(appNewTool, fmt.Errorf("herdr-core did not confirm the start (%w); a session may have started anyway. Do not try again; check app_list and tell the user.", lineError(decoded.Target, err)))
	}
	s.logLine("tool %s started %s beside %s", appNewTool, address, decoded.Target)
	return s.appNewResult(start, address, source)
}

// appNewPlace takes the space and the directory from a session whose Claude is
// verifiably in the foreground, never from the caller. That keeps a new
// session out of directories nobody has opened Claude in. The directory is the
// one Claude runs in, not the one its terminal was launched in: after "cd"
// they differ.
func appNewPlace(source core.Terminal) (space, cwd string, err error) {
	if source.State != "live" || source.AgentState() == "" || !source.RunsClaude() {
		return "", "", errors.New("does not run Claude right now")
	}
	space, cwd = source.Labels["herdr.space"], source.Foreground.Cwd
	if !appSpacePattern.MatchString(space) {
		return "", "", errors.New("has no place in the desktop app")
	}
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
		return "", "", errors.New("has no usable directory")
	}
	return space, cwd, nil
}

// appNewResult waits until the new Claude takes input, asks something or has
// ended, and says which.
func (s *Server) appNewResult(ctx context.Context, address string, source core.Terminal) *mcp.CallToolResult {
	session := appSession{Target: address, Agent: "claude-code", Status: "starting", Cwd: source.Foreground.Cwd}
	note := "Claude is still starting or shows a question on its screen. Read it once with app_read, tell the user, and do not start another session."
	deadline := time.Now().Add(s.appNewReadyWait)
poll:
	for {
		terminal, err := s.core.Get(ctx, address)
		switch {
		case err != nil: // keeps polling: the session exists either way
		case terminal.State != "live":
			if err := s.core.Remove(ctx, address); err != nil {
				s.logLine("tool %s could not remove the ended %s: %v", appNewTool, address, err)
			}
			return errorResult(appNewTool, errors.New("The new session ended right away, so Claude does not run. Tell the user instead of retrying."))
		case terminal.Signal != nil: // --keep put a shell in its place
			return errorResult(appNewTool, fmt.Errorf("Claude was killed while starting; the new tab %s holds only a shell. Tell the user instead of retrying.", address))
		case terminal.AgentState() == "idle" && terminal.RunsClaude():
			session = sessionFromTerminal(terminal)
			note = "The new session is ready and has no prompt yet. Send the first one with app_prompt."
			break poll
		case terminal.AgentState() == "blocked":
			session = sessionFromTerminal(terminal)
			note = "The new session asks something on its screen before it takes a prompt. Tell the user and do not answer for them."
			break poll
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(s.appNewPoll)
	}
	if where := source.Labels["where"]; where != "" {
		note += fmt.Sprintf(" It is a new tab next to %q.", where)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: mustJSON(session)},
		&mcp.TextContent{Text: note},
	}}
}

// appNewAllowed counts the starts of the last hour, failed ones included,
// against appNewPerHour.
func (s *Server) appNewAllowed(now time.Time) error {
	if !s.appNewStarts.take(now, appNewPerHour, time.Hour) {
		return fmt.Errorf("%d new sessions in the last hour is the limit. Nothing was started; tell the user instead of retrying.", appNewPerHour)
	}
	return nil
}
