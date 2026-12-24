<!-- doctype: contract -->
<h1 align="center">hook-observatory</h1>

<p align="center"><b>One hook binary for every coding-agent CLI.</b></p>

<p align="center"><a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue"></a> <img alt="Go 1.25 or later" src="https://img.shields.io/badge/Go-1.25%2B-00add8"> <img alt="macOS and Linux" src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux-black"> <a href="https://github.com/operonlab/hook-observatory/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/operonlab/hook-observatory"></a></p>

<p align="center">English · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a></p>

Point every hook entry of Claude Code, Codex, Antigravity, Grok, Copilot and others at the same binary. It
reads the event on stdin, runs the handlers that match it (safety gates, rewrites, context injection,
notifications, telemetry) and answers in the format the calling CLI expects. One set of rules, written once,
guards every agent you run.

<p align="center"><img src="docs/readme/how-it-works.svg" width="900" alt="Nine coding-agent CLIs send hook events to one hook-observatory binary. It parses each CLI's payload, runs shared handlers in sequence or as a behavior tree, and returns the verdict in that CLI's own format."></p>

## What it handles

| | Examples | Events |
|---|---|---|
| **Gates** | Blocks destructive shell commands, leaked secrets, unverified commits, risky skill files | `PreToolUse`, `Stop`, `SubagentStop` |
| **Rewrites** | Rewrites shell commands, formats files after edits | `PreToolUse`, `PostToolUse` |
| **Context** | Recalls related memory, opening briefings, hand-off notes | `UserPromptSubmit`, `SessionStart`, `SubagentStart` |
| **Notifications** | Voice and terminal notices when work finishes or needs you | `Stop`, `Notification` |
| **Telemetry** | Per-handler and per-dispatch timings, an event spool | every event |

Handlers come in modules that you switch on and off in the config. Integrations that talk to other local
services are off by default.

## Supported CLIs

Checked on 2026-12-12 against the installed version of each CLI and its documentation.

| CLI | Version checked | Hooks live in | `--dialect` | Status |
|---|---|---|---|---|
| Claude Code | 2.1.345 | `~/.claude/settings.json`, written by `install.sh` | `claude` (default) | ✅ live |
| Antigravity (`agy`) | 1.5.30 | `~/.gemini/config/hooks.json` | `agy` | ✅ live |
| Grok CLI | 1.0.62 | `~/.grok/hooks/*.json` | `grok` | ✅ live |
| GitHub Copilot CLI | 1.0.124 | `hooks` in `~/.copilot/settings.json`, or `~/.copilot/hooks/*.json` | `copilot` | ✅ live |
| Codex CLI | 0.177.1 | `~/.codex/hooks.json`, with `features.hooks = true` and the hook trusted via `/hooks` | `codex` | 🧪 tested |
| Qwen Code | 0.29.8 | `hooks` in `~/.qwen/settings.json` | `qwen` | 🧪 tested |
| Hermes Agent | 1.0.2 | `hooks:` in `~/.hermes/config.yaml`, approved in `~/.hermes/shell-hooks-allowlist.json` | `hermes` | 🧪 tested |
| OpenCode | 1.19.6 | plugin shim [`integrations/opencode/hook-observatory.js`](integrations/opencode/hook-observatory.js) | `opencode` | 🧪 tested |
| Kimi Code | 0.36.1 | `[[hooks]]` in `~/.kimi-code/config.toml` | `kimi` | ⚠️ partial |
| Gemini CLI | retired | kept for existing installs | `gemini` | 🧪 tested |
| Pi | 1.3.0 | in-process TypeScript extensions | — | ❌ not supported |

✅ **live**: a known-bad shell command was sent through the real CLI with the hook wired, and the CLI refused
it. 🧪 **tested**: payload parsing, tool-name mapping and the block exit code are covered by tests, not run
through the real CLI. ⚠️ **partial**: payloads parse, but the CLI's shell calls do not reach the shell gate yet.

## What sets it apart

- **Every CLI is a peer.** `--dialect` only changes how the payload is read and how the verdict is written.
  Each CLI's own tool names map to one canonical set (`run_terminal_command`, `terminal`, `run_command` all
  become `Bash`), so one shell gate covers every agent.
- **Native answers.** Each CLI gets the JSON it reads, and the exit code it obeys: Codex, Grok, Hermes,
  Copilot and Qwen also see exit 2 with the reason on stderr when a call is blocked.
- **Fails open where the CLI allows it.** A panic or a malformed payload answers with an empty result, never
  with an error. Most CLIs then carry on; agy and Copilot deny any call without an explicit `allow`, so for
  them a crash blocks the call instead.
- **Parallel where it is safe.** Opt an event into tree dispatch and handlers that share no state run
  concurrently, with output byte-identical to sequential mode. See [Dispatch](#dispatch).
- **No interpreter.** One Go binary of about 9 MB; a `PreToolUse` with 12 handlers takes 14 ms at the
  median.
- **Easy to wire a new CLI.** Set `HOOK_OBSERVATORY_CAPTURE_DIR` and every payload and response is recorded,
  one file per event.

## Install

### Homebrew

macOS or Linux.

```sh
brew install operonlab/tap/hook-observatory
hook-observatory-setup   # copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

Run `hook-observatory-setup` again after `brew upgrade`. `hook-observatory-setup --uninstall` removes the entries.

### From source

Requires Go 1.25+ and `jq`.

```sh
git clone https://github.com/operonlab/hook-observatory.git
cd hook-observatory
./install.sh   # build, copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`install.sh` puts the binary at `~/.claude/hooks/hook-observatory` and merges entries for 11 events into
`~/.claude/settings.json`, keeping any hooks already there. Run it from the clone: it builds from the files
next to it, so piping it from `curl` does not work. `./install.sh --uninstall` removes the entries it added;
the binary stays until you delete it.

On macOS, after a `git pull`, `make install` rebuilds and swaps the binary in place (ad-hoc sign, smoke
test, atomic swap). It does not touch `settings.json`, so run `./install.sh` once first.

## Wire another CLI

Every hook entry runs the same command. Pass the canonical event name as the first argument, even where the
CLI has its own names for events:

```sh
~/.claude/hooks/hook-observatory PreToolUse --dialect=grok
```

| Event in the CLI | First argument |
|---|---|
| `PreToolUse`, `preToolUse` (Copilot), `pre_tool_call` (Hermes) | `PreToolUse` |
| `PostToolUse`, `postToolUse`, `post_tool_call` | `PostToolUse` |
| `UserPromptSubmit`, `userPromptSubmitted` | `UserPromptSubmit` |
| A per-turn end: `Stop`, `agentStop` (Copilot), `post_llm_call` (Hermes) | `Stop` |
| `SessionStart`, `SessionEnd`, `on_session_end` (Hermes) | `SessionStart`, `SessionEnd` |

Without a per-turn end wired to `Stop`, a CLI never runs the `Stop` handlers. `--modules=a,b` limits a run to
the named handler modules.

## Dispatch

Each event's handlers run in two phases. Gates go first, with no time budget. The rest follow and share a
5-second budget: a handler that has started always finishes, and one that has not started when the budget
or the event's hook timeout runs out is skipped and reported.

| | Sequential (default) | Tree (opt in per event) |
|---|---|---|
| Order | One after another, in registration order | Handlers marked `Parallel` run concurrently; the rest keep their order in one sequence beside them |
| Output | — | Merged in registration order: byte-identical to sequential whenever no handler is skipped |
| When the budget runs out | Later handlers are skipped | A `Parallel` handler has already started, so it still runs |
| Turn it on | — | `dispatcher.tree_events: [UserPromptSubmit]` or `HOOK_OBS_TREE_EVENTS=UserPromptSubmit,PreToolUse` |

A handler is marked `Parallel` only when it shares no files, keys or process-wide state with the other
handlers of the same event. With `SubagentStop` in tree mode, the completion gate also runs a project's
auto-detected checks (ruff, lint, typecheck) up to three at a time; a project's `.verify.json` stays
sequential unless it sets `"parallel": true`.

The gates are reminders for an agent that forgot a step, not a sandbox: a program that sets out to get past them can.

## Configuration

The defaults (`config.example.yaml`) are built in. Your overrides go in `config.yaml` in the root directory,
`~/.hook-observatory/` unless you change it; the installer puts a first copy there.

| Variable | Does |
|---|---|
| `HOOK_OBSERVATORY_ROOT` | Root directory. Defaults to `~/.hook-observatory`, or to `~/workshop/stations/hook-observatory` (the upstream monorepo) where that exists |
| `HOOK_DISPATCHER_ROOT` | Older name for the same setting, still honored |
| `HOOK_OBS_TREE_EVENTS` | Comma-separated events to run as a tree; overrides `dispatcher.tree_events` |
| `HOOK_OBSERVATORY_CAPTURE_DIR` | Record every payload and response to `<dir>/<event>.jsonl` |
| `CLAUDE_SESSION_NAMER` | `native`: in tmux, put Claude Code's own session title and a color on the prompt border |

Handler modules, under `handlers:` in the config:

| Tier | Modules | Default |
|---|---|---|
| `core` | `safety` (shell, secret, skill and commit gates), `stopgate` (end-of-turn and subagent-completion gates), `rewrite`, `doc_swap` | on |
| `workflow` | `briefing`, `distill`, `maintenance`, `sessionflow`, `plan_impl_notice`, `caption_ship` | on |
| `workflow` | `pm_autopilot` (needs `gh`), `deckcast` | off |
| `integrations` | `notify`, `telemetry`, `relay`, `sentinel_notify`, `external` | off, opt in |

## Events

Handlers are registered for 11 events: `PreToolUse`, `PostToolUse`, `PermissionRequest`, `UserPromptSubmit`,
`SessionStart`, `SessionEnd`, `Stop`, `SubagentStart`, `SubagentStop`, `PreCompact` and `Notification`. Any
other event a CLI sends is answered with a no-op.

Most CLIs fire `Stop` after every turn and `SessionEnd` once at exit, and each runs its own handlers. Under
`agy`, `opencode` and `gemini`, which have no per-turn `Stop`, a session end runs the `Stop` handlers and
then the `SessionEnd` handlers.

## Performance

Measured from `dispatch_timing` rows on an Apple silicon Mac, 2026-12-10 to 12-12.

| Event | Handlers | Median | Slowest 10% |
|---|---|---|---|
| `PreToolUse` | 12 | 14 ms | — |
| `UserPromptSubmit` (tree) | 9 | 32 ms | 1.9 s, an HTTP memory-recall handler |

Every dispatch writes a `dispatch_timing` row (event, mode, wall time, handler time, skipped count) to
`<spool>/handler-timings.jsonl`.

## Known limitations

- **Kimi**: its own tool names are not mapped yet, so Kimi's shell calls do not reach the shell gate.
- **Codex**: `apply_patch` carries the patch in `command`, so the file-edit gates do not cover Codex patches.
- **Hermes**: a `patch` call in its V4A form carries no path, so the file-edit gates do not see it.
- **Rewrites** are not applied under `codex`, `kimi` or `hermes`: each wants a different envelope for a
  modified input, and only the Claude one is written.
- **Grok** and **Copilot** also load Claude Code's hooks from `~/.claude/settings.json`. With both wired, a
  session may run the handlers twice.
- **Copilot**: every call the hook does not block is answered with an explicit `allow`. In interactive
  sessions that may skip Copilot's own confirmation prompt; this has not been verified.
- **OpenCode** blocks by throwing from `tool.execute.before`, which its docs do not describe; not verified
  on 1.19.
- **Pi** would need a TypeScript extension that calls the binary, as the OpenCode shim does.
- **Windows** is not built.

## Troubleshooting

| Problem | Check |
|---|---|
| A hook never fires | Run the CLI with `HOOK_OBSERVATORY_CAPTURE_DIR=/tmp/hookcap` set: no file for the event means the CLI never called the hook. Check the config path and event name for that CLI above. |
| A gate did not block | Look at the captured `tool_name`: it has to map to the canonical name (`Bash` for shell) under that `--dialect`. |
| "N handlers timed out" | The 5-second budget ran out. Look for slow handlers in `<spool>/handler-timings.jsonl`. |
| Wrong config is used | `HOOK_OBSERVATORY_ROOT` decides where `config.yaml` is read from. |

## Development

```sh
make vet
gofmt -l internal/ cmd/
make test
go test -race ./internal/core/...
```

<details>
<summary>Project layout</summary>

```
cmd/
  hook-observatory/   # the hook entry point
  hook-dashboard/     # HTTP dashboard over <spool>/events.jsonl
  echo-guard-cli/     # test wrapper for the echo guard
  pre-compact-cli/    # test wrapper for the pre-compact path
  shadow-compare/     # dev tool: diff the old Python dispatcher against this one
internal/
  core/               # config, dialects, dispatcher, tree, timing
  handlers/           # one file per handler
  clients/            # HTTP clients
  llmsandbox/         # one-shot Haiku calls in a sandboxed `claude -p` (session namer, TTS summary)
  portregistry/       # vendored copy of the upstream service port table
  textutil/           # byte-budget clipping that never splits a character
integrations/
  opencode/           # OpenCode plugin shim
config.example.yaml   # defaults; override in config.yaml
install.sh            # Claude Code installer
```

</details>

Maintained in the upstream Workshop monorepo under `stations/hook-observatory/` and published here with
`git subtree split`, pushed as a fast-forward. Pull requests are welcome and are applied upstream first.

## License

[MIT](LICENSE).
