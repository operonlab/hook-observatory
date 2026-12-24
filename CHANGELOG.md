# Changelog

## 0.3.1 (2026-12-24)

### New

- At the end of a turn that changed a page (`.tsx`, `.vue`, `.css`, `.html`, …), the agent is reminded once if nothing
  opened it in a browser afterwards. Put `{"mode": "off"}` or `{"mode": "block"}` in
  `~/.claude/data/ui-evidence/config.json` to change that.
- A large deletion from a managed document (`doc_swap`) first keeps a copy of the file. The last three copies per file
  stay in `~/.claude/data/doc-swap/undo/`.
- `CLAUDE_SESSION_NAMER=native`: in tmux, Claude Code's own session title and a color go on the prompt border. Off by
  default; nothing leaves your machine. It replaces the session's name once, also one you gave it before; a `/rename`
  after that stays.
- On macOS, `pkill` with an option after the pattern is blocked: everything after the first pattern is read as more
  patterns there, so `pkill -f name -u me` can match far more than you meant.

### Fixed

- The commit gate lets through most commands that only mention a commit: `grep` and `rg` searches, `echo`, notes written
  with `cat`, commit messages. Anything it cannot be sure of is still checked.
- The commit gate checks every repository named with `git -C` in one command. With a path held in a variable, or several
  `cd`s, it still sees only one.
- Reports about your machine at session start go to Claude Code only, not to other agents that would try to fix them.
- `doc_swap` says nothing where it was never set up.
- tmux is found outside Homebrew's Apple silicon path too.
- Claude Code's automatic session titles are recognized again, so the session namer applies its own.

## 0.3.0 (2026-12-24)

### Before you upgrade from 0.2.1

- The MCP server is gone: `hook-observatory serve` and its three tools (`hook_obs_stats`, `hook_obs_events`,
  `hook_obs_tools`) no longer exist. Remove the entry from your MCP config. Events are written as JSON
  lines to `~/.hook-observatory/spool/` when `handlers.integrations.telemetry` is on; it is off by default.
- After `brew upgrade`, run `hook-observatory-setup`. It replaces the binary in `~/.claude/hooks/` and keeps your own
  hooks. `hook-observatory --install` is gone.
- These handlers were removed: `annotate_insight_hook`, `claudemd_suggest`, `claudemd_writer`, `issue_sync`,
  `read_edit_ratio`, `session_pipeline`. Handlers are now switched by module (`safety`, `stopgate`, `notify`, …); see
  `config.example.yaml`.

### New

- Works with nine more command-line agents: gemini, qwen, agy, copilot, opencode, grok, codex, kimi and hermes. Pass
  `--dialect=<cli>`; a block is delivered the way each one expects it.
- `SessionEnd` is an event of its own for the agents that have one.
- Behaviour-tree dispatch, off by default: list events under `dispatcher.tree_events` and independent handlers run in
  parallel.
- `hook-observatory --version`.

### Fixed

- An install with no config file ran every handler, including the integrations that need services you do not have. The
  defaults are now built in, and your settings are read from `~/.hook-observatory/config.yaml`.
- The `rm -rf` guard also blocks parents of your home directory, and a `$HOME` with a trailing or doubled slash no
  longer lets anything through.
- The project builds from a plain clone again.
