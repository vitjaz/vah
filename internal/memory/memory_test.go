package memory

import (
	"os"
	"strings"
	"testing"
)

func TestApplyAddReplaceRemoveAndLimit(t *testing.T) {
	dir := t.TempDir()
	msg, err := Apply(dir, Project, "add", "Use tabs for Go code", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "updated") {
		t.Fatalf("msg=%q", msg)
	}
	// idempotent
	if _, err := Apply(dir, Project, "add", "Use tabs for Go code", ""); err != nil {
		t.Fatal(err)
	}
	path, _ := Path(Project, dir)
	got := readFile(t, path)
	if strings.Count(got, "Use tabs") != 1 {
		t.Fatalf("duplicate add: %q", got)
	}

	if _, err := Apply(dir, Project, "replace", "Use spaces for Go code", "Use tabs for Go code"); err != nil {
		t.Fatal(err)
	}
	got = readFile(t, path)
	if !strings.Contains(got, "Use spaces") || strings.Contains(got, "tabs") {
		t.Fatalf("replace failed: %q", got)
	}

	if _, err := Apply(dir, Project, "replace", "x", "not-there"); err == nil {
		t.Fatal("expected error for missing old_text")
	}

	if _, err := Apply(dir, Project, "remove", "", "Use spaces for Go code"); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(readFile(t, path)) != "" {
		t.Fatalf("remove failed: %q", readFile(t, path))
	}

	big := strings.Repeat("a", Limit+10)
	if _, err := Apply(dir, Project, "add", big, ""); err == nil {
		t.Fatal("expected over-limit refusal")
	}
	if _, err := Apply(dir, Global, "add", "x", ""); err != nil {
		t.Fatalf("global add: %v", err)
	}
	if _, err := Apply(dir, Scope("bogus"), "add", "x", ""); err == nil {
		t.Fatal("expected unknown scope error")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
