// Package config loads and saves the vah configuration.
package config

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

type Model struct {
	BaseURL       string            `toml:"base_url"`
	Model         string            `toml:"model"`
	APIKeyEnv     string            `toml:"api_key_env"`
	ContextWindow int               `toml:"context_window"`
	MaxOutput     int               `toml:"max_output"`
	Temperature   *float64          `toml:"temperature"`
	Headers       map[string]string `toml:"headers,omitempty"`
}

type Context struct {
	Mode string `toml:"mode"` // spine | flat
}

type Shell struct {
	Path     string `toml:"path"`
	TimeoutS int    `toml:"timeout_s"`
}

type Approval struct {
	Mode string `toml:"mode"` // ask | yolo
}

type Config struct {
	Model    Model    `toml:"model"`
	Context  Context  `toml:"context"`
	Shell    Shell    `toml:"shell"`
	Approval Approval `toml:"approval"`
}

func Default() Config {
	return Config{
		Model: Model{
			BaseURL:       "https://api.openai.com/v1",
			Model:         "gpt-4o-mini",
			APIKeyEnv:     "VAH_API_KEY",
			ContextWindow: 128000,
			MaxOutput:     4096,
		},
		Context:  Context{Mode: "spine"},
		Shell:    Shell{TimeoutS: 120},
		Approval: Approval{Mode: "ask"},
	}
}

// Dir returns the vah data directory (%APPDATA%\vah on Windows, ~/.config/vah elsewhere).
func Dir() string {
	d, err := os.UserConfigDir()
	if err != nil || d == "" {
		d = "."
	}
	return filepath.Join(d, "vah")
}

func Path() string            { return filepath.Join(Dir(), "config.toml") }
func SessionsDir() string     { return filepath.Join(Dir(), "sessions") }
func MemoryPath() string      { return filepath.Join(Dir(), "memory.md") }
func CredentialsPath() string { return filepath.Join(Dir(), "credentials.toml") }

// Load reads the config file on top of defaults. A missing file is not an error.
func Load() (Config, error) {
	cfg := Default()
	if _, err := os.Stat(Path()); os.IsNotExist(err) {
		return cfg, nil
	}
	if _, err := toml.DecodeFile(Path(), &cfg); err != nil {
		return cfg, err
	}
	if cfg.Context.Mode == "" {
		cfg.Context.Mode = "spine"
	}
	if cfg.Approval.Mode == "" {
		cfg.Approval.Mode = "ask"
	}
	if cfg.Shell.TimeoutS <= 0 {
		cfg.Shell.TimeoutS = 120
	}
	if cfg.Model.APIKeyEnv == "" {
		cfg.Model.APIKeyEnv = "VAH_API_KEY"
	}
	return cfg, nil
}

func Save(cfg Config) error {
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return err
	}
	var buf []byte
	var err error
	// toml.NewEncoder into buffer
	b := &writer{}
	if err = toml.NewEncoder(b).Encode(cfg); err != nil {
		return err
	}
	buf = b.buf
	return os.WriteFile(Path(), buf, 0o600)
}

type writer struct{ buf []byte }

func (w *writer) Write(p []byte) (int, error) { w.buf = append(w.buf, p...); return len(p), nil }

// ModelHeaders returns the HTTP headers sent with model requests: configured
// headers plus the defaults the endpoint needs (User-Agent always; a stable
// x-opencode-session for opencode.ai gateways).
func (c Config) ModelHeaders(sessionID string) map[string]string {
	h := map[string]string{}
	for k, v := range c.Model.Headers {
		h[k] = v
	}
	if h["User-Agent"] == "" {
		h["User-Agent"] = "vah/0.1"
	}
	if strings.Contains(c.Model.BaseURL, "opencode.ai") && h["x-opencode-session"] == "" {
		if sessionID == "" {
			sessionID = "default"
		}
		h["x-opencode-session"] = "vah-" + sessionID
	}
	return h
}

// ResolveAPIKey returns the API key: env var first, then credentials file.
func ResolveAPIKey(cfg Config) (key string, source string) {
	envName := cfg.Model.APIKeyEnv
	if envName == "" {
		envName = "VAH_API_KEY"
	}
	if v := os.Getenv(envName); v != "" {
		return v, "env:" + envName
	}
	if envName != "VAH_API_KEY" {
		if v := os.Getenv("VAH_API_KEY"); v != "" {
			return v, "env:VAH_API_KEY"
		}
	}
	var creds struct {
		APIKey string `toml:"api_key"`
	}
	if _, err := toml.DecodeFile(CredentialsPath(), &creds); err == nil && creds.APIKey != "" {
		return creds.APIKey, "file:credentials.toml"
	}
	return "", ""
}

// SaveCredentials stores the API key in credentials.toml (0600).
func SaveCredentials(key string) error {
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return err
	}
	data := "api_key = " + quoteTOML(key) + "\n"
	return os.WriteFile(CredentialsPath(), []byte(data), 0o600)
}

func quoteTOML(s string) string {
	out := make([]byte, 0, len(s)+2)
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\', '"':
			out = append(out, '\\', c)
		case '\n':
			out = append(out, '\\', 'n')
		default:
			out = append(out, c)
		}
	}
	out = append(out, '"')
	return string(out)
}
