package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"vah/internal/agent"
	"vah/internal/config"
)

func newTestModel(w, h int) *model {
	lipgloss.SetColorProfile(termenv.TrueColor)
	cfg := config.Default()
	cfg.Model.Model = "test-model"
	m := &model{cfg: cfg, width: w, height: h, showTree: true}
	m.in.Placeholder = "ask"
	m.snap = agent.Snapshot{Stats: agent.Stats{Mode: "spine", Window: 128000, FlatEstimate: 1500}, RootTask: "do a thing"}
	m.segs = []seg{
		{segUser, "hello"},
		{segAssistant, "world"},
		{segThinkingHeader, "✻ thinking"},
		{segThinking, "let me think"},
		{segProgress, "$ ls -la"},
	}
	return m
}

func TestViewHasColorAndPanes(t *testing.T) {
	m := newTestModel(120, 30)
	v := m.View()
	if !strings.Contains(v, "\x1b[") {
		t.Fatal("expected ANSI color escapes in the rendered view")
	}
	if !strings.Contains(v, "SCOPES") {
		t.Fatal("expected sidebar at 120 columns")
	}
	if !strings.Contains(v, "SPINE") {
		t.Fatal("expected mode badge")
	}
	if !strings.Contains(v, "hello") || !strings.Contains(v, "world") {
		t.Fatal("transcript missing")
	}
}

func TestViewNarrowFoldsSidebar(t *testing.T) {
	m := newTestModel(80, 24)
	v := m.View()
	if strings.Contains(v, "SCOPES") {
		t.Fatal("sidebar must fold away below 100 columns")
	}
	if !strings.Contains(v, "hello") {
		t.Fatal("chat must stay visible")
	}
}

func TestViewTooSmall(t *testing.T) {
	m := newTestModel(40, 10)
	v := m.View()
	if !strings.Contains(v, "terminal too small") {
		t.Fatalf("expected too-small state, got %q", v)
	}
}

func TestViewApprovalBox(t *testing.T) {
	m := newTestModel(100, 30)
	m.approval = &approvalMsg{command: "rm -rf build", reply: make(chan string, 1)}
	v := m.View()
	if !strings.Contains(v, "Run this command?") || !strings.Contains(v, "rm -rf build") {
		t.Fatal("approval box missing")
	}
}

func TestFlatModeSidebar(t *testing.T) {
	m := newTestModel(120, 30)
	m.snap.Stats.Mode = "flat"
	m.snap.Tree = nil
	v := m.View()
	if !strings.Contains(v, "spine is off") {
		t.Fatal("flat mode sidebar note missing")
	}
	if !strings.Contains(v, "FLAT") {
		t.Fatal("FLAT badge missing")
	}
}

func TestThinkingHeaderNotDuplicatedByFlush(t *testing.T) {
	m := newTestModel(100, 24)
	m.segs = nil
	m.pushChunk(segThinking, "think one")
	m.pushChunk(segAssistant, "answer")
	m.pushChunk(segThinking, "think two")
	m.flushPending()
	headers := 0
	for _, s := range m.segs {
		if s.kind == segThinkingHeader {
			headers++
		}
	}
	if headers != 2 {
		t.Fatalf("expected 2 thinking headers, got %d", headers)
	}
}

func TestWrapPlain(t *testing.T) {
	lines := wrapPlain("aaa bbb ccc ddd", 7)
	for _, l := range lines {
		if len([]rune(l)) > 7 {
			t.Fatalf("line too long: %q", l)
		}
	}
	if len(lines) < 2 {
		t.Fatalf("expected wrap, got %v", lines)
	}
}
