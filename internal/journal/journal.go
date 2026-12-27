// Package journal implements the append-only JSONL session journal.
package journal

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const SchemaVersion = 1

type Event struct {
	V    int            `json:"v"`
	Seq  int64          `json:"seq"`
	TS   string         `json:"ts"`
	Type string         `json:"type"`
	Data map[string]any `json:"data,omitempty"`
}

type Writer struct {
	mu   sync.Mutex
	f    *os.File
	seq  int64
	path string
	tee  io.Writer
}

func NewSessionID(t time.Time) string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", t.Format("2006-01-02T15-04-05"), hex.EncodeToString(b[:]))
}

// Create opens a new journal file for appending. The session id doubles as the file name.
func Create(dir, sessionID string) (*Writer, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, sessionID+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &Writer{f: f, path: path}, nil
}

func (w *Writer) Path() string { return w.path }

// SetTee mirrors every event as JSONL to out (used by `vah run --json`).
func (w *Writer) SetTee(out io.Writer) {
	w.mu.Lock()
	w.tee = out
	w.mu.Unlock()
}

func (w *Writer) Emit(typ string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	ev := Event{V: SchemaVersion, Seq: w.seq, TS: time.Now().Format(time.RFC3339Nano), Type: typ, Data: data}
	line, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := w.f.Write(line); err != nil {
		return err
	}
	if w.tee != nil {
		_, _ = w.tee.Write(line)
	}
	return nil
}

func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// ReadAll loads all events from a journal file, skipping lines that cannot be parsed.
func ReadAll(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var out []Event
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	return out, nil
}

// ListSessions returns session ids sorted by file name (ids are time-sortable).
func ListSessions(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if filepath.Ext(name) == ".jsonl" {
			ids = append(ids, name[:len(name)-len(".jsonl")])
		}
	}
	return ids, nil
}
