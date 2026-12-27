// Package shell runs agent commands in a persistent bash session.
package shell

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Result struct {
	Output    string
	ExitCode  int
	TimedOut  bool
	Duration  time.Duration
	Restarted bool
}

type lineRes struct {
	line string
	err  error
}

type proc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Reader
	r     *os.File
	lines chan lineRes
	done  chan struct{}
	dead  bool
}

func (p *proc) kill() {
	if p.dead {
		return
	}
	p.dead = true
	close(p.done)
	if p.cmd != nil && p.cmd.Process != nil {
		killTree(p.cmd.Process.Pid)
		_ = p.cmd.Process.Kill()
		_, _ = p.cmd.Process.Wait()
	}
	_ = p.r.Close()
	_ = p.stdin.Close()
}

type Shell struct {
	Bin     string
	Dir     string
	Timeout time.Duration

	mu    sync.Mutex
	proc  *proc
	hadOne bool
}

func New(bin, dir string, timeout time.Duration) *Shell {
	return &Shell{Bin: bin, Dir: dir, Timeout: timeout}
}

// FindBash resolves the bash binary: configured path, platform candidates, PATH.
func FindBash(configured string) (string, error) {
	if configured != "" {
		if fi, err := os.Stat(configured); err == nil && !fi.IsDir() {
			return configured, nil
		}
		return "", fmt.Errorf("configured shell.path %q not found", configured)
	}
	for _, c := range defaultBashPaths() {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, nil
		}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return p, nil
	}
	return "", errors.New("bash not found: install Git for Windows or set shell.path in config.toml")
}

func (s *Shell) start() (*proc, error) {
	cmd := exec.Command(s.Bin, "--noprofile", "--norc")
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(),
		"TERM=dumb", "PS1=", "PS2=", "HISTFILE=",
		"PAGER=cat", "GIT_PAGER=cat", "GIT_TERMINAL_PROMPT=0",
	)
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = w
	cmd.Stderr = w
	in, err := cmd.StdinPipe()
	if err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	// StdinPipe() wires the write end as the child's stdin automatically; do not set cmd.Stdin.
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	w.Close()

	p := &proc{cmd: cmd, stdin: in, out: bufio.NewReaderSize(r, 256*1024), r: r,
		lines: make(chan lineRes, 256), done: make(chan struct{})}
	go func() {
		defer close(p.lines)
		for {
			line, err := p.out.ReadString('\n')
			if line != "" || err != nil {
				select {
				case p.lines <- lineRes{line, err}:
				case <-p.done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return p, nil
}

func randToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Run executes one command in the persistent shell. onOutput receives new output as it arrives.
func (s *Shell) Run(ctx context.Context, command string, onOutput func(string)) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	res := Result{ExitCode: -1}
	start := time.Now()

	if s.proc == nil || s.proc.dead {
		p, err := s.start()
		if err != nil {
			return res, fmt.Errorf("start shell: %w", err)
		}
		if s.hadOne {
			res.Restarted = true
		}
		s.proc = p
		s.hadOne = true
	}
	p := s.proc

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tok := randToken()
	marker := "\x1eVAH:" + tok + ":"
	script := fmt.Sprintf("{ %s\n} </dev/null\n__vah_ec=$?\nprintf '\\036VAH:%s:%%d\\036\\n' \"$__vah_ec\"\n", command, tok)
	if _, err := io.WriteString(p.stdin, script); err != nil {
		p.kill()
		s.proc = nil
		return res, fmt.Errorf("write to shell: %w", err)
	}

	var buf strings.Builder
	exitCode := -1
	got := false
	for !got {
		select {
		case <-runCtx.Done():
			p.kill()
			s.proc = nil
			res.Output = buf.String()
			res.Duration = time.Since(start)
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				res.TimedOut = true
				res.ExitCode = -1
				return res, nil
			}
			return res, runCtx.Err()
		case cr, ok := <-p.lines:
			if !ok {
				p.dead = true
				s.proc = nil
				res.Output = buf.String()
				res.Duration = time.Since(start)
				if cr.err != nil {
					return res, fmt.Errorf("shell exited: %v", cr.err)
				}
				return res, errors.New("shell exited unexpectedly")
			}
			line := cr.line
			if idx := strings.Index(line, marker); idx >= 0 {
				pre := line[:idx]
				if pre != "" {
					buf.WriteString(pre)
					if onOutput != nil {
						onOutput(pre)
					}
				}
				rest := line[idx+len(marker):]
				if end := strings.IndexByte(rest, '\x1e'); end >= 0 {
					if code, err := strconv.Atoi(rest[:end]); err == nil {
						exitCode = code
					}
				}
				got = true
				continue
			}
			if line != "" {
				buf.WriteString(line)
				if onOutput != nil {
					onOutput(line)
				}
			}
		}
	}

	res.Output = buf.String()
	res.ExitCode = exitCode
	res.Duration = time.Since(start)
	return res, nil
}

func (s *Shell) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != nil {
		s.proc.kill()
		s.proc = nil
	}
}

// TruncateOutput keeps head bytes at the start and tail bytes at the end of s.
func TruncateOutput(s string, head, tail int) (string, bool) {
	if len(s) <= head+tail {
		return s, false
	}
	omitted := len(s) - head - tail
	return s[:head] + fmt.Sprintf("\n... [output truncated: %d bytes omitted] ...\n", omitted) + s[len(s)-tail:], true
}
