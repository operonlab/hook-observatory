# Changelog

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
