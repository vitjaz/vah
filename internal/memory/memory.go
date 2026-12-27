// Package memory manages the two curated memory files (global and project).
package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"vah/internal/config"
)

const Limit = 4096

type Scope string

const (
	Global  Scope = "global"
	Project Scope = "project"
)

func Path(scope Scope, projectDir string) (string, error) {
	switch scope {
	case Global:
		return config.MemoryPath(), nil
	case Project:
		return filepath.Join(projectDir, ".harness", "memory.md"), nil
	default:
		return "", fmt.Errorf("unknown memory scope %q (use global or project)", scope)
	}
}

// Snapshot returns the memory block injected into the system prompt at session start.
func Snapshot(projectDir string) string {
	var parts []string
	read := func(scope Scope, label string) {
		p, err := Path(scope, projectDir)
		if err != nil {
			return
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return
		}
		txt := strings.TrimSpace(string(b))
		if txt == "" {
			return
		}
		parts = append(parts, fmt.Sprintf("<%s>\n%s\n</%s>", label, txt, label))
	}
	read(Global, "global-memory")
	read(Project, "project-memory")
	return strings.Join(parts, "\n")
}

// Apply performs add / replace / remove on one memory file.
func Apply(projectDir string, scope Scope, action, text, oldText string) (string, error) {
	path, err := Path(scope, projectDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	cur := ""
	if b, err := os.ReadFile(path); err == nil {
		cur = string(b)
	} else if !os.IsNotExist(err) {
		return "", err
	}

	var next string
	switch action {
	case "add":
		text = strings.TrimRight(text, "\n")
		if strings.TrimSpace(text) == "" {
			return "", errors.New("add requires non-empty text")
		}
		// idempotent: skip if the exact entry is already present
		if strings.Contains(cur, text) {
			return "already present", nil
		}
		next = cur
		if next != "" && !strings.HasSuffix(next, "\n") {
			next += "\n"
		}
		next += text + "\n"
	case "replace":
		if oldText == "" {
			return "", errors.New("replace requires old_text")
		}
		if !strings.Contains(cur, oldText) {
			return "", errors.New("old_text not found in memory")
		}
		next = strings.Replace(cur, oldText, text, 1)
	case "remove":
		if oldText == "" {
			return "", errors.New("remove requires old_text")
		}
		if !strings.Contains(cur, oldText) {
			return "", errors.New("old_text not found in memory")
		}
		next = strings.Replace(cur, oldText, "", 1)
		next = strings.TrimRight(next, "\n")
		if next != "" {
			next += "\n"
		}
	default:
		return "", fmt.Errorf("unknown memory action %q (use add|replace|remove)", action)
	}

	if len(next) > Limit {
		return "", fmt.Errorf("memory file would be %d bytes, limit is %d; shorten or replace existing entries", len(next), Limit)
	}
	if err := writeAtomic(path, []byte(next)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s memory updated (%d/%d bytes)", scope, len(next), Limit), nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".memory-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// Size returns the current byte length of a memory file.
func Size(scope Scope, projectDir string) int {
	p, err := Path(scope, projectDir)
	if err != nil {
		return 0
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	return len(b)
}
