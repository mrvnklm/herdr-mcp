// Added in this fork. See "What this fork adds" in README.md.

package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/mrvnklm/herdr-mcp/internal/core"
)

// The herdr desktop app keeps its sessions in herdr-core, a separate terminal
// host the herdr TUI socket knows nothing about. Measured 2026-11-19 on the
// studio: about 20 Claude sessions under herdr server, about 18 under
// herdr-core, all of the latter invisible to agent_list. The app_* tools reach
// them through the hc command line with the same rules as agent_*: read
// freely, prompt only an agent that takes input, never answer its dialog.

const (
	appListTool   = "app_list"
	appGetTool    = "app_get"
	appReadTool   = "app_read"
	appWaitTool   = "app_wait"
	appPromptTool = "app_prompt"

	// appDefaultWait applies when --max-wait-ms is not set; appMaxWait caps
	// it either way. Plus the 10 s margin of the hc call it stays below the
	// roughly 40 s after which a remote MCP client gives up.
	appDefaultWait = 25 * time.Second
	appMaxWait     = 25 * time.Second
	// appPromptsPerMinute is the brake on a prompt injection that walks
	// every session; a person talking to the app sends far fewer.
	appPromptsPerMinute = 6
	// appDefaultLines and appMaxLines apply when --read-default-lines and
	// --read-max-lines are not set.
	appDefaultLines = 60
	appMaxLines     = 200
	// appMaxPromptRunes bounds one prompt; a voice prompt is far shorter.
	appMaxPromptRunes = 8000
)

// appOnlyInstructions replace all others under --app-only, when no herdr terminal panes exist.
const appOnlyInstructions = `This server reaches the user's Claude Code sessions in the herdr desktop app (herdr-core) with the app_* tools: app_list, app_get, app_read, app_wait, app_prompt. Targets look like t1w. Start with app_list; when the user names a session, match it by folder or title.`

const appInstructions = `

Sessions of the herdr desktop app run in herdr-core and are reached only with the app_* tools: app_list, app_get, app_read, app_wait, app_prompt. Their targets look like t1w. The agent_* and session_* tools reach only herdr terminal panes, whose targets look like w1:p2. When the user names a session, look in both lists.`

const appPromptSentNote = "Prompt sent without waiting; agents often take several minutes. Tell the user it is running and stop here. When the user asks for the result, check app_get for the status and app_read for the answer. Do not poll."

// appMachinesInstructions follows when the operator allowed other machines.
const appMachinesInstructions = ` Sessions on another machine have its name in front, such as %s/t1w; a target without a name is on the machine this server runs on. Allowed machines: %s. One that sleeps or is offline is missing from the sessions until it is back; app_list says so.`

var appTargetSchema = map[string]any{
	"type":        "string",
	"description": "Terminal address exactly as app_list gives it, such as t1w.",
}

func appSchema(properties map[string]any, required ...string) map[string]any {
	requiredList := make([]any, 0, len(required))
	for _, name := range required {
		requiredList = append(requiredList, name)
	}
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             requiredList,
		"additionalProperties": false,
	}
}

// registerAppTools adds the app_* tools. Like the session tools they sit
// outside register, so Reload leaves them in place and --allow-methods does
// not apply to them.
func (s *Server) registerAppTools() {
	s.addAppTool(appListTool, "agent.list",
		"List the coding agent sessions in the herdr desktop app (herdr-core), with target, status (idle, working, blocked, done, error), place in the app (space / tab) and directory. These are not in agent_list. A session on another machine has that machine's name in its target, such as laptop/t1w; machines, when present, says which of them are reachable.",
		appSchema(map[string]any{}), s.appList)
	s.addAppTool(appGetTool, "agent.get",
		"Show one herdr desktop app session: status, what it is waiting for, place in the app, title and directory. Input: target from app_list.",
		appSchema(map[string]any{"target": appTargetSchema}, "target"), s.appGet)
	s.addAppTool(appReadTool, "agent.read",
		"Read the screen of a herdr desktop app session, plus lines of history above it. While the agent works or is blocked only the screen is returned. Input: target, lines (optional).",
		appSchema(map[string]any{
			"target": appTargetSchema,
			"lines": map[string]any{
				"type":        "integer",
				"minimum":     0,
				"description": fmt.Sprintf("Lines of history above the screen, at most %d.", s.appMaxLines()),
			},
		}, "target"), s.appRead)
	s.addAppTool(appWaitTool, "agent.wait",
		"Wait briefly for a herdr desktop app session to stop working, then report its status. It returns the status when the wait runs out instead of failing; do not call it in a loop. Input: target.",
		appSchema(map[string]any{"target": appTargetSchema}, "target"), s.appWait)
	s.addAppTool(appPromptTool, "agent.prompt",
		"Send a prompt to a herdr desktop app session that is idle or done, as if the user typed it. It refuses a session that is working or waits for an answer on its screen, and anything that is not a coding agent. Input: target, text.",
		appSchema(map[string]any{
			"target": appTargetSchema,
			"text": map[string]any{
				"type":        "string",
				"minLength":   1,
				"maxLength":   appMaxPromptRunes,
				"description": "The prompt. Line breaks are allowed, other control characters are not.",
			},
		}, "target", "text"), s.appPrompt)
}

func (s *Server) addAppTool(name, likeMethod, description string, schema map[string]any, run func(context.Context, json.RawMessage) *mcp.CallToolResult) {
	tool := &mcp.Tool{
		Name:        name,
		Title:       toolTitle(name),
		Description: description,
		InputSchema: schema,
		Annotations: annotations(likeMethod),
	}
	s.MCP.AddTool(tool, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		started := time.Now()
		result := run(ctx, request.Params.Arguments)
		s.observe(name, time.Since(started), result)
		return result, nil
	})
}

type appArguments struct {
	Target string  `json:"target"`
	Lines  *int    `json:"lines"`
	Text   *string `json:"text"`
}

// decodeAppArguments rejects unknown fields and any target that is not a
// terminal address here or on an allowed machine, before hc is called at all.
func (s *Server) decodeAppArguments(tool string, arguments json.RawMessage, allowed ...string) (appArguments, error) {
	var decoded appArguments
	var raw map[string]json.RawMessage
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage("{}")
	}
	if err := json.Unmarshal(arguments, &raw); err != nil {
		return decoded, fmt.Errorf("%s takes a JSON object", tool)
	}
	for name := range raw {
		if !contains(allowed, name) {
			return decoded, fmt.Errorf("%s does not take %q", tool, name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	if err := decoder.Decode(&decoded); err != nil {
		return decoded, fmt.Errorf("%s: %v", tool, err)
	}
	if contains(allowed, "target") && s.core.CheckAddress(decoded.Target) != nil {
		return decoded, errors.New("target must be exactly one terminal address from app_list, such as t1w.")
	}
	return decoded, nil
}

func contains(list []string, value string) bool {
	for _, entry := range list {
		if entry == value {
			return true
		}
	}
	return false
}

type appSession struct {
	Target  string `json:"target"`
	Agent   string `json:"agent"`
	Status  string `json:"status"`
	Waiting string `json:"waiting_for,omitempty"`
	Where   string `json:"where,omitempty"`
	Title   string `json:"title,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	Turn    int    `json:"turn"`
}

func (s *Server) appList(ctx context.Context, arguments json.RawMessage) *mcp.CallToolResult {
	if _, err := s.decodeAppArguments(appListTool, arguments); err != nil {
		return errorResult(appListTool, err)
	}
	listing, err := s.core.List(ctx)
	if err != nil {
		return errorResult(appListTool, fmt.Errorf("herdr-core did not list its sessions: %w", err))
	}
	sessions := []appSession{}
	for _, entry := range listing.Terminals {
		// A terminal without an agent status is a plain program or shell:
		// nothing app_prompt may type into, so it is not listed either.
		if entry.State != "live" || entry.Status == "" {
			continue
		}
		sessions = append(sessions, appSession{
			Target: entry.Address, Agent: entry.Agent, Status: entry.Status,
			Where: entry.Where, Cwd: entry.Cwd, Turn: entry.Turn,
		})
	}
	sort.SliceStable(sessions, func(i, j int) bool {
		if a, b := core.MachineOf(sessions[i].Target), core.MachineOf(sessions[j].Target); a != b {
			return a < b
		}
		return sessions[i].Where < sessions[j].Where
	})
	payload := map[string]any{"sessions": sessions}
	if len(listing.Machines) > 0 {
		payload["machines"] = listing.Machines
	}
	result := appJSONResult(payload)
	for _, machine := range listing.Machines {
		listed := slices.ContainsFunc(listing.Terminals, func(entry core.Entry) bool { return core.MachineOf(entry.Address) == machine.Name })
		if note := machineNote(machine, listed); note != "" {
			result.Content = append(result.Content, &mcp.TextContent{Text: note})
		}
	}
	return result
}

// machineNote says why the sessions of another machine are not in the list,
// or "" when they are. The states are hc's (hc schema, 0.1.21).
func machineNote(machine core.Machine, listed bool) string {
	const missing = " Its sessions are missing from this list, not ended."
	switch machine.State {
	case "connected":
		if listed {
			return ""
		}
		// hc notices a line gone silent only after about 45 s.
		return machine.Name + " listed no sessions. It may just have gone to sleep: do not report them as ended, check app_list again in a minute."
	case "connecting", "unreachable":
		return fmt.Sprintf("%s is %s, probably asleep or offline.", machine.Name, machine.State) + missing
	case "needs_login", "needs_update":
		return fmt.Sprintf("%[1]s is waiting for the user: hc machine %[2]s %[1]s.", machine.Name, strings.TrimPrefix(machine.State, "needs_")) + missing
	case core.StateNotAdded:
		return fmt.Sprintf("herdr-core knows no machine %s: the user has to add it with hc machine add, or correct --app-machines.", machine.Name)
	}
	return fmt.Sprintf("%s is in state %q.", machine.Name, machine.State) + missing
}

func (s *Server) appGet(ctx context.Context, arguments json.RawMessage) *mcp.CallToolResult {
	decoded, err := s.decodeAppArguments(appGetTool, arguments, "target")
	if err != nil {
		return errorResult(appGetTool, err)
	}
	terminal, err := s.core.Get(ctx, decoded.Target)
	if err != nil {
		return errorResult(appGetTool, appCoreError(decoded.Target, err))
	}
	if terminal.State != "live" {
		return errorResult(appGetTool, fmt.Errorf("%s has finished; it is no longer a running session.", decoded.Target))
	}
	if terminal.AgentState() == "" {
		return errorResult(appGetTool, fmt.Errorf("%s runs no coding agent.", decoded.Target))
	}
	return appJSONResult(sessionFromTerminal(terminal))
}

func sessionFromTerminal(terminal core.Terminal) appSession {
	session := appSession{
		Target: terminal.Address, Agent: terminal.Status.App, Status: terminal.Status.State,
		Where: terminal.Labels["where"], Title: terminal.Title, Cwd: terminal.Cwd, Turn: terminal.Turn,
	}
	if terminal.Status.State == "blocked" {
		session.Waiting = terminal.Status.Message
	}
	return session
}

func (s *Server) appRead(ctx context.Context, arguments json.RawMessage) *mcp.CallToolResult {
	decoded, err := s.decodeAppArguments(appReadTool, arguments, "target", "lines")
	if err != nil {
		return errorResult(appReadTool, err)
	}
	lines := appDefaultLines
	if s.readDefaultLines > 0 {
		lines = s.readDefaultLines
	}
	if decoded.Lines != nil {
		lines = *decoded.Lines
	}
	if maxLines := s.appMaxLines(); lines > maxLines {
		lines = maxLines
	}
	if lines < 0 {
		lines = 0
	}
	screen, err := s.core.Read(ctx, decoded.Target, lines)
	if err != nil {
		return errorResult(appReadTool, appCoreError(decoded.Target, err))
	}
	content := []mcp.Content{&mcp.TextContent{Text: screen.Text}}
	if !screen.Complete {
		why := screen.Why
		if why == "" {
			why = "busy"
		}
		content = append(content, &mcp.TextContent{Text: fmt.Sprintf("The session is %s, so this is only its screen without history. Read further back once app_get reports idle or done.", why)})
	}
	return &mcp.CallToolResult{Content: content}
}

// appMaxLines is the history cap: --read-max-lines when set.
func (s *Server) appMaxLines() int {
	if s.readMaxLines > 0 {
		return s.readMaxLines
	}
	return appMaxLines
}

func (s *Server) appWait(ctx context.Context, arguments json.RawMessage) *mcp.CallToolResult {
	decoded, err := s.decodeAppArguments(appWaitTool, arguments, "target")
	if err != nil {
		return errorResult(appWaitTool, err)
	}
	wait := appDefaultWait
	if s.maxWaitMS > 0 {
		wait = time.Duration(s.maxWaitMS) * time.Millisecond
	}
	if wait > appMaxWait {
		wait = appMaxWait
	}
	result, err := s.core.Wait(ctx, decoded.Target, wait)
	if err != nil {
		return errorResult(appWaitTool, appCoreError(decoded.Target, err))
	}
	payload := map[string]any{"target": decoded.Target, "status": result.Status, "reason": result.Reason, "turn": result.Turn}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: mustJSON(payload)},
		&mcp.TextContent{Text: appWaitNote(result)},
	}}
}

func appWaitNote(result core.WaitResult) string {
	const noLoop = " Do not call app_wait again in a loop."
	switch {
	case result.Exited():
		return "The session has ended. Tell the user."
	case result.Status == "":
		return "The session runs no coding agent any more. Tell the user."
	case result.Status == "working":
		return "The agent is still working; agents often take several minutes. Tell the user what it is doing (app_read shows its screen) and check again with app_get only when they ask." + noLoop
	case result.Status == "blocked":
		return "The agent is blocked: it waits for an answer or an approval on its screen. Tell the user now and let them decide; do not answer for them." + noLoop
	case result.Status == "idle" || result.Status == "done":
		return fmt.Sprintf("The agent has stopped (status %s). Read its answer with app_read now.", result.Status)
	default:
		return fmt.Sprintf("The agent is in status %q. Tell the user and check again with app_get only when they ask.", result.Status) + noLoop
	}
}

func (s *Server) appPrompt(ctx context.Context, arguments json.RawMessage) *mcp.CallToolResult {
	decoded, err := s.decodeAppArguments(appPromptTool, arguments, "target", "text")
	if err != nil {
		return errorResult(appPromptTool, err)
	}
	text, err := appPromptText(decoded.Text)
	if err != nil {
		return errorResult(appPromptTool, err)
	}
	if err := s.appPromptAllowed(time.Now()); err != nil {
		return errorResult(appPromptTool, err)
	}
	terminal, err := s.core.Get(ctx, decoded.Target)
	if err != nil {
		return errorResult(appPromptTool, fmt.Errorf("Nothing was sent. %w", appCoreError(decoded.Target, err)))
	}
	if terminal.State != "live" {
		return errorResult(appPromptTool, fmt.Errorf("%s has finished. Nothing was sent; tell the user.", decoded.Target))
	}
	// Without an agent status the terminal runs a shell or a plain program,
	// where the prompt and its Enter would run as a command.
	state := terminal.AgentState()
	switch state {
	case "idle", "done":
	case "":
		return errorResult(appPromptTool, fmt.Errorf("%s runs no coding agent. Nothing was sent; tell the user.", decoded.Target))
	case "working":
		return errorResult(appPromptTool, fmt.Errorf("%s is still working. Nothing was sent; tell the user and send it once app_get reports idle or done.", decoded.Target))
	case "blocked":
		return errorResult(appPromptTool, fmt.Errorf("%s waits for an answer on its screen (%s). Nothing was sent; tell the user and do not answer for them.", decoded.Target, terminal.Status.Message))
	default:
		return errorResult(appPromptTool, fmt.Errorf("%s is in status %q. Nothing was sent; tell the user.", decoded.Target, state))
	}
	// The status word outlives Claude when it exits into a nested shell, so
	// the foreground program decides.
	if !terminal.RunsClaude() {
		return errorResult(appPromptTool, fmt.Errorf("Claude is not the foreground program of %s any more. Nothing was sent; tell the user.", decoded.Target))
	}
	// hc types into an idle agent only while it is still idle. "done" has no
	// such guard in hc (--if takes only idle or working, 0.1.21); hc still
	// refuses a blocked agent on its own. Between the check above and the
	// typing, which waits for about 3 s of quiet, Claude could exit; that
	// window stays open until hc can check "done" itself.
	sent, err := s.core.Send(ctx, decoded.Target, text, state == "idle")
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			s.logLine("tool %s timed out sending %d characters to %s", appPromptTool, utf8.RuneCountInString(text), decoded.Target)
			return errorResult(appPromptTool, fmt.Errorf("herdr-core did not confirm in time; the prompt to %s is probably still being delivered (a half-typed draft can hold it for up to a minute). Do not send it again. Tell the user and check app_read in a minute.", decoded.Target))
		case core.Kind(err) == "unavailable" && strings.Contains(err.Error(), "nothing was typed"):
			return errorResult(appPromptTool, fmt.Errorf("%s is still starting. Nothing was sent; wait about 10 seconds and send it once more.", decoded.Target))
		case contains([]string{"blocked", "status_mismatch", "finished", "not_found"}, core.Kind(err)):
			return errorResult(appPromptTool, fmt.Errorf("Nothing was sent to %s: %v. Tell the user instead of retrying.", decoded.Target, err))
		}
		return errorResult(appPromptTool, fmt.Errorf("Sending to %s failed (%v); it may still have arrived. Check app_read before sending again.", decoded.Target, lineError(decoded.Target, err)))
	}
	s.logLine("tool %s sent %d characters to %s (status %s, started %s)", appPromptTool, utf8.RuneCountInString(text), decoded.Target, optional(sent.Status), optional(sent.Started))
	payload := map[string]any{"target": decoded.Target, "sent": true, "status": sent.Status, "started": sent.Started}
	note := appPromptSentNote
	switch {
	case sent.Status == nil || (*sent.Status != "idle" && *sent.Status != "done"):
		note = fmt.Sprintf("The text went in while %s reported status %s, not idle or done. Tell the user exactly that and check app_read; do not send it again.", decoded.Target, optional(sent.Status))
	case sent.Started != nil && !*sent.Started:
		note = "The text went in but the agent did not start working within a few seconds. Check app_read once and tell the user what it shows; do not send it again."
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: mustJSON(payload)},
		&mcp.TextContent{Text: note},
	}}
}

// appPromptAllowed counts the app_prompt calls of the last minute, refused
// ones included, against appPromptsPerMinute.
func (s *Server) appPromptAllowed(now time.Time) error {
	if !s.appPrompts.take(now, appPromptsPerMinute, time.Minute) {
		return fmt.Errorf("%d prompts in the last minute is the limit. Nothing was sent; tell the user.", appPromptsPerMinute)
	}
	return nil
}

// recentCalls holds the times of the calls a limit still counts.
type recentCalls struct {
	mu    sync.Mutex
	times []time.Time
}

// take records a call at now, unless limit calls already lie within window.
func (r *recentCalls) take(now time.Time, limit int, window time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.times = slices.DeleteFunc(r.times, func(at time.Time) bool { return now.Sub(at) >= window })
	if len(r.times) >= limit {
		return false
	}
	r.times = append(r.times, now)
	return true
}

// optional renders a pointer for a log line or a note.
func optional[T any](value *T) string {
	if value == nil {
		return "unknown"
	}
	return fmt.Sprint(*value)
}

// appPromptText allows line breaks and tabs but no other control characters:
// an escape sequence in a pasted prompt could steer the terminal itself.
func appPromptText(text *string) (string, error) {
	if text == nil || strings.TrimSpace(*text) == "" {
		return "", errors.New("text must not be empty.")
	}
	if utf8.RuneCountInString(*text) > appMaxPromptRunes {
		return "", fmt.Errorf("text is longer than %d characters.", appMaxPromptRunes)
	}
	if !utf8.ValidString(*text) || strings.IndexFunc(*text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) >= 0 {
		return "", errors.New("text may contain line breaks but no other control characters.")
	}
	// In Claude Code a leading ! runs a shell command, / opens a command or
	// picker that the next prompt would answer, and # writes to memory.
	if first := strings.TrimLeftFunc(*text, unicode.IsSpace)[0]; first == '!' || first == '/' || first == '#' {
		return "", fmt.Errorf("text must not start with %q: Claude Code treats that as a command, not a prompt. Start with a word.", first)
	}
	return *text, nil
}

func appCoreError(target string, err error) error {
	switch core.Kind(err) {
	case "not_found":
		return fmt.Errorf("There is no session %s in the herdr desktop app; check app_list.", target)
	case "finished":
		return fmt.Errorf("%s has finished; it is no longer a running session.", target)
	}
	if line := lineError(target, err); line != err {
		return fmt.Errorf("%w. Tell the user.", line)
	}
	return fmt.Errorf("herdr-core did not answer for %s: %w", target, err)
}

// lineError replaces an error about the line to another machine and returns
// every other one as it is. hc's text names the ssh target, which stays here.
func lineError(target string, err error) error {
	machine, kind := core.MachineOf(target), core.Kind(err)
	switch {
	case machine == "":
		return err
	case kind == "unavailable" && strings.Contains(err.Error(), "needs a login"):
		return fmt.Errorf("%[1]s is waiting for the user: hc machine login %[1]s", machine)
	case kind == "machine_unknown":
		return fmt.Errorf("herdr-core knows no machine %s", machine)
	case kind == "unavailable" || errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s does not answer right now, probably asleep or offline; app_list shows when it is back", machine)
	}
	return err
}

func appJSONResult(value any) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: mustJSON(value)}}}
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, err.Error())
	}
	return string(encoded)
}
