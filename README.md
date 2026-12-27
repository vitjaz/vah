# vah

Personal coding-agent harness: TUI, headless (`vah run`), HTTP (`vah serve`).

- Spec (single source of truth): [docs/SPEC.md](docs/SPEC.md)
- Status: M0 (headless flat run + journal + bash tool) and M1 core (Spine tree,
  strict scope mode, `spine` and `memory` tools) implemented; TUI next.
- Language: Go. Build: `go build -o bin/vah.exe ./cmd/vah`
