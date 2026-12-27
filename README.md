# vah

Personal coding-agent harness: TUI, headless (`vah run`), HTTP (`vah serve`).

- Spec (single source of truth): [docs/SPEC.md](docs/SPEC.md)
- Status:
  - M0: config, `doctor`, JSONL journal, OpenAI-compatible streaming client,
    persistent bash shell, `vah run`, approval y/n/a, `--yolo`, `--json`.
  - M1: Spine tree (`internal/spine`), strict scope mode (`bash` rejected at
    root), `spine` tool (open/close/next), `memory` tool (global + project,
    4 KB cap), 60/80/90% context nudges, `/spine on|off` toggle.
  - M2 (first pass): bubbletea TUI — status bar with context/savings,
    live scope tree, streaming output, approval prompt, `/spine`, `/yolo`.
  - Next: M3 (`vah search`), M4 (`vah serve`), M5 (flat auto-compaction).
- Build: `go build -o bin/vah.exe ./cmd/vah` (Go 1.22+; on Windows `go` lives in
  `C:\Program Files\Go\bin`).
- Config: `%APPDATA%\vah\config.toml` (Windows) / `~/.config/vah/config.toml`.
  API key: env `VAH_API_KEY` or `credentials.toml` (via `vah init`).
- Works directly against `https://opencode.ai/zen/go/v1` (adds the required
  `x-opencode-session` header automatically); no local bridge needed.
