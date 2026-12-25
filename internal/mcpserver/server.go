// Modified from Orange-County-AI/herdr-mcp in this fork. See "What this fork adds" in README.md.

package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/mrvnklm/herdr-mcp/internal/core"
	"github.com/mrvnklm/herdr-mcp/internal/herdr"
)

const instructions = `This server exposes the active Herdr terminal session's socket API.
Each MCP tool maps directly to one Herdr method: underscores in the tool name correspond to dots in the socket method name (agent_read calls agent.read).

Common agent workflow: worktree_create or workspace_create creates a root_pane.pane_id; pane_split creates another pane_id; agent_start requires that existing pane_id and does not create panes. agent_start waits for interactive readiness when possible. Then call agent_prompt with target (agent name or pane_id) and text; use agent_wait to wait for status and agent_read with source=recent_unwrapped to read output.

Read source values are visible (rendered viewport), recent (scrollback with soft wraps), recent_unwrapped (scrollback with wraps joined; best for logs), and detection (agent detector buffer).
Use session_snapshot or the list methods to discover stable workspace, tab, pane, and agent identifiers before mutating state.
Prefer agent_prompt, agent_wait, and agent_read for agent conversations. pane_send_text and pane_send_keys are lower-level terminal input and can interleave with an agent's active turn.
Close, remove, unlink, uninstall, release, and server-stop methods are destructive. Only call them when the user explicitly intends that state change.
events_subscribe and harness-internal lifecycle reporting are intentionally omitted from this client-facing tool surface.

Session routing: most tools take an optional machine argument. Call machine_list for a live roster of local sessions and saved SSH machines with their sessions or per-host discovery errors. Copy a selector: local:<name> reaches a local socket without SSH, ssh:<profile-id>/<session> reaches that remote session, and ssh:<profile-id> uses the saved profile's configured session. Components are percent-encoded when necessary. Existing machine labels/IDs and unambiguous bare local session names work; name collisions require explicit selectors. Omit machine for the bridge startup socket. IDs are scoped per session: discover them on the intended session and keep the same selector on follow-up calls. Stopped sessions, missing sockets and protocol mismatches fail explicitly; routing never starts a server or falls back to another socket. Connections to remote sessions use SSH on first use. A connection error does not prove a mutation was not applied; inspect state on the same session before retrying. Client-scoped tools (window title, popup, announcements, live handoff) act on the attached startup client and take no machine argument.`

// defaultSlowCallThreshold is the point past which a *successful* call still
// earns a log line. This server writes no response bytes until the tool
// returns, so a call that runs this long is one an HTTP intermediary may
// already have given up on -- the client sees a dead request while the server
// sees a success, and only the log connects the two.
const defaultSlowCallThreshold = 60 * time.Second

// Caller is the Herdr transport tool calls dispatch through. Production passes
// a *herdr.Queue so calls are admission-controlled and survive an outage; tests
// pass a bare *herdr.Client.
type Caller interface {
	Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
}

// Server wraps a dynamically registered MCP server and its source schema.
type Server struct {
	MCP     *mcp.Server
	Schema  *herdr.Schema
	Methods []herdr.MethodDefinition
	Client  Caller
	Version string
	// Logf receives one line per failed or slow tool call. Tool failures travel
	// to the client inside the result content, and some clients render an
	// errored result without that content at all, so this log is the only place
	// an operator can find out what actually broke.
	Logf func(format string, args ...any)
	// SlowCallThreshold overrides defaultSlowCallThreshold.
	SlowCallThreshold time.Duration
	// Machines routes a call carrying a "machine" argument to the selected Herdr
	// session. Nil disables routing and leaves the tool schemas local-only.
	Machines MachineRouter

	// compactResults drops structuredContent from tools without an outputSchema
	// and shortens agent.list to a summary.
	compactResults bool
	// readDefaultLines and readMaxLines bound "lines" on agent.read and
	// pane.read; zero leaves the argument as the caller sent it.
	readDefaultLines int
	readMaxLines     int

	// maxWaitMS bounds timeout_ms on agent.wait and drops the wait of
	// agent.prompt; zero leaves both as sent.
	maxWaitMS int

	// sessionMu and lastSessionAction allow one session_* action at a time and
	// space them apart, across all panes.
	sessionMu         sync.Mutex
	lastSessionAction time.Time
	sessionCooldown   time.Duration
	sessionExitWait   time.Duration
	// sessionNewStarts holds the session_new starts of the last hour, under
	// sessionMu, against sessionNewPerHour.
	sessionNewStarts    []time.Time
	sessionNewPerHour   int
	sessionNewArgs      []string
	sessionNewSettle    time.Duration
	sessionNewReadyWait time.Duration
	sessionNewGoneAfter time.Duration

	// core reaches the herdr desktop app's sessions for the app_* tools; nil
	// leaves them out.
	core    *core.Client
	appOnly bool
	// appPrompts and appNewStarts hold the calls their limits still count.
	appPrompts      recentCalls
	appNewStarts    recentCalls
	appNewReadyWait time.Duration
	appNewPoll      time.Duration

	// mu guards the fields Reload swaps while calls are in flight.
	mu      sync.Mutex
	allow   []string
	deny    []string
	toolSet map[string]struct{}
}

// Options configures a bridge. Only Schema, Client and Version are required.
type Options struct {
	Schema  *herdr.Schema
	Client  Caller
	Version string
	// AppOnly drops every Herdr socket tool and its instructions: with the TUI gone,
	// only the app_* tools over herdr-core remain. It needs Core.
	AppOnly bool
	Allow   []string
	Deny    []string
	// Machines, when set, adds a "machine" argument to every routable tool and
	// dispatches those calls to the selected local or remote session.
	Machines MachineRouter
	// CompactResults returns only the text content for tools that declare no
	// outputSchema. Without it every result carries the same JSON twice, once
	// as text and once as structuredContent. It also reduces agent_list to a
	// per-agent summary and strips whitespace from every result.
	CompactResults bool
	// ReadDefaultLines fills in "lines" when an agent_read or pane_read call
	// omits it, and ReadMaxLines caps it. Zero disables either; with only
	// ReadMaxLines set, an omitted lines becomes ReadMaxLines.
	ReadDefaultLines int
	ReadMaxLines     int
	// MaxWaitMS fills in and caps timeout_ms on agent_wait and drops wait from
	// agent_prompt, so neither can outlast a client that gives up. Zero disables it.
	MaxWaitMS int
	// SessionActions adds session_clear, session_compact and session_restart.
	// They send only fixed strings and are independent of Allow and Deny.
	SessionActions bool
	// SessionNew adds session_new: a new Claude Code session in a new tab,
	// beside an existing one. It shares the cooldown of the session actions
	// and allows defaultSessionNewPerHour starts per hour.
	SessionNew bool
	// SessionNewArgs are the arguments every new Claude gets, set by the
	// operator; callers cannot add any.
	SessionNewArgs []string
	// Core, when set, adds the app_* tools for the sessions of the herdr
	// desktop app, which live in herdr-core instead of the herdr TUI.
	Core *core.Client
	// AppNew adds app_new to them: a new Claude Code session in a new tab of
	// the desktop app, beside a running one. It needs Core.
	AppNew bool
}

func serverInstructions(options Options) string {
	text := instructions
	switch {
	case options.AppOnly:
		text = appOnlyInstructions
	case options.MaxWaitMS > 0:
		text += nonBlockingInstructions
	}
	if options.Core != nil && !options.AppOnly {
		text += appInstructions
	}
	if options.AppNew {
		text += appNewInstructions
	}
	if options.Core != nil && len(options.Core.Machines()) > 0 {
		machines := options.Core.Machines()
		text += fmt.Sprintf(appMachinesInstructions, machines[0], strings.Join(machines, ", "))
	}
	return text
}

// New registers one MCP tool for every selected method in the Herdr request schema.
func New(options Options) (*Server, error) {
	if options.AppOnly && (options.Core == nil || options.SessionActions || options.SessionNew) {
		return nil, fmt.Errorf("--app-only needs --app and excludes --session-actions and --session-new")
	}
	if options.AppNew && options.Core == nil {
		return nil, fmt.Errorf("--app-new needs --app")
	}
	mcpServer := mcp.NewServer(&mcp.Implementation{
		Name:    "herdr-mcp",
		Title:   "Herdr socket API",
		Version: options.Version,
	}, &mcp.ServerOptions{Instructions: serverInstructions(options)})

	server := &Server{
		MCP:      mcpServer,
		Client:   options.Client,
		Version:  options.Version,
		Machines: options.Machines,
		appOnly:  options.AppOnly,
		allow:    options.Allow,
		deny:     options.Deny,
		toolSet:  map[string]struct{}{},

		compactResults:   options.CompactResults,
		readDefaultLines: options.ReadDefaultLines,
		readMaxLines:     options.ReadMaxLines,

		maxWaitMS: options.MaxWaitMS,

		sessionCooldown: defaultSessionCooldown,
		sessionExitWait: defaultSessionExitWait,

		sessionNewPerHour:   defaultSessionNewPerHour,
		sessionNewArgs:      append([]string{}, options.SessionNewArgs...),
		sessionNewSettle:    defaultSessionNewSettle,
		sessionNewReadyWait: defaultSessionNewReadyWait,
		sessionNewGoneAfter: defaultSessionNewGoneAfter,

		appNewReadyWait: defaultAppNewReadyWait,
		appNewPoll:      defaultAppNewPoll,
	}
	// A cap without a default must still bound an omitted lines: Herdr's own
	// default is not part of its schema and may exceed the cap. The default
	// therefore falls back to the cap, and is never above it.
	if server.readMaxLines > 0 && (server.readDefaultLines <= 0 || server.readDefaultLines > server.readMaxLines) {
		server.readDefaultLines = server.readMaxLines
	}
	if err := server.register(options.Schema); err != nil {
		return nil, err
	}
	if server.Machines != nil {
		server.registerMachineList()
	}
	if options.SessionActions {
		server.registerSessionActions()
	}
	if options.SessionNew {
		server.registerSessionNew()
	}
	if options.Core != nil {
		server.core = options.Core
		server.registerAppTools()
	}
	if options.AppNew {
		server.registerAppNew()
	}
	return server, nil
}

// register swaps the tool surface to the one this schema describes. It is the
// body of both construction and Reload, so a hot reload cannot drift from a
// cold start.
func (s *Server) register(schema *herdr.Schema) error {
	if s.appOnly {
		return nil
	}
	methods, err := schema.Methods(s.allow, s.deny)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	fresh := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		definition := method
		if s.Machines != nil && routable(definition.Method) {
			definition.InputSchema = withMachineArgument(definition.InputSchema)
		}
		if defaultLines, maxLines := s.readLineLimits(definition.Method); defaultLines > 0 || maxLines > 0 {
			definition.InputSchema = withReadLineLimits(definition.InputSchema, defaultLines, maxLines)
		}
		if definition.Method == "agent.prompt" && s.maxWaitMS > 0 {
			definition.InputSchema = withPromptWaitIgnored(definition.InputSchema)
		}
		fresh[definition.ToolName] = struct{}{}
		tool := &mcp.Tool{
			Name:        definition.ToolName,
			Title:       toolTitle(definition.Method),
			Description: s.describe(definition.Method, definition.InputSchema),
			InputSchema: definition.InputSchema,
			Annotations: annotations(definition.Method),
		}
		s.MCP.AddTool(tool, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return s.trimStructured(tool, s.call(ctx, definition.Method, definition.InputSchema, request.Params.Arguments)), nil
		})
	}
	// Anything the previous schema had and this one does not must go, or the
	// bridge keeps advertising a method the running Herdr no longer answers.
	var removed []string
	for name := range s.toolSet {
		if _, kept := fresh[name]; !kept {
			removed = append(removed, name)
		}
	}
	if len(removed) > 0 {
		s.MCP.RemoveTools(removed...)
	}
	s.toolSet = fresh
	s.Schema = schema
	s.Methods = methods
	return nil
}

// Reload re-registers the tool surface from a newly read schema and reports
// what changed.
//
// This exists because a protocol number is not a staleness signal: Herdr added
// a method inside protocol 22, and a bridge that only compares protocols served
// the old tool list indefinitely while reporting itself healthy. Re-reading the
// schema and swapping the tools is the fix; the MCP tools/list_changed
// notification the SDK emits tells connected clients to look again.
func (s *Server) Reload(schema *herdr.Schema) (added, removed []string, err error) {
	s.mu.Lock()
	previous := make(map[string]struct{}, len(s.toolSet))
	for name := range s.toolSet {
		previous[name] = struct{}{}
	}
	s.mu.Unlock()

	if err := s.register(schema); err != nil {
		return nil, nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.toolSet {
		if _, existed := previous[name]; !existed {
			added = append(added, name)
		}
	}
	for name := range previous {
		if _, kept := s.toolSet[name]; !kept {
			removed = append(removed, name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed, nil
}

// ToolCount reports how many tools are registered right now.
func (s *Server) ToolCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.toolSet)
}

// statelessProtocol is the first MCP revision served without sessions.
const statelessProtocol = "2026-07-28"

// HTTPHandler returns the Streamable HTTP transport suitable for /mcp.
//
// The SDK serves one of two modes per handler, so requests are split by their
// protocol version header. MCP 2026-07-28 needs stateless mode. Older clients
// keep sessions, which carry their GET stream (tools/list_changed) and let
// notifications/cancelled reach a call in flight.
func (s *Server) HTTPHandler() http.Handler {
	handler := func(options mcp.StreamableHTTPOptions) http.Handler {
		// The outer httptransport guard authenticates every request and checks
		// Host/Origin, including an explicitly allowed Cloudflare hostname.
		options.DisableLocalhostProtection = true
		return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.MCP }, &options)
	}
	sessions := handler(mcp.StreamableHTTPOptions{})
	stateless := handler(mcp.StreamableHTTPOptions{
		Stateless: true,
		// Closing the request is how these clients cancel a call. Without
		// this an abandoned wait holds its long-poll slot until it times out.
		PropagateRequestCancellation: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Revisions are ISO dates, so string order is release order.
		if r.Header.Get("Mcp-Protocol-Version") >= statelessProtocol {
			// The Go SDK client also sends this after closing a request,
			// without the _meta its own server demands, and drops the
			// connection on the 400. The close already cancelled the call.
			if r.Method == http.MethodPost && r.Header.Get("Mcp-Method") == "notifications/cancelled" {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			stateless.ServeHTTP(w, r)
			return
		}
		sessions.ServeHTTP(w, r)
	})
}

func (s *Server) call(ctx context.Context, method string, input map[string]any, arguments json.RawMessage) *mcp.CallToolResult {
	started := time.Now()
	result := s.dispatch(ctx, method, input, arguments)
	s.observe(method, time.Since(started), result)
	return result
}

// observe records the outcomes an operator cannot otherwise see. Successful,
// prompt calls stay silent so the log remains readable under load.
func (s *Server) observe(method string, elapsed time.Duration, result *mcp.CallToolResult) {
	logf := s.Logf
	if logf == nil {
		logf = log.Printf
	}
	threshold := s.SlowCallThreshold
	if threshold <= 0 {
		threshold = defaultSlowCallThreshold
	}
	switch {
	case result.IsError:
		logf("tool %s failed after %s: %s", method, elapsed.Round(time.Microsecond), resultText(result))
	case elapsed >= threshold:
		logf("tool %s succeeded after %s, past the %s mark where a client or proxy may already have abandoned the request",
			method, elapsed.Round(time.Microsecond), threshold)
	}
}

func resultText(result *mcp.CallToolResult) string {
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			return text.Text
		}
	}
	return "(no content)"
}

func (s *Server) dispatch(ctx context.Context, method string, input map[string]any, arguments json.RawMessage) *mcp.CallToolResult {
	normalized, notes, err := normalizeArguments(method, input, arguments)
	if err != nil {
		return errorResult(method, err)
	}
	selector, normalized, err := splitMachine(normalized)
	if err != nil {
		return errorResult(method, err, notes...)
	}
	normalized, linesNote := s.limitReadLines(method, normalized)
	if linesNote != "" {
		notes = append(notes, linesNote)
	}
	normalized, waitNote := s.limitWait(method, normalized)
	if waitNote != "" && method != "agent.prompt" {
		notes = append(notes, waitNote)
	}
	caller, err := s.callerFor(ctx, method, selector)
	if err != nil {
		return errorResult(method, err, notes...)
	}
	var expired json.RawMessage
	if method == "agent.wait" {
		launchStarted := time.Now()
		if err := s.waitThroughLaunch(ctx, caller, normalized); err != nil {
			if s.maxWaitMS <= 0 {
				return errorResult(method, err, notes...)
			}
			var expiredNote string
			expired, expiredNote = s.waitExpired(ctx, caller, normalized, true)
			notes = append(notes, expiredNote)
		} else if s.maxWaitMS > 0 {
			normalized = remainingWait(normalized, time.Since(launchStarted))
		}
	}
	var result json.RawMessage
	if expired != nil {
		result = expired
	} else {
		result, err = caller.Call(ctx, method, normalized)
	}
	if err != nil && method == "agent.wait" && s.maxWaitMS > 0 && apiErrorCode(err) == "timeout" {
		var expiredNote string
		result, expiredNote = s.waitExpired(ctx, caller, normalized, false)
		err = nil
		notes = append(notes, expiredNote)
	}
	if err != nil && method == "agent.read" {
		if visible, ok := s.readVisibleInstead(ctx, caller, normalized, err); ok {
			result, err = visible, nil
			notes = append(notes, visibleFallbackNote)
		}
	}
	if err != nil {
		if strings.HasPrefix(method, "agent.") {
			err = s.enrichAgentError(ctx, caller, method, normalized, err)
		}
		return errorResult(method, err, notes...)
	}
	// Only a prompt that went out was sent without waiting.
	if waitNote != "" && method == "agent.prompt" {
		notes = append(notes, waitNote)
	}
	if method == "agent.start" {
		var readinessNote string
		result, readinessNote, err = s.waitForStartedAgent(ctx, caller, result, normalized)
		if err != nil {
			return errorResult(method, err, notes...)
		}
		if readinessNote != "" {
			notes = append(notes, readinessNote)
		}
	}

	if s.compactResults {
		result = compactResult(method, result)
	}

	var structured map[string]any
	if err := json.Unmarshal(result, &structured); err != nil {
		return errorResult(method, fmt.Errorf("Herdr returned a non-object result: %w", err))
	}
	content := []mcp.Content{&mcp.TextContent{Text: string(result)}}
	for _, note := range notes {
		content = append(content, &mcp.TextContent{Text: note})
	}
	return &mcp.CallToolResult{
		Content:           content,
		StructuredContent: structured,
	}
}

// trimStructured drops structuredContent when CompactResults is set and the
// tool declares no outputSchema. The MCP spec requires structured content only
// for tools with an outputSchema; for every other tool it repeats the text
// block byte for byte, and a client billed per token pays for it twice.
func (s *Server) trimStructured(tool *mcp.Tool, result *mcp.CallToolResult) *mcp.CallToolResult {
	if s.compactResults && tool.OutputSchema == nil {
		result.StructuredContent = nil
	}
	return result
}

func errorResult(method string, err error, notes ...string) *mcp.CallToolResult {
	payload, _ := json.Marshal(map[string]any{
		"method": method,
		"error":  err.Error(),
	})
	content := []mcp.Content{&mcp.TextContent{Text: string(payload)}}
	for _, note := range notes {
		content = append(content, &mcp.TextContent{Text: note})
	}
	return &mcp.CallToolResult{
		Content: content,
		IsError: true,
	}
}

func toolTitle(method string) string {
	parts := strings.FieldsFunc(method, func(r rune) bool { return r == '.' || r == '_' })
	for index, part := range parts {
		parts[index] = strings.ToUpper(part[:1]) + part[1:]
	}
	return strings.Join(parts, " ")
}

func annotations(method string) *mcp.ToolAnnotations {
	closedWorld := false
	readOnly := isReadOnly(method)
	annotation := &mcp.ToolAnnotations{
		ReadOnlyHint:   readOnly,
		IdempotentHint: readOnly,
		OpenWorldHint:  &closedWorld,
	}
	if !readOnly {
		destructive := isDestructive(method)
		annotation.DestructiveHint = &destructive
	}
	return annotation
}

func isReadOnly(method string) bool {
	if method == "ping" || method == "session.snapshot" {
		return true
	}
	for _, suffix := range []string{
		".list", ".get", ".read", ".explain", ".info", ".current", ".snapshot",
		".export", ".wait", ".wait_for_output", ".neighbor", ".edges", ".process_info",
		".agent_manifests", ".action.list", ".log.list",
	} {
		if strings.HasSuffix(method, suffix) {
			return true
		}
	}
	return false
}

func isDestructive(method string) bool {
	if method == "server.stop" || method == "server.live_handoff" {
		return true
	}
	for _, suffix := range []string{
		".close", ".remove", ".unlink", ".uninstall", ".disable",
		".clear_agent_authority", ".release_agent",
	} {
		if strings.HasSuffix(method, suffix) {
			return true
		}
	}
	return false
}
