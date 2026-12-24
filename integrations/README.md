# hook-observatory — Cross-CLI Hook Integration

One binary, multi-CLI hook dialects. Select the dialect with `--dialect=<cli>` on
the hook command (absent → `claude`, back-compat). The binary translates each
CLI's input layout and allow/deny vocabulary to/from a neutral core.

## Dialect matrix

| CLI | dialect | pre-tool event | tool/args input | allow signal | deny signal | e2e |
|-----|---------|----------------|-----------------|-------------|------------|-----|
| Claude Code | `claude` | `PreToolUse` | `tool_name`/`tool_input` | `{}` (silent), exit 0 | `decision:block`, exit 0 | ✓ PASS |
| Codex CLI | `claude`¹ | `PreToolUse` | `tool_name`/`tool_input` | `{}`, exit 0 | `decision:block`, exit 0 | ✓ PASS |
| Gemini CLI | `gemini` | `BeforeTool` | `tool_name`/`tool_input` | `decision:allow`, exit 0 | `decision:deny` + **exit 2** | (binary) |
| Qwen Code | `qwen` | `PreToolUse` | `tool_name`/`tool_input` | `decision:allow`, exit 0 | `decision:deny` + **exit 2** | ✓ PASS |
| Antigravity (agy) | `agy` | `PreToolUse` | `toolCall.name`/`toolCall.args` | **`decision:allow`**², exit 0 | **`decision:deny`**, exit 0 | ✓ PASS |
| GitHub Copilot | `copilot` | `preToolUse` | `toolName`/`toolArgs`(string) | `permissionDecision:allow` | `permissionDecision:deny` | ✓ PASS |
| opencode | `opencode` | `tool.execute.before` | in-process plugin | (no throw) | `throw` | ✓ PASS |
| Grok Build TUI | `grok` | `PreToolUse` | `toolName`/`toolInput`(object) | `decision:allow`, exit 0 | `decision:deny` + **exit 2** | unit ✓ |

¹ **Codex has no dedicated dialect** — its protocol is claude-compatible
(`tool_name`/`tool_input`, default-allow, `decision:block`). Use no `--dialect` flag.

² **agy 1.1.0 (2026-07-08) renamed the allow token `accept` → `allow`.** The old
`accept` now fails with `unknown pre-tool hook decision "accept"` and the call is
denied even under `--dangerously-skip-permissions` (agy is default-deny). Verified
by decision-matrix probe against agy 1.1.0, 2026-07-10. Expect this vocabulary to
drift again on agy auto-updates — if every tool call suddenly gets blocked after
an agy upgrade, re-probe the decision token first.

⚠️ **Two non-obvious traps (caught by real-CLI e2e, not docs):**
- **agy** reject token is `deny`, NOT `block` — `block` is silently ignored (tool runs anyway).
- **qwen/gemini** `PreToolUse` gate on the **EXIT CODE** (2 = block), NOT the stdout JSON
  decision (verified against qwen 0.17.1 `cli.js`; the JSON-decision path is a different
  event, `PermissionRequest`). The binary emits `exit 2` + stderr reason for these dialects.

## Install per CLI

**Claude Code** — `~/.claude/settings.json` (no flag needed):
```json
{ "hooks": { "PreToolUse": [ { "matcher": "", "hooks": [
  { "type": "command", "command": "~/.claude/hooks/hook-observatory PreToolUse" } ] } ] } }
```

**agy (Antigravity)** — `~/.gemini/config/hooks.json` AND `~/.gemini/antigravity-cli/hooks.json`:
```json
{ "hook-observatory": { "PreToolUse": [ { "hooks": [
  { "type": "command", "command": "/Users/joneshong/.claude/hooks/hook-observatory PreToolUse --dialect=agy", "timeout": 20 } ] } ] } }
```

**Gemini CLI** — `~/.gemini/settings.json`, event `BeforeTool`, command `... BeforeTool --dialect=gemini`.

**Qwen Code** — `~/.qwen/settings.json` top-level `hooks.PreToolUse`, command `... PreToolUse --dialect=qwen`.
Headless: `qwen -p "..." --yolo`. Block is enforced via exit 2 (not stdout JSON).

**Copilot CLI** — user-level hooks live in `~/.copilot/settings.json` under the top-level
`hooks` key (NOT `~/.copilot/hooks/*.json` — that path is the per-plugin format; repo hooks
go in `<gitRoot>/.github/hooks`). Shape: `{"hooks":{"preToolUse":[{"type":"command","bash":"... preToolUse --dialect=copilot","timeoutSec":20}]}}`.
Headless: `copilot --allow-all-tools -p "..."`.

**opencode** — in-process plugin (no external hook API). Copy
`integrations/opencode/hook-observatory.js` to `~/.config/opencode/plugins/` or
reference it in `opencode.json` `plugin[]`. The shim spawns the binary with
`--dialect=opencode` and throws on a block verdict.

**Grok Build TUI** — `~/.grok/hooks/hook-observatory.json` (native hooks dir).
Grok also scans Claude hooks by default (`~/.claude/settings.json`); those fire
**without** `--dialect=grok` and mis-parse Grok's camelCase payload. Prefer
disabling Claude hook compat and installing native hooks:

```toml
# ~/.grok/config.toml
[compat.claude]
hooks = false
```

```json
// ~/.grok/hooks/hook-observatory.json
{
  "hooks": {
    "PreToolUse": [{
      "hooks": [{
        "type": "command",
        "command": "/Users/joneshong/.claude/hooks/hook-observatory PreToolUse --dialect=grok",
        "timeout": 20
      }]
    }],
    "PostToolUse": [{
      "hooks": [{
        "type": "command",
        "command": "/Users/joneshong/.claude/hooks/hook-observatory PostToolUse --dialect=grok",
        "timeout": 20
      }]
    }],
    "SessionStart": [{
      "hooks": [{
        "type": "command",
        "command": "/Users/joneshong/.claude/hooks/hook-observatory SessionStart --dialect=grok",
        "timeout": 20
      }]
    }],
    "SessionEnd": [{
      "hooks": [{
        "type": "command",
        "command": "/Users/joneshong/.claude/hooks/hook-observatory SessionEnd --dialect=grok",
        "timeout": 20
      }]
    }],
    "Stop": [{
      "hooks": [{
        "type": "command",
        "command": "/Users/joneshong/.claude/hooks/hook-observatory Stop --dialect=grok",
        "timeout": 20
      }]
    }],
    "UserPromptSubmit": [{
      "hooks": [{
        "type": "command",
        "command": "/Users/joneshong/.claude/hooks/hook-observatory UserPromptSubmit --dialect=grok",
        "timeout": 20
      }]
    }]
  }
}
```

Tool-name map (Grok → canonical): `run_terminal_command`→`Bash`,
`read_file`→`Read`, `search_replace`→`Edit`, `web_search`/`web_fetch`/`grep`.

## Notes
- Tool names are canonicalized per dialect (agy `run_command`→`Bash`, gemini
  `run_shell_command`→`Bash`, etc.) so security handlers (bash_safety,
  secret_scan, rtk_rewrite) fire across all dialects, not just claude.
- agy non-shell tool names are not yet first-hand verified; only `run_command`
  is mapped. Others pass through (observability-only). Extend `canonicalToolNames`
  in `internal/core/dialect.go` as they're confirmed.
