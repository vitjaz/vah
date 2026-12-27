// Package tui implements the interactive terminal UI.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"vah/internal/agent"
	"vah/internal/config"
)

type streamMsg string
type snapshotMsg agent.Snapshot
type approvalMsg struct {
	command string
	reply   chan string
}
type turnDoneMsg struct{ err error }

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

var (
	styleStatus   = lipgloss.NewStyle().Reverse(true)
	styleHeader   = lipgloss.NewStyle().Bold(true)
	stylePrompt   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	styleCmd      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2"))
	styleDim      = lipgloss.NewStyle().Faint(true)
	styleScope    = lipgloss.NewStyle().Foreground(lipgloss.Color("5"))
	styleActive   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2"))
	styleClosed   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleYolo     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("9"))
	styleApproval = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3"))
)

type model struct {
	cfg config.Config
	ag  *agent.Agent
	in  textinput.Model
	send func(tea.Msg)

	width, height int
	out           []string // wrapped transcript lines
	streamBuf     string
	snap          agent.Snapshot
	busy          bool
	cancel        context.CancelFunc
	approval      *approvalMsg
	quitting      bool
}

// Run starts the TUI event loop.
func Run(cfg config.Config, cwd string) error {
	m := &model{cfg: cfg, width: 100, height: 30}
	m.in = textinput.New()
	m.in.Placeholder = "task for vah… (/help for commands)"
	m.in.Prompt = "vah> "
	m.in.Focus()
	m.in.CharLimit = 0

	hooks := &agent.Hooks{
		Stream: writerFunc(func(b []byte) (int, error) {
			if m.send != nil {
				m.send(streamMsg(string(b)))
			}
			return len(b), nil
		}),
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
	m.out = wrapLines([]string{
		"vah — coding agent with scope-based context (Spine).",
		"Type a task and press Enter. Commands: /spine on|off, /yolo, /help, /quit.",
		"",
	}, m.width)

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

func (m *model) Init() tea.Cmd { return textinput.Blink }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.rewrap()
		return m, nil

	case streamMsg:
		m.appendStream(string(msg))
		return m, nil

	case snapshotMsg:
		wasYolo := m.snap.Stats.Yolo
		m.snap = agent.Snapshot(msg)
		if m.snap.Stats.Yolo && !wasYolo {
			m.addLine(styleYolo.Render("YOLO enabled for this session: every command runs without approval."))
		}
		return m, nil

	case approvalMsg:
		a := msg
		m.approval = &a
		return m, nil

	case turnDoneMsg:
		m.flushStream()
		m.busy = false
		m.approval = nil
		m.cancel = nil
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				m.addLine(styleDim.Render("[interrupted]"))
			} else {
				m.addLine(styleYolo.Render("error: " + msg.err.Error()))
			}
		} else {
			m.addLine("")
		}
		m.in.SetValue("")
		m.in.Focus()
		return m, nil

	case tea.KeyMsg:
		if m.approval != nil {
			return m.handleApprovalKey(msg)
		}
		if msg.Type == tea.KeyCtrlC {
			if m.busy {
				if m.cancel != nil {
					m.cancel()
				}
				return m, nil
			}
			m.quitting = true
			return m, tea.Quit
		}
		if m.busy {
			// ignore input while the agent is working (Ctrl+C interrupts)
			return m, nil
		}
		if msg.Type == tea.KeyEnter {
			text := strings.TrimSpace(m.in.Value())
			m.in.SetValue("")
			if text == "" {
				return m, nil
			}
			if strings.HasPrefix(text, "/") {
				if cmd := m.handleSlash(text); cmd != nil {
					return m, cmd
				}
				return m, nil
			}
			m.addLine(stylePrompt.Render("you> ") + text)
			return m, m.startTurn(text)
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
		m.addLine(styleApproval.Render("[approval: "+label+"]"))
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
		m.addLine(styleDim.Render("commands: /spine on|off  /yolo  /help  /quit"))
	case "/yolo":
		m.ag.SetYolo(!m.snap.Stats.Yolo)
		m.snap = m.ag.Snapshot()
		m.addLine(styleDim.Render(fmt.Sprintf("yolo = %v", m.snap.Stats.Yolo)))
	case "/spine":
		if len(fields) < 2 || (fields[1] != "on" && fields[1] != "off") {
			m.addLine(styleDim.Render("usage: /spine on|off"))
			return nil
		}
		mode := "spine"
		if fields[1] == "off" {
			mode = "flat"
		}
		if err := m.ag.SetMode(mode); err != nil {
			m.addLine(styleYolo.Render("error: " + err.Error()))
		} else {
			m.snap = m.ag.Snapshot()
			m.addLine(styleDim.Render("context mode: " + mode))
		}
	default:
		m.addLine(styleDim.Render("unknown command " + fields[0] + " (try /help)"))
	}
	return nil
}

func (m *model) startTurn(prompt string) tea.Cmd {
	m.busy = true
	m.streamBuf = ""
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	ag := m.ag
	return func() tea.Msg {
		_, err := ag.Ask(ctx, prompt)
		return turnDoneMsg{err: err}
	}
}

func (m *model) appendStream(s string) {
	m.streamBuf += s
	for {
		idx := strings.IndexByte(m.streamBuf, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(m.streamBuf[:idx], "\r")
		m.streamBuf = m.streamBuf[idx+1:]
		m.appendRawLine(line)
	}
}

func (m *model) flushStream() {
	if m.streamBuf != "" {
		m.appendRawLine(strings.TrimRight(m.streamBuf, "\r\n"))
		m.streamBuf = ""
	}
}

func (m *model) appendRawLine(line string) {
	m.addLine(styleLine(line))
}

func styleLine(line string) string {
	switch {
	case strings.HasPrefix(line, "$ "):
		return styleCmd.Render(line)
	case strings.HasPrefix(line, "[scope"), strings.HasPrefix(line, "[spine"):
		return styleScope.Render(line)
	case strings.HasPrefix(line, "[exit"), strings.HasPrefix(line, "[note"), strings.HasPrefix(line, "[timed"):
		return styleDim.Render(line)
	default:
		return line
	}
}

func (m *model) addLine(s string) {
	m.out = append(m.out, wrapOne(s, m.width)...)
}

func (m *model) rewrap() {
	// re-wrap the transcript from scratch is impossible (lines are styled), so keep as is;
	// width change only affects future lines. Good enough for v1.
}

func wrapOne(s string, width int) []string {
	if width < 10 {
		width = 10
	}
	if s == "" {
		return []string{""}
	}
	var out []string
	for _, part := range strings.Split(s, "\n") {
		part = strings.TrimRight(part, "\r")
		if visibleWidth(part) <= width {
			out = append(out, part)
			continue
		}
		r := []rune(part)
		for len(r) > 0 {
			n := width
			if len(r) < n {
				n = len(r)
			}
			out = append(out, string(r[:n]))
			r = r[n:]
		}
	}
	return out
}

func wrapLines(lines []string, width int) []string {
	var out []string
	for _, l := range lines {
		out = append(out, wrapOne(l, width)...)
	}
	return out
}

// visibleWidth approximates display width (ANSI escapes ignored crudely).
func visibleWidth(s string) int {
	w := 0
	inEsc := false
	for _, r := range s {
		if r == 0x1b {
			inEsc = true
			continue
		}
		if inEsc {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false
			}
			continue
		}
		w++
	}
	return w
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

	status := m.statusBar(w)
	treeLines := m.treeLines(w, 7)

	// bottom: input or approval
	var bottom []string
	if m.approval != nil {
		bottom = append(bottom, styleApproval.Render("[vah] run this command?"))
		for _, l := range wrapOne(indent(m.approval.command), w) {
			bottom = append(bottom, l)
		}
		bottom = append(bottom, styleApproval.Render("y/Enter = yes   n/Esc = no   a = always (YOLO this session)   Ctrl+C = stop"))
	} else if m.busy {
		bottom = []string{styleDim.Render("working… (Ctrl+C to interrupt)")}
	} else {
		bottom = []string{m.in.View()}
	}

	// output area gets the rest
	fixed := 1 + len(treeLines) + 1 + len(bottom) + 1
	outH := h - fixed
	if outH < 1 {
		outH = 1
	}

	lines := m.out
	if m.streamBuf != "" {
		lines = append(lines, wrapOne(m.streamBuf, w)...)
	}
	start := len(lines) - outH
	if start < 0 {
		start = 0
	}
	visible := lines[start:]

	// pad
	for len(visible) < outH {
		visible = append(visible, "")
	}

	var b strings.Builder
	b.WriteString(status + "\n")
	b.WriteString(strings.Join(treeLines, "\n") + "\n")
	b.WriteString(strings.Repeat("─", minInt(w, 120)) + "\n")
	b.WriteString(strings.Join(visible, "\n") + "\n")
	b.WriteString(strings.Repeat("─", minInt(w, 120)) + "\n")
	b.WriteString(strings.Join(bottom, "\n"))
	return b.String()
}

func (m *model) statusBar(w int) string {
	s := m.snap.Stats
	model := m.cfg.Model.Model
	mode := s.Mode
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
	ctxPart := fmt.Sprintf("ctx %s/%s %d%%", fmtTokens(actual), fmtTokens(window), pct)
	flatPart := fmt.Sprintf("flat ~%s", fmtTokens(s.FlatEstimate))
	if s.FlatOverflowAt > 0 {
		flatPart += fmt.Sprintf(" (overflow at req #%d)", s.FlatOverflowAt)
	}
	savedPart := ""
	if mode == "spine" && s.Requests > 0 {
		savedPart = fmt.Sprintf(" | saved ~%d%%", s.SavingsPct)
	}
	yoloPart := ""
	if s.Yolo {
		yoloPart = " " + styleYolo.Render(" YOLO ")
	}
	left := fmt.Sprintf(" vah | %s | %s | %s | %s%s", model, mode, ctxPart, flatPart, savedPart)
	line := left + yoloPart
	return styleStatus.Render(line)
}

func (m *model) treeLines(w int, maxLines int) []string {
	head := styleHeader.Render(" Scopes") + styleDim.Render(fmt.Sprintf("  (active: %s)", m.snap.Stats.ActiveScope))
	lines := []string{head}
	nodes := m.snap.Tree
	avail := maxLines - 1
	if avail < 1 {
		avail = 1
	}
	shown := nodes
	if len(nodes) > avail {
		shown = nodes[len(nodes)-avail:]
	}
	seen := false
	for _, n := range shown {
		seen = true
		indent := strings.Repeat("  ", n.Depth)
		text := fmt.Sprintf("%s%s %s: %s", indent, marker(n), n.ID, oneLine(n.Task))
		if n.Closed {
			text += " → " + oneLine(n.Result)
		}
		text = truncateRunes(text, w-2)
		switch {
		case n.Active:
			lines = append(lines, " "+styleActive.Render(text))
		case n.Closed:
			lines = append(lines, " "+styleClosed.Render(text))
		default:
			lines = append(lines, " "+styleScope.Render(text))
		}
	}
	if !seen {
		lines = append(lines, styleDim.Render("  (no scopes yet — root is active)"))
	}
	for len(lines) < maxLines {
		lines = append(lines, "")
	}
	return lines
}

func marker(n agent.NodeInfo) string {
	if n.Closed {
		return "✓"
	}
	if n.Active {
		return "▸"
	}
	return "•"
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.Join(strings.Fields(s), " ")
	return s
}

func truncateRunes(s string, max int) string {
	if max < 4 {
		max = 4
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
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

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "    " + l
	}
	return strings.Join(lines, "\n")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var _ = utf8.RuneLen
