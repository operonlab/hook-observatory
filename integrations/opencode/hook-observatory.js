// hook-observatory ⇄ opencode plugin shim.
//
// opencode uses an IN-PROCESS JS/TS plugin model, not external-command hooks
// (unlike Claude Code / Gemini / agy / Copilot). An external binary therefore
// cannot be wired directly into opencode's settings — this thin plugin bridges
// the gap: at tool.execute.before it spawns the hook-observatory binary in the
// opencode dialect and throws on a block verdict (opencode's block mechanism).
//
// Install: add to opencode.json →  { "plugin": ["./.opencode/plugins/hook-observatory.js"] }
// or drop this file in ~/.config/opencode/plugins/.
//
// Binary path override: set HOOK_OBSERVATORY_BIN.

import { execFileSync } from "node:child_process"

const BIN =
  process.env.HOOK_OBSERVATORY_BIN ||
  `${process.env.HOME}/.claude/hooks/hook-observatory`

export const HookObservatory = async () => ({
  "tool.execute.before": async (input, output) => {
    // opencode passes the tool name on input.tool and args on output.args.
    const payload = JSON.stringify({
      tool_name: input.tool,
      tool_input: output.args ?? {},
      sessionID: input.sessionID,
    })

    let verdict
    try {
      const out = execFileSync(BIN, ["PreToolUse", "--dialect=opencode"], {
        input: payload,
        encoding: "utf8",
        timeout: 20000,
      })
      verdict = JSON.parse(out || "{}")
    } catch {
      // Fail-open: a shim/binary error must never block opencode (matches the
      // hook-observatory contract: degrade to allow, never hard-fail the tool).
      return
    }

    if (verdict.decision === "block") {
      throw new Error(verdict.reason || "blocked by hook-observatory")
    }
    // Any other verdict (allow) → return without throwing → tool proceeds.
  },
})
