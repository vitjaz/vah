// Package agent implements the session loop: model call -> tool calls -> journal.
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"vah/internal/config"
	"vah/internal/journal"
	"vah/internal/memory"
	"vah/internal/provider"
	"vah/internal/shell"
	"vah/internal/spine"
)

const maxIterations = 80

type Options struct {
	Prompt      string
	Cwd         string
	Yolo        bool
	Allow       []string
	JSON        bool
	Model       string
	SessionID   string
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	Interactive bool
	Mode        string // "spine" | "flat"; empty = from config
}

// Stats is the context accounting shown by the TUI status bar.
type Stats struct {
	ActualTokens   int  // last observed input tokens (exact, from usage), 0 before the first reply
	FlatEstimate   int  // what a flat harness would have sent by now (~)
	Window         int
	SavingsPct     int
	Requests       int
	FlatOverflowAt int // request number where flat would first exceed the window (0 = never)
	OpenScopes     int
	ActiveScope    string
	Mode           string
	Yolo           bool
}

type Agent struct {
	cfg    config.Config
	opt    Options
	client *provider.Client
	sh     *shell.Shell
	jr     *journal.Writer
	mem    string
	stdin  *bufio.Reader
	yolo   bool
	mode   string

	tree  *spine.Tree
	flat  []provider.Message
	est   estimator
	nudge int // last nudge stage (0/60/80/90)

	rawRunes     int // every message ever appended (flat counterfactual)
	requests     int
	lastActual   int
	flatOverflow int
}

// estimator converts text to approximate token counts, calibrated from real usage.
type estimator struct {
	mu    sync.Mutex
	scale float64
}

func estTokensFromRunes(runes int, scale float64) int {
	if scale <= 0 {
		scale = 1
	}
	n := int(float64(runes)/3.2*scale + 0.5)
	if n < 1 && runes > 0 {
		n = 1
	}
	return n
}

func (e *estimator) Estimate(text string) int {
	e.mu.Lock()
	scale := e.scale
	e.mu.Unlock()
	return estTokensFromRunes(utf8.RuneCountInString(text), scale)
}

func (e *estimator) EstimateRunes(runes int) int {
	e.mu.Lock()
	scale := e.scale
	e.mu.Unlock()
	return estTokensFromRunes(runes, scale)
}

func (e *estimator) Calibrate(estimated, actual int) {
	if estimated <= 0 || actual <= 0 {
		return
	}
	e.mu.Lock()
	e.scale = float64(actual) / float64(estimated)
	e.mu.Unlock()
}

func New(cfg config.Config, opt Options) (*Agent, error) {
	if opt.Stdout == nil {
		opt.Stdout = os.Stdout
	}
	if opt.Stderr == nil {
		opt.Stderr = os.Stderr
	}
	if opt.Stdin == nil {
		opt.Stdin = os.Stdin
	}
	if opt.Cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		opt.Cwd = wd
	}
	if opt.Model == "" {
		opt.Model = cfg.Model.Model
	}
	if opt.SessionID == "" {
		opt.SessionID = journal.NewSessionID(time.Now())
	}
	mode := opt.Mode
	if mode == "" {
		mode = cfg.Context.Mode
	}
	if mode != "spine" && mode != "flat" {
		mode = "spine"
	}
	key, _ := config.ResolveAPIKey(cfg)
	if key == "" {
		return nil, fmt.Errorf("no API key: set env %s or run `vah init`", cfg.Model.APIKeyEnv)
	}
	bashBin, err := shell.FindBash(cfg.Shell.Path)
	if err != nil {
		return nil, err
	}
	jr, err := journal.Create(config.SessionsDir(), opt.SessionID)
	if err != nil {
		return nil, err
	}
	a := &Agent{
		cfg:    cfg,
		opt:    opt,
		client: provider.New(cfg.Model.BaseURL, key),
		sh:     shell.New(bashBin, opt.Cwd, time.Duration(cfg.Shell.TimeoutS)*time.Second),
		jr:     jr,
		yolo:   opt.Yolo || cfg.Approval.Mode == "yolo",
		stdin:  bufio.NewReader(opt.Stdin),
		mode:   mode,
		mem:    memory.Snapshot(opt.Cwd),
	}
	if a.mode == "spine" {
		a.tree = spine.New(opt.Prompt)
	}
	return a, nil
}

func (a *Agent) SessionID() string  { return a.opt.SessionID }
func (a *Agent) JournalPath() string { return a.jr.Path() }

func (a *Agent) systemPrompt() string {
	var b strings.Builder
	b.WriteString("You are vah, a coding agent working in a terminal.\n")
	fmt.Fprintf(&b, "Current directory: %s\n", a.opt.Cwd)
	b.WriteString("Tools: `bash` runs shell commands in a persistent bash session (cwd and env persist, stdin is /dev/null, interactive commands are unsupported). `memory` updates persistent notes.\n")
	if a.mode == "spine" {
		b.WriteString(spineInstruction)
	} else {
		b.WriteString("When the task is done, reply with a short summary and do not call tools.\n")
	}
	b.WriteString("- Never invent command output.\n")
	if a.mem != "" {
		b.WriteString("\nMemory from previous sessions (respect it; update it with the `memory` tool when you learn something durable):\n")
		b.WriteString(a.mem)
		b.WriteString("\n")
	} else if a.mode == "spine" {
		b.WriteString("\nMemory is currently empty. Use the `memory` tool only for durable facts, not for task state.\n")
	}
	return b.String()
}

const spineInstruction = `
Spine — how your work is organised (mandatory):
- Your work lives in scopes. The session starts at the root scope (the user's task). A scope is a declared subtask with a goal.
- ` + "`spine`" + ` tool: action=open (with goal) enters a child scope; action=close (with result) finishes the current scope and returns one level; action=next (with result and goal) finishes the current scope and enters a sibling under the same parent.
- All substantive work must happen inside an opened scope: ` + "`bash`" + ` is rejected while you are at the root scope. Open a scope (action=open) before running commands.
- A closed scope disappears from your context and is replaced by the result you passed. Everything before the scope stays; everything inside unfinished scopes stays verbatim.
- Call close/next as the only tool call in the response, and only when the scope's outcome is complete. Write the result with what future-you needs: findings, files changed, decisions, what remains.
- Open a nested child when a distinct subproblem needs its own work; work toward the goal of the innermost open scope.
- If the runtime reminds you that context is large, close the current scope with a concise result.
- When the user's task is fully done, reply with a short summary and do not call tools.
`

func bashTool(timeoutS int) provider.Tool {
	return provider.Tool{
		Type: "function",
		Function: provider.FunctionDef{
			Name:        "bash",
			Description: fmt.Sprintf("Run a shell command in a persistent bash session (cwd and env persist between calls; stdin is /dev/null; timeout %ds). Only callable inside an open scope.", timeoutS),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "The bash command to run."},
				},
				"required": []string{"command"},
			},
		},
	}
}

func spineTool() provider.Tool {
	return provider.Tool{
		Type: "function",
		Function: provider.FunctionDef{
			Name:        "spine",
			Description: "Manage work scopes. action=open: enter a child scope with a goal (requires goal); everything before is preserved and the new scope becomes the active one. action=close: finish the current scope with a concise result for its parent (requires result); call it as the only tool call in your response. action=next: finish the current scope and open a sibling with a new goal under the same parent (requires result and goal). The root scope cannot be closed. After close/next the scope's details are replaced by your result.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{"type": "string", "enum": []string{"open", "close", "next"}, "description": "open | close | next"},
					"goal":   map[string]any{"type": "string", "description": "Goal of the new scope (for open and next)."},
					"result": map[string]any{"type": "string", "description": "Concise result of the scope being finished (for close and next); what the parent will see."},
				},
				"required": []string{"action"},
			},
		},
	}
}

func memoryTool() provider.Tool {
	return provider.Tool{
		Type: "function",
		Function: provider.FunctionDef{
			Name:        "memory",
			Description: "Update persistent memory files. scope=global facts about the user across projects; scope=project notes about this repository (stored in .harness/memory.md). action=add appends text; action=replace replaces old_text with text; action=remove deletes old_text. Files are loaded into context only at session start, so writes do not change this session's context. Limit 4 KB per file; over-limit writes are refused. Save only durable facts, not task state.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":   map[string]any{"type": "string", "enum": []string{"add", "replace", "remove"}, "description": "add | replace | remove"},
					"scope":    map[string]any{"type": "string", "enum": []string{"global", "project"}, "description": "global | project"},
					"text":     map[string]any{"type": "string", "description": "New text (add, replace)."},
					"old_text": map[string]any{"type": "string", "description": "Exact existing text to replace or remove."},
				},
				"required": []string{"action", "scope"},
			},
		},
	}
}

func (a *Agent) tools() []provider.Tool {
	ts := []provider.Tool{bashTool(a.cfg.Shell.TimeoutS)}
	if a.mode == "spine" {
		ts = append(ts, spineTool())
	}
	ts = append(ts, memoryTool())
	return ts
}

func (a *Agent) emit(typ string, data map[string]any) {
	_ = a.jr.Emit(typ, data)
}

func (a *Agent) progress(format string, args ...any) {
	if a.opt.JSON {
		return
	}
	fmt.Fprintf(a.opt.Stderr, format, args...)
}

// storeAppend adds a message to the active context representation and updates the flat counterfactual.
func (a *Agent) storeAppend(m provider.Message) {
	runes := utf8.RuneCountInString(m.Content) + 8
	for _, tc := range m.ToolCalls {
		runes += utf8.RuneCountInString(tc.Function.Name) + utf8.RuneCountInString(tc.Function.Arguments)
	}
	a.rawRunes += runes
	if a.mode == "spine" {
		a.tree.Append(m)
	} else {
		a.flat = append(a.flat, m)
	}
}

func (a *Agent) compiled() []provider.Message {
	if a.mode == "spine" {
		return a.tree.Compile()
	}
	return a.flat
}

func (a *Agent) estimateRequest(toolsJSON string) int {
	n := a.est.Estimate(a.systemPrompt()) + a.est.Estimate(toolsJSON)
	for _, m := range a.compiled() {
		n += a.est.Estimate(m.Content) + 10
		for _, tc := range m.ToolCalls {
			n += a.est.Estimate(tc.Function.Name) + a.est.Estimate(tc.Function.Arguments) + 8
		}
	}
	return n
}

// Stats reports context accounting for the UI.
func (a *Agent) Stats() Stats {
	window := a.cfg.Model.ContextWindow
	st := Stats{
		ActualTokens:   a.lastActual,
		FlatEstimate:   a.est.EstimateRunes(a.rawRunes),
		Window:         window,
		Requests:       a.requests,
		FlatOverflowAt: a.flatOverflow,
		Mode:           a.mode,
		Yolo:           a.yolo,
	}
	actual := a.lastActual
	if actual == 0 {
		actual = st.FlatEstimate
	}
	if st.FlatEstimate > 0 {
		st.SavingsPct = int(float64(st.FlatEstimate-actual) / float64(st.FlatEstimate) * 100)
	}
	if a.mode == "spine" {
		open := a.tree.OpenPath()
		st.OpenScopes = len(open)
		if len(open) > 0 {
			st.ActiveScope = open[len(open)-1]
		} else {
			st.ActiveScope = "root"
		}
	} else {
		st.ActiveScope = "flat"
	}
	return st
}

func (a *Agent) Run(ctx context.Context) error {
	defer a.sh.Close()
	defer a.jr.Close()

	if a.opt.JSON {
		a.jr.SetTee(a.opt.Stdout)
	}
	a.emit("session_start", map[string]any{
		"session_id":     a.opt.SessionID,
		"cwd":            a.opt.Cwd,
		"model":          a.opt.Model,
		"base_url":       a.cfg.Model.BaseURL,
		"context_mode":   a.mode,
		"context_window": a.cfg.Model.ContextWindow,
		"max_output":     a.cfg.Model.MaxOutput,
		"yolo":           a.yolo,
		"memory_sha":     shaShort(a.mem),
	})
	userMsg := provider.Message{Role: "user", Content: a.opt.Prompt}
	a.emit("user_message", map[string]any{"content": a.opt.Prompt})
	a.storeAppend(userMsg)
	if a.mode == "spine" {
		a.emit("scope_root", map[string]any{"id": "root", "task": a.opt.Prompt})
	}

	finalText := ""
	for iter := 0; iter < maxIterations; iter++ {
		if err := ctx.Err(); err != nil {
			a.emit("session_end", map[string]any{"reason": "interrupted"})
			return err
		}

		tools := a.tools()
		toolsJSON, _ := json.Marshal(tools)
		limit := a.cfg.Model.ContextWindow - a.cfg.Model.MaxOutput
		if limit <= 0 {
			limit = a.cfg.Model.ContextWindow
		}

		// Spine discipline nudges at 60/80/90% of the window.
		if a.mode == "spine" {
			a.maybeNudge(a.estimateRequest(string(toolsJSON)))
			toolsJSON, _ = json.Marshal(a.tools())
		}

		est := a.estimateRequest(string(toolsJSON))
		if est > limit {
			a.emit("session_end", map[string]any{"reason": "context_budget"})
			return fmt.Errorf("context budget exceeded: estimated ~%d tokens > limit %d (context_window=%d, max_output=%d). Close the open scope, start a new session, or raise context_window", est, limit, a.cfg.Model.ContextWindow, a.cfg.Model.MaxOutput)
		}

		a.requests++
		streamed := false
		resp, err := a.client.Stream(ctx, provider.Request{
			Model:        a.opt.Model,
			Messages:     append([]provider.Message{{Role: "system", Content: a.systemPrompt()}}, a.compiled()...),
			Tools:        tools,
			MaxOutput:    a.cfg.Model.MaxOutput,
			Temperature:  a.cfg.Model.Temperature,
			ExtraHeaders: a.cfg.Model.Headers,
		}, func(content, reasoning string) {
			if content != "" && !a.opt.JSON {
				fmt.Fprint(a.opt.Stderr, content)
				streamed = true
			}
		})
		if err != nil {
			a.emit("session_end", map[string]any{"reason": "provider_error", "error": err.Error()})
			return err
		}
		if streamed && !a.opt.JSON {
			fmt.Fprintln(a.opt.Stderr)
		}

		msg := resp.Message
		msg.Role = "assistant"
		a.est.Calibrate(est, resp.Usage.InputTokens)
		a.lastActual = resp.Usage.InputTokens
		if a.flatOverflow == 0 && a.lastActual > 0 && a.rawRunes > 0 {
			// first request where the flat counterfactual exceeds the usable window
			if a.est.EstimateRunes(a.rawRunes) > limit {
				a.flatOverflow = a.requests
			}
		}
		a.emit("usage", map[string]any{
			"input_tokens":           resp.Usage.InputTokens,
			"output_tokens":          resp.Usage.OutputTokens,
			"estimated_input_tokens": est,
			"context_window":         a.cfg.Model.ContextWindow,
			"flat_estimate_tokens":   a.est.EstimateRunes(a.rawRunes),
			"request":                a.requests,
		})
		tcs := make([]map[string]any, 0, len(msg.ToolCalls))
		for _, tc := range msg.ToolCalls {
			tcs = append(tcs, map[string]any{"id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments})
		}
		a.emit("assistant_message", map[string]any{
			"content":    msg.Content,
			"reasoning":  msg.Reasoning,
			"tool_calls": tcs,
		})

		if len(msg.ToolCalls) == 0 {
			a.emit("assistant_final", map[string]any{"content": msg.Content})
			finalText = msg.Content
			break
		}

		// assistant message belongs to the scope that was active when it was produced
		a.storeAppend(msg)

		for _, tc := range msg.ToolCalls {
			a.handleToolCall(ctx, tc)
		}

		if iter == maxIterations-1 {
			a.emit("session_end", map[string]any{"reason": "max_iterations"})
			return fmt.Errorf("stopped after %d model iterations without a final answer", maxIterations)
		}
	}

	if !a.opt.JSON {
		fmt.Fprintln(a.opt.Stdout, finalText)
	}
	a.emit("session_end", map[string]any{"reason": "completed"})
	return nil
}

func (a *Agent) maybeNudge(est int) {
	if a.mode != "spine" {
		return
	}
	active := a.tree.Active()
	if active == a.tree.Root {
		a.nudge = 0
		return
	}
	window := a.cfg.Model.ContextWindow
	if window <= 0 {
		return
	}
	pct := est * 100 / window
	stage := 0
	switch {
	case pct >= 90:
		stage = 90
	case pct >= 80:
		stage = 80
	case pct >= 60:
		stage = 60
	}
	if stage > a.nudge {
		a.nudge = stage
		text := fmt.Sprintf("<spine_reminder>Context is at %d%% of the window. Finish the current scope now: call spine with action=close (or action=next) and a concise result.</spine_reminder>", pct)
		a.storeAppend(provider.Message{Role: "user", Content: text})
		a.emit("nudge", map[string]any{"percent": pct, "scope": active.ID})
	}
}

func (a *Agent) handleToolCall(ctx context.Context, tc provider.ToolCall) {
	a.emit("tool_start", map[string]any{"id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments})
	result := a.execTool(ctx, tc)
	a.emit("tool_end", map[string]any{"id": tc.ID, "name": tc.Function.Name, "result": result})
	a.storeAppend(provider.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: result})
}

func (a *Agent) execTool(ctx context.Context, tc provider.ToolCall) string {
	switch tc.Function.Name {
	case "bash":
		return a.execBash(ctx, tc)
	case "spine":
		return a.execSpine(tc)
	case "memory":
		return a.execMemory(tc)
	default:
		return fmt.Sprintf("error: unknown tool %q", tc.Function.Name)
	}
}

func (a *Agent) execBash(ctx context.Context, tc provider.ToolCall) string {
	if a.mode == "spine" && a.tree.Active() == a.tree.Root {
		return "error: no open scope. Work at the root scope is not allowed: call the spine tool with action=open and a goal first, then run the command in a follow-up response."
	}
	var args struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil || strings.TrimSpace(args.Command) == "" {
		return "error: invalid arguments, expected {\"command\": \"...\"}"
	}
	command := args.Command

	if !a.isAllowed(command) {
		decision, err := a.askApproval(command)
		if err != nil {
			return "denied by user: " + err.Error()
		}
		if decision == "denied" {
			a.emit("approval", map[string]any{"command": command, "decision": "denied"})
			return "denied by user: command was not run"
		}
		a.emit("approval", map[string]any{"command": command, "decision": decision})
	}

	a.progress("\n$ %s\n", command)
	res, err := a.sh.Run(ctx, command, func(s string) {
		if !a.opt.JSON {
			fmt.Fprint(a.opt.Stderr, s)
		}
	})
	if err != nil {
		a.progress("[error: %v]\n", err)
		return fmt.Sprintf("error: %v", err)
	}
	out := res.Output
	if res.TimedOut {
		out += fmt.Sprintf("\n[timed out after %s; shell restarted]", time.Duration(a.cfg.Shell.TimeoutS)*time.Second)
	} else {
		out += fmt.Sprintf("\n[exit code: %d, %dms]", res.ExitCode, res.Duration.Milliseconds())
	}
	if res.Restarted {
		out = "[note: shell was restarted, cwd reset to " + a.opt.Cwd + "]\n" + out
	}
	a.progress("[exit %d, %dms]\n", res.ExitCode, res.Duration.Milliseconds())

	truncated, wasTrunc := shell.TruncateOutput(out, 4096, 64*1024)
	if wasTrunc {
		truncated = "[note: output was too long; head and tail kept]\n" + truncated
	}
	a.emit("bash", map[string]any{
		"command":     command,
		"exit_code":   res.ExitCode,
		"duration_ms": res.Duration.Milliseconds(),
		"timed_out":   res.TimedOut,
		"truncated":   wasTrunc,
	})
	return truncated
}

func (a *Agent) execSpine(tc provider.ToolCall) string {
	if a.mode != "spine" || a.tree == nil {
		return "error: spine mode is off for this session; the spine tool is unavailable"
	}
	var args struct {
		Action string `json:"action"`
		Goal   string `json:"goal"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return "error: invalid arguments, expected {\"action\": \"open|close|next\", \"goal\": \"...\", \"result\": \"...\"}"
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))

	switch action {
	case "open":
		if strings.TrimSpace(args.Goal) == "" {
			return `error: action=open requires "goal". Example: {"action":"open","goal":"inspect failing tests"}`
		}
		s, err := a.tree.Open(args.Goal)
		if err != nil {
			return "error: " + err.Error()
		}
		a.nudge = 0
		a.emit("scope_open", map[string]any{"id": s.ID, "parent": s.Parent.ID, "goal": s.Task})
		a.progress("\n[scope %s opened: %s]\n", s.ID, s.Task)
		return fmt.Sprintf("scope %s opened (parent %s). Continue working inside %s.", s.ID, s.Parent.ID, s.ID)
	case "close":
		if strings.TrimSpace(args.Result) == "" {
			return `error: action=close requires "result". Example: {"action":"close","result":"tests pass; changed parser.go"}`
		}
		id := a.tree.Active().ID
		parent := ""
		if s, err := a.tree.Close(args.Result); err != nil {
			return "error: " + err.Error()
		} else {
			parent = s.Parent.ID
		}
		a.nudge = 0
		a.emit("scope_close", map[string]any{"id": id, "result": args.Result})
		a.progress("\n[scope %s closed, back in %s]\n", id, parent)
		return fmt.Sprintf("scope %s closed; its details are now folded into the returned result. You are back in %s.", id, parent)
	case "next":
		if strings.TrimSpace(args.Result) == "" || strings.TrimSpace(args.Goal) == "" {
			return `error: action=next requires both "result" and "goal". Example: {"action":"next","result":"done with X","goal":"now inspect Y"}`
		}
		id := a.tree.Active().ID
		s, err := a.tree.Next(args.Result, args.Goal)
		if err != nil {
			return "error: " + err.Error()
		}
		a.nudge = 0
		a.emit("scope_close", map[string]any{"id": id, "result": args.Result})
		a.emit("scope_open", map[string]any{"id": s.ID, "parent": s.Parent.ID, "goal": s.Task})
		a.progress("\n[scope %s closed; scope %s opened: %s]\n", id, s.ID, s.Task)
		return fmt.Sprintf("scope %s closed and scope %s opened under %s.", id, s.ID, s.Parent.ID)
	default:
		return `error: unknown action; use "open", "close" or "next"`
	}
}

func nextScopeHint() string { return "" }

func (a *Agent) execMemory(tc provider.ToolCall) string {
	var args struct {
		Action  string `json:"action"`
		Scope   string `json:"scope"`
		Text    string `json:"text"`
		OldText string `json:"old_text"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return "error: invalid arguments, expected {\"action\":\"add|replace|remove\",\"scope\":\"global|project\",\"text\":\"...\",\"old_text\":\"...\"}"
	}
	res, err := memory.Apply(a.opt.Cwd, memory.Scope(args.Scope), args.Action, args.Text, args.OldText)
	if err != nil {
		return "error: " + err.Error()
	}
	a.emit("memory", map[string]any{"scope": args.Scope, "action": args.Action})
	return res + " (visible to you only from the next session)"
}

func (a *Agent) isAllowed(command string) bool {
	if a.yolo {
		return true
	}
	c := strings.TrimSpace(command)
	for _, p := range a.opt.Allow {
		p = strings.TrimSpace(p)
		if p != "" && strings.HasPrefix(c, p) {
			return true
		}
	}
	return false
}

func (a *Agent) askApproval(command string) (string, error) {
	if !a.opt.Interactive {
		return "", errors.New("approval required but stdin is not interactive; pass --yolo or --allow")
	}
	a.progress("\n[vah] run this command?\n%s\n[y]es / [n]o / [a]lways (YOLO for this session): ", indent(command))
	line, err := a.stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	switch ans {
	case "", "y", "yes":
		return "approved", nil
	case "a", "always", "yolo":
		a.yolo = true
		return "yolo", nil
	default:
		return "denied", nil
	}
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "    " + l
	}
	return strings.Join(lines, "\n")
}

func shaShort(s string) string {
	if s == "" {
		return ""
	}
	var h uint64 = 1469598103934665603
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return fmt.Sprintf("%016x", h)
}
