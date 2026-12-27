package spine

import (
	"reflect"
	"strings"
	"testing"

	"vah/internal/provider"
)

func msg(role, content string) provider.Message {
	return provider.Message{Role: role, Content: content}
}

func compileText(tr *Tree) string {
	var sb strings.Builder
	for _, m := range tr.Compile() {
		sb.WriteString(m.Content)
		sb.WriteString("\n")
	}
	return sb.String()
}

func TestNestedScopesProjection(t *testing.T) {
	tr := New("migrate the parser")
	tr.Append(msg("user", "migrate the parser"))
	// root work: model opens a scope
	tr.Append(msg("assistant", "starting parser update"))
	if _, err := tr.Open("update parser"); err != nil {
		t.Fatal(err)
	}
	tr.Append(msg("assistant", "checking compile"))
	if _, err := tr.Open("compile check"); err != nil {
		t.Fatal(err)
	}
	tr.Append(msg("assistant", "run cargo check"))
	tr.Append(msg("tool", "lots of compiler output"))
	if _, err := tr.Close("targeted crates compile"); err != nil {
		t.Fatal(err)
	}
	// back in "update parser": inner result is visible, inner body is not
	mid := compileText(tr)
	if !strings.Contains(mid, "targeted crates compile") {
		t.Fatalf("inner result missing while parent is open:\n%s", mid)
	}
	if strings.Contains(mid, "lots of compiler output") {
		t.Fatalf("closed inner body leaked:\n%s", mid)
	}
	tr.Append(msg("assistant", "continue parser edit"))
	if _, err := tr.Close("parser updated"); err != nil {
		t.Fatal(err)
	}

	joined := compileText(tr)
	if strings.Contains(joined, "lots of compiler output") {
		t.Fatalf("closed scope body leaked into projection:\n%s", joined)
	}
	if strings.Contains(joined, "targeted crates compile") {
		t.Fatalf("inner result should be folded inside the closed parent:\n%s", joined)
	}
	if !strings.Contains(joined, "parser updated") {
		t.Fatalf("outer result missing:\n%s", joined)
	}
	if !strings.Contains(joined, "migrate the parser") {
		t.Fatalf("root message missing:\n%s", joined)
	}
}

func TestOpenScopeShowsGoalAndBody(t *testing.T) {
	tr := New("root")
	tr.Append(msg("user", "root"))
	if _, err := tr.Open("investigate bug"); err != nil {
		t.Fatal(err)
	}
	tr.Append(msg("assistant", "reading files"))
	got := tr.Compile()
	joined := ""
	for _, m := range got {
		joined += m.Content + "\n"
	}
	if !strings.Contains(joined, `<spine_node id="s1">`) || !strings.Contains(joined, "goal: investigate bug") {
		t.Fatalf("open scope descriptor missing:\n%s", joined)
	}
	if !strings.Contains(joined, "reading files") {
		t.Fatalf("open scope body missing:\n%s", joined)
	}
}

func TestErrors(t *testing.T) {
	tr := New("root")
	if _, err := tr.Close("x"); err != ErrRootScope {
		t.Fatalf("close on root: got %v", err)
	}
	if _, err := tr.Next("x", "y"); err != ErrRootScope {
		t.Fatalf("next on root: got %v", err)
	}
	if _, err := tr.Open("  "); err != ErrEmptyTask {
		t.Fatalf("open empty: got %v", err)
	}
	if _, err := tr.Open("task"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Close("  "); err != ErrEmptyResult {
		t.Fatalf("close empty: got %v", err)
	}
}

func TestNextOpensSibling(t *testing.T) {
	tr := New("root")
	tr.Append(msg("user", "root"))
	if _, err := tr.Open("first"); err != nil {
		t.Fatal(err)
	}
	tr.Append(msg("assistant", "work one"))
	s2, err := tr.Next("first done", "second")
	if err != nil {
		t.Fatal(err)
	}
	if s2.ID != "s2" || s2.Parent != tr.Root {
		t.Fatalf("unexpected sibling: %+v parent=%v", s2, s2.Parent == tr.Root)
	}
	tr.Append(msg("assistant", "work two"))
	got := tr.Compile()
	joined := ""
	for _, m := range got {
		joined += m.Content + "\n"
	}
	if !strings.Contains(joined, "first done") || strings.Contains(joined, "work one") {
		t.Fatalf("first scope not folded:\n%s", joined)
	}
	if !strings.Contains(joined, "goal: second") || !strings.Contains(joined, "work two") {
		t.Fatalf("sibling not active:\n%s", joined)
	}
	if strings.Contains(joined, `<spine_node id="s1">`) {
		t.Fatalf("closed sibling descriptor should be gone:\n%s", joined)
	}
}

// Prefix stability: closing the active scope must leave the projection prefix
// before that scope byte-identical (prefix-cache contract).
func TestPrefixStableAcrossClose(t *testing.T) {
	tr := New("root task")
	tr.Append(msg("user", "root task"))
	tr.Append(msg("assistant", "root thought"))
	if _, err := tr.Open("parent work"); err != nil {
		t.Fatal(err)
	}
	tr.Append(msg("assistant", "parent step"))
	if _, err := tr.Open("child work"); err != nil {
		t.Fatal(err)
	}
	tr.Append(msg("assistant", "child step"))
	tr.Append(msg("tool", "child output"))

	before := tr.Compile()
	// find index of child descriptor
	childIdx := -1
	for i, m := range before {
		if strings.Contains(m.Content, `id="s2"`) {
			childIdx = i
			break
		}
	}
	if childIdx < 0 {
		t.Fatal("child descriptor not found")
	}
	if _, err := tr.Close("child result"); err != nil {
		t.Fatal(err)
	}
	after := tr.Compile()
	for i := 0; i < childIdx; i++ {
		if !reflect.DeepEqual(before[i], after[i]) {
			t.Fatalf("prefix changed at %d:\nbefore: %+v\nafter:  %+v", i, before[i], after[i])
		}
	}
	// after closing the parent, everything before the parent descriptor stays identical
	beforeParent := tr.Compile()
	parentIdx := -1
	for i, m := range beforeParent {
		if strings.Contains(m.Content, `id="s1"`) {
			parentIdx = i
			break
		}
	}
	if _, err := tr.Close("parent result"); err != nil {
		t.Fatal(err)
	}
	afterParent := tr.Compile()
	for i := 0; i < parentIdx; i++ {
		if !reflect.DeepEqual(beforeParent[i], afterParent[i]) {
			t.Fatalf("prefix changed at %d after parent close", i)
		}
	}
}

func TestOpenPath(t *testing.T) {
	tr := New("root")
	tr.Open("a")
	tr.Open("b")
	p := tr.OpenPath()
	if len(p) != 2 || p[0] != "s1" || p[1] != "s2" {
		t.Fatalf("open path=%v", p)
	}
	tr.Close("done")
	p = tr.OpenPath()
	if len(p) != 1 || p[0] != "s1" {
		t.Fatalf("open path after close=%v", p)
	}
}
