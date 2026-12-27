// Package tui implements the interactive terminal UI.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"vah/internal/agent"
	"vah/internal/config"
)

// ---- messages ----

type textMsg string
type reasoningMsg string
type progressMsg string
type snapshotMsg agent.Snapshot
type approvalMsg struct {
	command string
	reply   chan string
}
type turnDoneMsg struct{ err error }
type noticeMsg struct {
	text  string
	isErr bool
}
type tickMsg time.Time

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// ---- palette ----

var (
	cAccent = lipgloss.Color("#D97757")
	cMuted  = lipgloss.Color("#8B8F98")
	cFaint  = lipgloss.Color("#5C6068")
	cBorder = lipgloss.Color("#4A4E57")
	cGreen  = lipgloss.Color("#7EC699")
	cYellow = lipgloss.Color("#E5C07B")
	cRed    = lipgloss.Color("#E06C75")
	cBlue   = lipgloss.Color("#61AFEF")
)

var (
	stLogo     = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	stAccent   = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	stMuted    = lipgloss.NewStyle().Foreground(cMuted)
	stFaint    = lipgloss.NewStyle().Foreground(cFaint)
	stThinking = lipgloss.NewStyle().Foreground(cMuted).Italic(true)
	stCmd      = lipgloss.NewStyle().Foreground(cBlue)
	stBold     = lipgloss.NewStyle().Bold(true)
	stGreen    = lipgloss.NewStyle().Foreground(cGreen)
	stYellow   = lipgloss.NewStyle().Foreground(cYellow)
	stRed      = lipgloss.NewStyle().Bold(true).Foreground(cRed)
	stMode     = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	stModeFlat = lipgloss.NewStyle().Bold(true).Foreground(cYellow)
	stYolo     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(cRed)
	stBorder   = lipgloss.NewStyle().Foreground(cBorder)
	stBorderHi = lipgloss.NewStyle().Foreground(cAccent)
	stAPBorder = lipgloss.NewStyle().Foreground(cYellow)
)

// ---- segment kinds ----

type segKind int

const (
	segUser segKind = iota
	segAssistant
	segThinkingHeader
	segThinking
	segProgress
	segNotice
	segError
)

type seg struct {
	kind segKind
	text string
}

// ---- model ----

type model struct {
	cfg  config.Config
	ag   *agent.Agent
	in   textinput.Model
	send func(tea.Msg)

	width, height int
	segs          []seg
	snap          agent.Snapshot

	busy       bool
	cancel     context.CancelFunc
	turnStart  time.Time
	phase      string
	spinFrame  int
	approval   *approvalMsg
	showTree   bool
	scroll     int
	quitting   bool

	pendingKind segKind
	pending     string
	inThinking  bool
	pendingSet  bool
}

// Run starts the TUI event loop.
func Run(cfg config.Config, cwd string) error {
	if os.Getenv("NO_COLOR") != "" {
		lipgloss.SetColorProfile(termenv.Ascii)
	} else {
		lipgloss.SetColorProfile(termenv.TrueColor)
	}

	m := &model{cfg: cfg, width: 100, height: 30, showTree: true}
	m.in = textinput.New()
	m.in.Placeholder = "Ask vah to do something…"
	m.in.Prompt = ""
	m.in.Focus()
	m.in.CharLimit = 0

	hooks := &agent.Hooks{
		Stream: writerFunc(func(b []byte) (int, error) {
			if m.send != nil {
				m.send(progressMsg(string(b)))
			}
			return len(b), nil
		}),
		OnText: func(s string) {
			if m.send != nil {
				m.send(textMsg(s))
			}
		},
		OnReasoning: func(s string) {
			if m.send != nil {
				m.send(reasoningMsg(s))
			}
		},
		OnSnapshot: func(s agent.Snapshot) {
			if m.send != nil {
				m.send(snapshotMsg(s))
			}
		},
		AskApproval: m.askApproval,
	}
	ag, err := agent.New(cfg, agent.Options{
		Cwd:    cwd,
		Stdin:  strings.NewReader(""),
		Stdout: io.Discard,
		Stderr: io.Discard,
		Hooks:  hooks,
	})
	if err != nil {
		return err
	}
	m.ag = ag
	m.snap = ag.Snapshot()
	m.segs = []seg{
		{segNotice, "vah — coding agent with scope-based context (Spine)"},
		{segNotice, "Type a task and press Enter. /help for commands."},
	}

	p := tea.NewProgram(m, tea.WithAltScreen())
	m.send = p.Send
	_, runErr := p.Run()
	ag.Close()
	return runErr
}

func (m *model) askApproval(ctx context.Context, command string) (string, error) {
	reply := make(chan string, 1)
	if m.send == nil {
		return "", errors.New("ui not ready")
	}
	m.send(approvalMsg{command: command, reply: reply})
	select {
	case d := <-reply:
		return d, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (m *model) Init() tea.Cmd { return tea.Batch(textinput.Blink, tick()) }

func tick() tea.Cmd {
	return tea.Tick(130*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// ---- update ----

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tickMsg:
		if m.busy {
			m.spinFrame++
			return m, tick()
		}
		return m, nil

	case reasoningMsg:
		if m.busy {
			m.phase = "thinking"
		}
		m.pushChunk(segThinking, string(msg))
		return m, nil

	case textMsg:
		if m.busy {
			m.phase = "answering"
		}
		m.pushChunk(segAssistant, string(msg))
		return m, nil

	case progressMsg:
		m.pushChunk(segProgress, string(msg))
		return m, nil

	case noticeMsg:
		if msg.isErr {
			m.addSeg(segError, msg.text)
		} else {
			m.addSeg(segNotice, msg.text)
		}
		return m, nil

	case snapshotMsg:
		wasYolo := m.snap.Stats.Yolo
		m.snap = agent.Snapshot(msg)
		if m.snap.Stats.Yolo && !wasYolo {
			m.addSeg(segNotice, "YOLO enabled for this session: every command runs without approval")
		}
		return m, nil

	case approvalMsg:
		m.flushPending()
		a := msg
		m.approval = &a
		return m, nil

	case turnDoneMsg:
		m.flushPending()
		m.busy = false
		m.approval = nil
		m.cancel = nil
		m.phase = ""
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				m.addSeg(segNotice, "interrupted")
			} else {
				m.addSeg(segError, "error: "+msg.err.Error())
			}
		}
		m.addSeg(segNotice, "")
		m.scroll = 0
		m.in.Focus()
		return m, nil

	case tea.KeyMsg:
		if m.approval != nil {
			return m.handleApprovalKey(msg)
		}
		switch msg.String() {
		case "ctrl+t", "f2":
			m.showTree = !m.showTree
			return m, nil
		case "pgup":
			if !m.busy {
				m.scroll += maxInt(1, m.contentHeight()/2)
			}
			return m, nil
		case "pgdown":
			if !m.busy {
				m.scroll = maxInt(0, m.scroll-maxInt(1, m.contentHeight()/2))
			}
			return m, nil
		case "ctrl+c":
			if m.busy {
				if m.cancel != nil {
					m.cancel()
				}
				return m, nil
			}
			m.quitting = true
			return m, tea.Quit
		case "esc":
			if m.busy {
				if m.cancel != nil {
					m.cancel()
				}
				return m, nil
			}
		}
		if m.busy {
			return m, nil
		}
		if msg.Type == tea.KeyEnter {
			text := strings.TrimSpace(m.in.Value())
			m.in.SetValue("")
			if text == "" {
				return m, nil
			}
			if strings.HasPrefix(text, "/") {
				return m, m.handleSlash(text)
			}
			m.scroll = 0
			m.addSeg(segUser, text)
			m.busy = true
			m.phase = "thinking"
			m.turnStart = time.Now()
			m.spinFrame = 0
			m.pendingSet = false
			m.inThinking = false
			ctx, cancel := context.WithCancel(context.Background())
			m.cancel = cancel
			ag := m.ag
			cmd := func() tea.Msg {
				_, err := ag.Ask(ctx, text)
				return turnDoneMsg{err: err}
			}
			return m, tea.Batch(cmd, tick())
		}
		var cmd tea.Cmd
		m.in, cmd = m.in.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *model) handleApprovalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	a := m.approval
	decide := func(d string) (tea.Model, tea.Cmd) {
		m.approval = nil
		select {
		case a.reply <- d:
		default:
		}
		label := map[string]string{"approved": "approved", "denied": "denied", "yolo": "approved (YOLO for this session)"}[d]
		m.addSeg(segNotice, "approval: "+label)
		return m, nil
	}
	switch msg.String() {
	case "y", "enter":
		return decide("approved")
	case "n", "esc":
		return decide("denied")
	case "a":
		return decide("yolo")
	case "ctrl+c":
		if m.cancel != nil {
			m.cancel()
		}
		return decide("denied")
	}
	return m, nil
}

func (m *model) handleSlash(text string) tea.Cmd {
	fields := strings.Fields(text)
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "/quit", "/q", "/exit":
		m.quitting = true
		return tea.Quit
	case "/help":
		m.addSeg(segNotice, "commands: /spine on|off · /yolo · /help · /quit")
		m.addSeg(segNotice, "keys: enter send · ctrl+t (or F2) toggle scopes panel · PgUp/PgDn scroll · ctrl+c interrupt/quit · esc stop")
	case "/yolo":
		ag := m.ag
		return func() tea.Msg {
			ag.SetYolo(!ag.Snapshot().Stats.Yolo)
			return snapshotMsg(ag.Snapshot())
		}
	case "/spine":
		if len(fields) < 2 || (fields[1] != "on" && fields[1] != "off") {
			m.addSeg(segNotice, "usage: /spine on|off")
			return nil
		}
		mode := "spine"
		if fields[1] == "off" {
			mode = "flat"
		}
		ag := m.ag
		return func() tea.Msg {
			if err := ag.SetMode(mode); err != nil {
				return noticeMsg{text: "error: " + err.Error(), isErr: true}
			}
			return noticeMsg{text: "context mode: " + mode}
		}
	default:
		m.addSeg(segNotice, "unknown command "+fields[0]+" (try /help)")
	}
	return nil
}

// ---- transcript ----

func (m *model) addSeg(kind segKind, text string) {
	m.segs = append(m.segs, seg{kind: kind, text: text})
}

func (m *model) pushChunk(kind segKind, s string) {
	if kind == segThinking && !m.inThinking {
		m.inThinking = true
		m.addSeg(segThinkingHeader, "✻ thinking")
	}
	if kind != segThinking && m.inThinking {
		m.inThinking = false
	}
	if m.pendingSet && m.pendingKind != kind {
		m.flushPending()
	}
	m.pendingKind = kind
	m.pendingSet = true
	m.pending += s
	for {
		idx := strings.IndexByte(m.pending, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(m.pending[:idx], "\r")
		m.pending = m.pending[idx+1:]
		m.addSeg(kind, line)
	}
}

func (m *model) flushPending() {
	if m.pendingSet && m.pending != "" {
		m.addSeg(m.pendingKind, m.pending)
	}
	m.pending = ""
	m.pendingSet = false
}

// ---- view ----

const (
	minWidth  = 60
	minHeight = 14
)

func (m *model) cwd() string {
	if m.ag == nil {
		return ""
	}
	return m.ag.Cwd()
}

func (m *model) contentHeight() int {
	h := m.height
	if h <= 0 {
		h = 30
	}
	return h - 1 - 1 - 3 // header, footer, input box
}

func (m *model) View() string {
	if m.quitting {
		return ""
	}
	w, h := m.width, m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	if w < minWidth || h < minHeight {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center,
			stMuted.Render(fmt.Sprintf("terminal too small — need %d×%d (now %d×%d)", minWidth, minHeight, w, h)))
	}

	contentH := h - 4 // header(1) + content + input(3) + footer(1) ... see below
	inputLines := m.renderInput(w)
	contentH = h - 1 - 1 - len(inputLines)
	if contentH < 1 {
		contentH = 1
	}

	showSide := m.showTree && w >= 100
	leftW := w
	sideW := 0
	if showSide {
		sideW = clampInt(w*28/100, 24, 34)
		leftW = w - sideW - 3 // " │ " separator
	}
	if leftW < 30 {
		showSide = false
		leftW = w
	}

	chat := m.renderChat(leftW, contentH)
	var body string
	if showSide {
		side := m.renderTree(sideW, contentH)
		var b strings.Builder
		for i := 0; i < contentH; i++ {
			l := ""
			r := ""
			if i < len(chat) {
				l = chat[i]
			}
			if i < len(side) {
				r = side[i]
			}
			b.WriteString(padRightCell(l, leftW))
			b.WriteString(stBorder.Render(" │ "))
			b.WriteString(padRightCell(r, sideW))
			b.WriteString("\n")
		}
		body = strings.TrimRight(b.String(), "\n")
	} else {
		body = strings.Join(chat, "\n")
	}

	parts := []string{m.renderHeader(w), body}
	parts = append(parts, inputLines...)
	parts = append(parts, m.renderFooter(w))
	return strings.Join(parts, "\n")
}

func (m *model) renderHeader(w int) string {
	left := stLogo.Render("vah")
	model := m.cfg.Model.Model
	cwd := shortPath(m.cwd())
	mid := " " + stMuted.Render(model) + " " + stFaint.Render("·") + " " + stMuted.Render(cwd)
	if w < 70 {
		mid = " " + stMuted.Render(model)
	}
	var right string
	if m.snap.Stats.Mode == "flat" {
		right = stModeFlat.Render("FLAT")
	} else {
		right = stMode.Render("SPINE")
	}
	if m.snap.Stats.Yolo {
		right += " " + stYolo.Render(" YOLO ")
	}
	if m.busy {
		right += " " + stMuted.Render(spinnerFrame(m.spinFrame))
	}
	gap := w - lipgloss.Width(left) - lipgloss.Width(mid) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + mid + strings.Repeat(" ", gap) + right
}

func (m *model) renderFooter(w int) string {
	var left string
	switch {
	case m.approval != nil:
		left = stYellow.Render("y") + stMuted.Render(" run") + stFaint.Render(" · ") +
			stYellow.Render("n") + stMuted.Render(" deny") + stFaint.Render(" · ") +
			stYellow.Render("a") + stMuted.Render(" always") + stFaint.Render(" · ") +
			stYellow.Render("esc") + stMuted.Render(" deny")
	case m.busy:
		left = stMuted.Render("ctrl+c") + stFaint.Render(" interrupt")
	default:
		left = stMuted.Render("enter") + stFaint.Render(" send") + stFaint.Render(" · ") +
			stMuted.Render("ctrl+t") + stFaint.Render(" scopes") + stFaint.Render(" · ") +
			stMuted.Render("?") + stFaint.Render(" /help")
	}
	right := m.statsText()
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 2 {
		return left
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *model) statsText() string {
	s := m.snap.Stats
	window := s.Window
	if window <= 0 {
		window = m.cfg.Model.ContextWindow
	}
	actual := s.ActualTokens
	if actual == 0 {
		actual = s.FlatEstimate
	}
	pct := 0
	if window > 0 {
		pct = actual * 100 / window
	}
	ctx := stMuted.Render("ctx ") + stBold.Render(fmtTokens(actual)) + stMuted.Render("/"+fmtTokens(window)+fmt.Sprintf(" %d%%", pct))
	if s.Mode != "spine" || s.Requests == 0 {
		return ctx
	}
	flat := stFaint.Render("flat ~" + fmtTokens(s.FlatEstimate))
	base := ctx + stFaint.Render(" · ") + flat
	if s.SavingsPct > 0 {
		base += stFaint.Render(" · ") + stGreen.Render(fmt.Sprintf("saved ~%d%%", s.SavingsPct))
	}
	return base
}

func (m *model) renderInput(w int) []string {
	inner := w - 4
	if inner < 10 {
		inner = 10
	}
	var lines []string
	switch {
	case m.approval != nil:
		lines = append(lines, topBorder(w, stAPBorder))
		lines = append(lines, boxLine(stBold.Render("Run this command?"), w, stAPBorder))
		cmdLines := wrapPlain(m.approval.command, inner-2)
		if len(cmdLines) > 4 {
			cmdLines = append(cmdLines[:4], "…")
		}
		for _, l := range cmdLines {
			lines = append(lines, boxLine(stCmd.Render("  "+l), w, stAPBorder))
		}
		lines = append(lines, bottomBorder(w, stAPBorder))
		return lines
	case m.busy:
		spin := stAccent.Render(spinnerFrame(m.spinFrame))
		phase := m.phase
		if phase == "" {
			phase = "working"
		}
		elapsed := time.Since(m.turnStart).Round(time.Second)
		text := fmt.Sprintf("%s %s  %s", spin, stMuted.Render(phase+"…"), stFaint.Render(elapsed.String()))
		lines = append(lines, topBorder(w, stBorder))
		lines = append(lines, boxLine(text, w, stBorder))
		lines = append(lines, bottomBorder(w, stBorder))
		return lines
	default:
		m.in.Width = inner - 2
		text := stAccent.Render("❯ ") + m.in.View()
		lines = append(lines, topBorder(w, stBorderHi))
		lines = append(lines, boxLine(text, w, stBorderHi))
		lines = append(lines, bottomBorder(w, stBorderHi))
		return lines
	}
}

func topBorder(w int, st lipgloss.Style) string {
	if w < 4 {
		w = 4
	}
	return st.Render("╭" + strings.Repeat("─", w-2) + "╮")
}

func bottomBorder(w int, st lipgloss.Style) string {
	if w < 4 {
		w = 4
	}
	return st.Render("╰" + strings.Repeat("─", w-2) + "╯")
}

func boxLine(content string, w int, st lipgloss.Style) string {
	inner := w - 4
	if inner < 1 {
		inner = 1
	}
	content = truncateCell(content, inner)
	return st.Render("│") + " " + padRightCell(content, inner) + " " + st.Render("│")
}

// renderChat renders wrapped, styled transcript lines (exactly height lines).
func (m *model) renderChat(width, height int) []string {
	var rendered []string
	for _, s := range m.segs {
		rendered = append(rendered, m.renderSeg(s, width)...)
	}
	if m.pendingSet {
		rendered = append(rendered, m.renderSeg(seg{kind: m.pendingKind, text: m.pending}, width)...)
	}

	end := len(rendered) - m.scroll
	if end > len(rendered) {
		end = len(rendered)
	}
	if end < 0 {
		end = 0
	}
	start := end - height
	if start < 0 {
		start = 0
	}
	visible := rendered[start:end]
	for len(visible) < height {
		if m.scroll > 0 && len(visible) == 0 {
			visible = append(visible, "")
		}
		visible = append(visible, "")
	}
	return visible
}

func (m *model) renderSeg(s seg, width int) []string {
	if s.text == "" {
		return []string{""}
	}
	switch s.kind {
	case segUser:
		lines := wrapPlain(s.text, width-2)
		out := make([]string, 0, len(lines))
		for i, l := range lines {
			if i == 0 {
				out = append(out, stAccent.Render("❯ ")+stBold.Render(l))
			} else {
				out = append(out, "  "+stBold.Render(l))
			}
		}
		return out
	case segThinkingHeader:
		return []string{stFaint.Render("  ✻ " + strings.TrimPrefix(s.text, "✻ "))}
	case segThinking:
		lines := wrapPlain(s.text, width-4)
		for i, l := range lines {
			lines[i] = "    " + stThinking.Render(l)
		}
		return lines
	case segAssistant:
		lines := wrapPlain(s.text, width-2)
		for i, l := range lines {
			lines[i] = "  " + l
		}
		return lines
	case segProgress:
		plain := strings.TrimRight(s.text, "\r")
		switch {
		case strings.HasPrefix(plain, "$ "):
			return wrapStyle("  "+stCmd.Render("$ ")+stBold.Render(strings.TrimPrefix(plain, "$ ")), width)
		case strings.HasPrefix(plain, "[scope"), strings.HasPrefix(plain, "[spine"):
			return wrapStyle("  "+stMuted.Render(plain), width)
		case strings.HasPrefix(plain, "[exit"), strings.HasPrefix(plain, "[note"), strings.HasPrefix(plain, "[timed"):
			return wrapStyle("  "+stFaint.Render(plain), width)
		case plain == "":
			return []string{""}
		default:
			return wrapStyle("  "+stFaint.Render(plain), width)
		}
	case segError:
		return wrapStyle(stRed.Render("! ")+stRed.Render(s.text), width)
	default: // segNotice
		if s.text == "" {
			return []string{""}
		}
		return wrapStyle(stMuted.Render("  "+s.text), width)
	}
}

func (m *model) renderTree(width, height int) []string {
	var lines []string
	head := stMuted.Render("SCOPES")
	hint := stFaint.Render("ctrl+t")
	gap := width - lipgloss.Width(head) - lipgloss.Width(hint)
	if gap < 1 {
		gap = 1
	}
	lines = append(lines, head+strings.Repeat(" ", gap)+hint)
	lines = append(lines, "")

	root := m.snap.RootTask
	if root == "" {
		root = "new session"
	}
	lines = append(lines, stFaint.Render("◆ ")+stMuted.Render(truncatePlain(root, width-2)))
	lines = append(lines, "")

	nodes := m.snap.Tree
	if m.snap.Stats.Mode != "spine" {
		lines = append(lines, stFaint.Render("spine is off"))
		lines = append(lines, stFaint.Render("flat history, no scopes"))
		lines = append(lines, stFaint.Render("/spine on to re-enable"))
	} else if len(nodes) == 0 {
		lines = append(lines, stFaint.Render("no scopes yet"))
		lines = append(lines, stFaint.Render("the agent opens a scope"))
		lines = append(lines, stFaint.Render("for every task"))
	} else {
		var nodeLines []string
		for _, n := range nodes {
			indent := strings.Repeat("  ", n.Depth)
			marker := "○"
			taskStyle := stMuted
			switch {
			case n.Active:
				marker = "▸"
				taskStyle = stAccent
			case n.Closed:
				marker = "✓"
			}
			line := indent + stFaint.Render(marker+" ") + stFaint.Render(n.ID+" ") + taskStyle.Render(truncatePlain(n.Task, maxInt(8, width-5-len(indent)-len(n.ID))))
			nodeLines = append(nodeLines, line)
			if n.Closed && n.Result != "" {
				res := truncatePlain(oneLine(n.Result), maxInt(8, width-6-len(indent)))
				nodeLines = append(nodeLines, indent+"  "+stFaint.Render("↳ "+res))
			}
		}
		avail := height - len(lines)
		if avail < 1 {
			avail = 1
		}
		if len(nodeLines) > avail {
			nodeLines = nodeLines[len(nodeLines)-avail:]
			nodeLines[0] = stFaint.Render("…")
		}
		lines = append(lines, nodeLines...)
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	return lines
}

// ---- helpers ----

func spinnerFrame(i int) string {
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	if i < 0 {
		i = 0
	}
	return frames[i%len(frames)]
}

func shortPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		p = "~" + strings.TrimPrefix(p, home)
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if len([]rune(p)) > 42 {
		r := []rune(p)
		p = "…" + string(r[len(r)-41:])
	}
	return p
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.Join(strings.Fields(s), " ")
}

func truncatePlain(s string, max int) string {
	if max < 4 {
		max = 4
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func truncateCell(s string, max int) string {
	if lipgloss.Width(s) <= max {
		return s
	}
	// ANSI-aware shortening: re-render plain is unsafe; truncate by cell using lipgloss.
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > max-1 {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func padRightCell(s string, width int) string {
	pad := width - lipgloss.Width(s)
	if pad <= 0 {
		return s
	}
	return s + strings.Repeat(" ", pad)
}

func wrapPlain(s string, width int) []string {
	if width < 6 {
		width = 6
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		para = strings.TrimRight(para, "\r")
		if para == "" {
			out = append(out, "")
			continue
		}
		r := []rune(para)
		for len(r) > 0 {
			if len(r) <= width {
				out = append(out, string(r))
				break
			}
			// break at last space within width
			cut := width
			for i := width; i > width/2; i-- {
				if r[i] == ' ' {
					cut = i
					break
				}
			}
			out = append(out, string(r[:cut]))
			r = r[cut:]
			if len(r) > 0 && r[0] == ' ' {
				r = r[1:]
			}
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

// wrapStyle wraps an already-styled string naively: it splits by visible cells,
// which is only used for short single-line progress entries.
func wrapStyle(s string, width int) []string {
	if lipgloss.Width(s) <= width {
		return []string{s}
	}
	return []string{s} // keep single line; clipped by pane layout
}

func fmtTokens(n int) string {
	switch {
	case n >= 1000000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
