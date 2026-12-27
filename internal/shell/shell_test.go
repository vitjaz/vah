package shell

import (
	"context"
	"strings"
	"testing"
	"time"
)

func newTestShell(t *testing.T) *Shell {
	t.Helper()
	bin, err := FindBash("")
	if err != nil {
		t.Skipf("bash not found: %v", err)
	}
	sh := New(bin, t.TempDir(), 5*time.Second)
	t.Cleanup(sh.Close)
	return sh
}

func TestPersistentShell(t *testing.T) {
	sh := newTestShell(t)
	ctx := context.Background()

	res, err := sh.Run(ctx, "echo hello", nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.TrimSpace(res.Output) != "hello" || res.ExitCode != 0 {
		t.Fatalf("got %q exit %d", res.Output, res.ExitCode)
	}

	// cwd and env persist between calls
	if _, err := sh.Run(ctx, "cd / && export VAH_TEST_VAR=42", nil); err != nil {
		t.Fatalf("run cd: %v", err)
	}
	res, err = sh.Run(ctx, "echo $VAH_TEST_VAR; pwd", nil)
	if err != nil {
		t.Fatalf("run pwd: %v", err)
	}
	if !strings.Contains(res.Output, "42") || !strings.Contains(res.Output, "/") {
		t.Fatalf("state did not persist: %q", res.Output)
	}
}

func TestExitCodeAndStderr(t *testing.T) {
	sh := newTestShell(t)
	res, err := sh.Run(context.Background(), "echo err >&2; false", nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.ExitCode != 1 || !strings.Contains(res.Output, "err") {
		t.Fatalf("got %q exit %d", res.Output, res.ExitCode)
	}
}

func TestOutputWithoutNewlineAndStreaming(t *testing.T) {
	sh := newTestShell(t)
	var streamed strings.Builder
	res, err := sh.Run(context.Background(), "printf no-newline; printf more", func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Output != "no-newlinemore" {
		t.Fatalf("output=%q", res.Output)
	}
	if streamed.String() != res.Output {
		t.Fatalf("streamed=%q", streamed.String())
	}
}

func TestHeredoc(t *testing.T) {
	sh := newTestShell(t)
	res, err := sh.Run(context.Background(), "cat <<'EOF'\nline1\nline2\nEOF", nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(res.Output, "line1") || !strings.Contains(res.Output, "line2") {
		t.Fatalf("heredoc output=%q", res.Output)
	}
}

func TestTimeoutRestartsShell(t *testing.T) {
	sh := newTestShell(t)
	sh.Timeout = 500 * time.Millisecond
	res, err := sh.Run(context.Background(), "sleep 5", nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected timeout, got %+v", res)
	}
	sh.Timeout = 5 * time.Second
	res, err = sh.Run(context.Background(), "echo alive", nil)
	if err != nil {
		t.Fatalf("run after timeout: %v", err)
	}
	if !strings.Contains(res.Output, "alive") || !res.Restarted {
		t.Fatalf("shell did not recover: %+v", res)
	}
}

func TestTruncateOutput(t *testing.T) {
	s := strings.Repeat("a", 10000)
	out, trunc := TruncateOutput(s, 100, 200)
	if !trunc || len(out) >= len(s) || !strings.Contains(out, "truncated") {
		t.Fatalf("truncate failed: len=%d trunc=%v", len(out), trunc)
	}
}
