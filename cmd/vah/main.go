// Command vah is a personal coding-agent harness.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"vah/internal/agent"
	"vah/internal/config"
	"vah/internal/journal"
	"vah/internal/provider"
	"vah/internal/shell"
	"vah/internal/tui"
)

const version = "0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		return cmdTUI(nil)
	}
	switch args[0] {
	case "tui":
		return cmdTUI(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "init":
		return cmdInit(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "version", "--version", "-v":
		fmt.Println("vah", version)
		return 0
	case "help", "--help", "-h":
		fmt.Print(usage())
		return 0
	default:
		fmt.Fprintf(os.Stderr, "vah: unknown command %q\n\n%s", args[0], usage())
		return 2
	}
}

func usage() string {
	return `vah — personal coding-agent harness

Usage:
  vah                           start the TUI (same as 'vah tui')
  vah tui [--cwd dir] [--mode spine|flat]
  vah run [flags] <prompt...>   run one task headless
  vah init                      interactive config wizard
  vah doctor                    check config, shell, API
  vah version                   print version

Run flags:
  --cwd <dir>        working directory (default: current)
  --yolo             approve every bash command for this session
  --allow a,b        approve commands starting with these prefixes
  --model <id>       override model from config
  --json             emit journal events as JSONL to stdout
`
}

func cmdTUI(args []string) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	cwd := fs.String("cwd", "", "working directory")
	mode := fs.String("mode", "", "context mode spine|flat")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "vah: load config: %v\n", err)
		return 1
	}
	if *mode == "spine" || *mode == "flat" {
		cfg.Context.Mode = *mode
	}
	dir := *cwd
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if err := tui.Run(cfg, dir); err != nil {
		fmt.Fprintf(os.Stderr, "vah: %v\n", err)
		return 1
	}
	return 0
}

func cmdInit(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "vah: load config: %v\n", err)
		return 1
	}
	in := bufio.NewReader(os.Stdin)
	ask := func(label, def string) string {
		if def != "" {
			fmt.Printf("%s [%s]: ", label, def)
		} else {
			fmt.Printf("%s: ", label)
		}
		line, _ := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return def
		}
		return line
	}

	fmt.Println("vah init — writes", config.Path())
	cfg.Model.BaseURL = strings.TrimRight(ask("base_url", cfg.Model.BaseURL), "/")
	cfg.Model.Model = ask("model", cfg.Model.Model)
	cfg.Model.APIKeyEnv = ask("api key env var name", cfg.Model.APIKeyEnv)
	fmt.Print("api key (stored in credentials.toml; empty = keep existing): ")
	key, _ := in.ReadString('\n')
	key = strings.TrimSpace(key)
	cw := ask("context window (tokens)", fmt.Sprint(cfg.Model.ContextWindow))
	if n, err := parseInt(cw); err == nil && n > 0 {
		cfg.Model.ContextWindow = n
	}
	mo := ask("max output (tokens)", fmt.Sprint(cfg.Model.MaxOutput))
	if n, err := parseInt(mo); err == nil && n > 0 {
		cfg.Model.MaxOutput = n
	}
	mode := ask("context mode (spine|flat)", cfg.Context.Mode)
	if mode == "spine" || mode == "flat" {
		cfg.Context.Mode = mode
	}
	if bash, err := shell.FindBash(cfg.Shell.Path); err == nil {
		fmt.Println("bash found:", bash)
	} else {
		fmt.Println("bash NOT found:", err)
		cfg.Shell.Path = ask("shell.path (bash.exe)", cfg.Shell.Path)
	}
	if err := config.Save(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "vah: save config: %v\n", err)
		return 1
	}
	if key != "" {
		if err := config.SaveCredentials(key); err != nil {
			fmt.Fprintf(os.Stderr, "vah: save credentials: %v\n", err)
			return 1
		}
		fmt.Println("api key saved to", config.CredentialsPath())
	}
	fmt.Println("config saved to", config.Path())
	return 0
}

func parseInt(s string) (int, error) {
	var n int
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number")
		}
		n = n*10 + int(r-'0')
	}
	if len(s) == 0 {
		return 0, fmt.Errorf("empty")
	}
	return n, nil
}

func cmdDoctor(args []string) int {
	failed := 0
	ok := func(name, detail string) { fmt.Printf("  ok    %-12s %s\n", name, detail) }
	bad := func(name, detail string) { failed++; fmt.Printf("  FAIL  %-12s %s\n", name, detail) }
	warn := func(name, detail string) { fmt.Printf("  warn  %-12s %s\n", name, detail) }

	cfg, err := config.Load()
	if err != nil {
		bad("config", err.Error())
		return 1
	}
	if _, err := os.Stat(config.Path()); err == nil {
		ok("config", config.Path())
	} else {
		warn("config", "not created yet ("+config.Path()+"); run `vah init`")
	}

	if bash, err := shell.FindBash(cfg.Shell.Path); err != nil {
		bad("shell", err.Error())
	} else {
		ok("shell", bash)
	}

	key, src := config.ResolveAPIKey(cfg)
	if key == "" {
		bad("api key", "not found: set env "+cfg.Model.APIKeyEnv+" or run `vah init`")
	} else {
		ok("api key", "from "+src)
	}

	if key != "" {
		c := provider.New(cfg.Model.BaseURL, key)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		models, err := c.ListModels(ctx)
		cancel()
		if err != nil {
			bad("api", err.Error())
		} else {
			n := 0
			if arr, ok := models["data"].([]any); ok {
				n = len(arr)
			}
			ok("api", fmt.Sprintf("%s reachable (%d models)", cfg.Model.BaseURL, n))
		}
	}

	if err := os.MkdirAll(config.SessionsDir(), 0o755); err != nil {
		bad("data dir", err.Error())
	} else if f, err := os.CreateTemp(config.SessionsDir(), ".write-test-*"); err != nil {
		bad("data dir", err.Error())
	} else {
		name := f.Name()
		f.Close()
		os.Remove(name)
		ok("data dir", config.Dir())
	}
	ids, _ := journal.ListSessions(config.SessionsDir())
	ok("sessions", fmt.Sprintf("%d saved", len(ids)))
	if cfg.Context.Mode == "spine" || cfg.Context.Mode == "flat" {
		ok("context", "mode "+cfg.Context.Mode)
	} else {
		warn("context", "unknown mode "+cfg.Context.Mode+"; will use spine")
	}
	fmt.Printf("  info  model        %s (context_window=%d, max_output=%d)\n", cfg.Model.Model, cfg.Model.ContextWindow, cfg.Model.MaxOutput)
	if failed > 0 {
		return 1
	}
	return 0
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cwd := fs.String("cwd", "", "working directory")
	yolo := fs.Bool("yolo", false, "approve all commands")
	allow := fs.String("allow", "", "comma-separated command prefixes to approve")
	jsonOut := fs.Bool("json", false, "emit journal events as JSONL to stdout")
	model := fs.String("model", "", "override model")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		fmt.Fprintln(os.Stderr, "vah: run requires a prompt")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "vah: load config: %v\n", err)
		return 1
	}
	var allowList []string
	if *allow != "" {
		allowList = strings.Split(*allow, ",")
	}
	interactive := false
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		interactive = true
	}
	opt := agent.Options{
		Prompt:      prompt,
		Cwd:         *cwd,
		Yolo:        *yolo,
		Allow:       allowList,
		JSON:        *jsonOut,
		Model:       *model,
		Interactive: interactive,
	}
	a, err := agent.New(cfg, opt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "vah: %v\n", err)
		return 1
	}
	if !opt.JSON {
		fmt.Fprintf(os.Stderr, "session %s  journal %s\n", a.SessionID(), a.JournalPath())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := a.Run(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "\nvah: interrupted")
			return 130
		}
		fmt.Fprintf(os.Stderr, "vah: %v\n", err)
		return 1
	}
	return 0
}
