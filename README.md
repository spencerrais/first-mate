# first-mate

Self-contained Go CLI (`fm`) for project-level multi-repo orchestration on top of `git worktree`, `herdr-core` (`hc`), and Herdr Desktop (`herdr-app`).

## Goals

- Manage project workspaces under `~/Work/projects/<slug>/` (`project.toml`, `CONTEXT.md`, `AGENTS.md`, `repos/`).
- Own sibling git worktree creation, listing, safety checks, `.env` copying, and safe removal directly (layout-compatible with `utree`, without shelling out to `ut`).
- Orchestrate scoped worker agents (`agy`, `codex`, `pi`) via `hc` with parent/child messaging, optional model selection (`--model` / `default_model`), and optional Herdr Desktop spaces.
- Bundle and install First Mate's companion assets (`herdr-core` templates, `herdr-app` `first-mates` sidebar mod, and `first-mate` layout) via `fm setup`.

## Build

```bash
go build -o ~/.local/bin/fm ./cmd/fm
```

## Test

```bash
go test ./...
```
