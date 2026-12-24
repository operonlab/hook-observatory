<!-- doctype: contract -->
<h1 align="center">hook-observatory</h1>

<p align="center"><b>所有程式開發 AI CLI 共用一支 hook 執行檔。</b></p>

<p align="center"><a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue"></a> <img alt="Go 1.25 or later" src="https://img.shields.io/badge/Go-1.25%2B-00add8"> <img alt="macOS and Linux" src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux-black"> <a href="https://github.com/operonlab/hook-observatory/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/operonlab/hook-observatory"></a></p>

<p align="center"><a href="README.md">English</a> · 繁體中文 · <a href="README.ja.md">日本語</a> · <a href="README.ko.md">한국어</a></p>

把 Claude Code、Codex、Antigravity、Grok、Copilot 等工具的每個 hook 都指向同一支執行檔。它從標準輸入讀取事件，執行符合條件的處理器（安全檢查、改寫、注入上下文、通知、遙測），再用呼叫端 CLI 預期的格式回覆。同一套規則只需寫一次，就能保護你使用的每個 agent。

<p align="center"><img src="docs/readme/how-it-works.svg" width="900" alt="九種程式開發 AI CLI 將 hook 事件傳給同一支 hook-observatory 執行檔。它解析各 CLI 的資料，依序或以行為樹執行共用處理器，再以該 CLI 的格式回傳結果。"></p>

## 處理的工作

| | 範例 | 事件 |
|---|---|---|
| **檢查關卡** | 阻擋破壞性的 shell 指令、洩漏的密鑰、未驗證的 commit、有風險的 skill 檔案 | `PreToolUse`、`Stop`、`SubagentStop` |
| **改寫** | 改寫 shell 指令、編輯後格式化檔案 | `PreToolUse`、`PostToolUse` |
| **上下文** | 取回相關記憶、開場摘要、交接筆記 | `UserPromptSubmit`、`SessionStart`、`SubagentStart` |
| **通知** | 工作完成或需要你處理時，發出語音與終端通知 | `Stop`、`Notification` |
| **遙測** | 記錄各處理器與每次派發的耗時、事件暫存紀錄 | 每個事件 |

處理器分成模組，可在設定中開關。需要連接其他本機服務的整合預設關閉。

## 支援的 CLI

以下資訊於 2026-12-12 對照各 CLI 已安裝的版本與文件確認。

| CLI | 確認版本 | Hook 設定位置 | `--dialect` | 狀態 |
|---|---|---|---|---|
| Claude Code | 2.1.345 | `~/.claude/settings.json`，由 `install.sh` 寫入 | `claude`（預設） | ✅ 實測 |
| Antigravity (`agy`) | 1.5.30 | `~/.gemini/config/hooks.json` | `agy` | ✅ 實測 |
| Grok CLI | 1.0.62 | `~/.grok/hooks/*.json` | `grok` | ✅ 實測 |
| GitHub Copilot CLI | 1.0.124 | `~/.copilot/settings.json` 中的 `hooks`，或 `~/.copilot/hooks/*.json` | `copilot` | ✅ 實測 |
| Codex CLI | 0.177.1 | `~/.codex/hooks.json`，並設定 `features.hooks = true`，透過 `/hooks` 信任該 hook | `codex` | 🧪 測試涵蓋 |
| Qwen Code | 0.29.8 | `~/.qwen/settings.json` 中的 `hooks` | `qwen` | 🧪 測試涵蓋 |
| Hermes Agent | 1.0.2 | `~/.hermes/config.yaml` 中的 `hooks:`，並於 `~/.hermes/shell-hooks-allowlist.json` 核准 | `hermes` | 🧪 測試涵蓋 |
| OpenCode | 1.19.6 | 外掛轉接程式 [`integrations/opencode/hook-observatory.js`](integrations/opencode/hook-observatory.js) | `opencode` | 🧪 測試涵蓋 |
| Kimi Code | 0.36.1 | `~/.kimi-code/config.toml` 中的 `[[hooks]]` | `kimi` | ⚠️ 部分支援 |
| Gemini CLI | 已退役 | 保留給既有安裝 | `gemini` | 🧪 測試涵蓋 |
| Pi | 1.3.0 | 程序內的 TypeScript 擴充功能 | — | ❌ 不支援 |

✅ **實測**：已把已知有問題的 shell 指令送進實際接上 hook 的 CLI，並確認 CLI 拒絕執行。🧪 **測試涵蓋**：測試涵蓋資料解析、工具名稱對應與封鎖時的退出碼，但沒有透過實際 CLI 執行。⚠️ **部分支援**：可解析資料，但 CLI 的 shell 呼叫目前還不會進入 shell 檢查關卡。

## 與眾不同之處

- **每種 CLI 地位相同。** `--dialect` 只決定如何讀取資料、如何寫出結果。各 CLI 自己的工具名稱會對應到同一組標準名稱（`run_terminal_command`、`terminal`、`run_command` 都會變成 `Bash`），因此一個 shell 檢查關卡就能涵蓋所有 agent。
- **使用各 CLI 的原生回覆格式。** 每種 CLI 都會收到它能讀取的 JSON 和它會遵守的退出碼；Codex、Grok、Hermes、Copilot 與 Qwen 的呼叫遭封鎖時，也會在標準錯誤輸出看到原因，並收到退出碼 2。
- **CLI 允許時，發生錯誤就放行。** 程式 panic 或資料格式錯誤時會回傳空結果，不會回傳錯誤。多數 CLI 會繼續執行；agy 和 Copilot 會拒絕沒有明確 `allow` 的呼叫，因此在這兩種 CLI 中，程式當掉反而會封鎖呼叫。
- **安全時平行執行。** 可讓指定事件使用樹狀派發；沒有共用狀態的處理器會同時執行，輸出與依序執行時逐位元組相同。詳見[派發](#派發)。
- **不需要直譯器。** 只有一支約 9 MB 的 Go 執行檔；`PreToolUse` 執行 12 個處理器的耗時中位數為 14 毫秒。
- **容易接上新的 CLI。** 設定 `HOOK_OBSERVATORY_CAPTURE_DIR` 後，每個事件的資料與回覆都會記錄下來，一個事件一個檔案。

## 安裝

### Homebrew

支援 macOS 和 Linux。

```sh
brew install operonlab/tap/hook-observatory
hook-observatory-setup   # copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`brew upgrade` 之後要再執行一次 `hook-observatory-setup`。`hook-observatory-setup --uninstall` 會移除它新增的設定。

### 從原始碼建置

需要 Go 1.25+ 和 `jq`。

```sh
git clone https://github.com/operonlab/hook-observatory.git
cd hook-observatory
./install.sh   # build, copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`install.sh` 會把執行檔放在 `~/.claude/hooks/hook-observatory`，並將 11 個事件的設定合併進 `~/.claude/settings.json`，保留原有的 hook。請在複製下來的目錄裡執行：它會用旁邊的原始碼建置，所以用 `curl` 管線直接執行行不通。`./install.sh --uninstall` 會移除它新增的設定；執行檔會保留，直到你自行刪除。

在 macOS 上，`git pull` 之後可以用 `make install` 重新建置並就地替換執行檔（ad-hoc 簽章、冒煙測試、原子替換）。它不會動 `settings.json`，所以第一次請先執行 `./install.sh`。

## 接上其他 CLI

每個 hook 設定都執行同一個指令。即使 CLI 有自己的事件名稱，第一個參數也要傳入標準事件名稱：

```sh
~/.claude/hooks/hook-observatory PreToolUse --dialect=grok
```

| CLI 中的事件 | 第一個參數 |
|---|---|
| `PreToolUse`、`preToolUse`（Copilot）、`pre_tool_call`（Hermes） | `PreToolUse` |
| `PostToolUse`、`postToolUse`、`post_tool_call` | `PostToolUse` |
| `UserPromptSubmit`、`userPromptSubmitted` | `UserPromptSubmit` |
| 每回合結束時：`Stop`、`agentStop`（Copilot）、`post_llm_call`（Hermes） | `Stop` |
| `SessionStart`、`SessionEnd`、`on_session_end`（Hermes） | `SessionStart`、`SessionEnd` |

如果沒有把每回合結束的事件接到 `Stop`，CLI 就不會執行 `Stop` 處理器。`--modules=a,b` 可將執行範圍限於指定的處理器模組。

## 派發

每個事件的處理器分兩階段執行。檢查關卡先執行，沒有時間預算。其餘處理器接著執行，共用 5 秒預算：已開始的處理器一定會跑完；預算或事件的 hook 逾時用盡時，尚未開始的處理器會跳過並記錄。

| | 依序執行（預設） | 樹狀執行（各事件可選用） |
|---|---|---|
| 順序 | 按註冊順序逐一執行 | 標記為 `Parallel` 的處理器同時執行；其餘處理器在旁邊依原順序執行 |
| 輸出 | — | 按註冊順序合併；沒有處理器被跳過時，與依序執行的輸出逐位元組相同 |
| 預算用盡時 | 跳過後面的處理器 | `Parallel` 處理器已經開始，因此仍會跑完 |
| 啟用方式 | — | `dispatcher.tree_events: [UserPromptSubmit]` 或 `HOOK_OBS_TREE_EVENTS=UserPromptSubmit,PreToolUse` |

只有在處理器不與同一事件的其他處理器共用檔案、設定鍵或程序層級狀態時，才會標記為 `Parallel`。`SubagentStop` 使用樹狀模式時，完成檢查關卡也會自動偵測並執行專案檢查（ruff、lint、typecheck），一次最多三項；專案的 `.verify.json` 仍依序執行，除非設定 `"parallel": true`。

這些檢查關卡是提醒漏做步驟的 agent，不是沙箱：存心要繞過的程式還是繞得過。

## 設定

預設值（`config.example.yaml`）已內建在執行檔裡。你的覆寫設定寫在根目錄的 `config.yaml`，根目錄預設是 `~/.hook-observatory/`；安裝程式會先放一份在那裡。

| 變數 | 用途 |
|---|---|
| `HOOK_OBSERVATORY_ROOT` | 根目錄。預設為 `~/.hook-observatory`；如果 `~/workshop/stations/hook-observatory`（上游 monorepo）存在，就用它 |
| `HOOK_DISPATCHER_ROOT` | 同一設定的舊名稱，仍可使用 |
| `HOOK_OBS_TREE_EVENTS` | 以逗號分隔、要使用樹狀執行的事件；覆寫 `dispatcher.tree_events` |
| `HOOK_OBSERVATORY_CAPTURE_DIR` | 將每筆資料與回覆記錄到 `<dir>/<event>.jsonl` |
| `CLAUDE_SESSION_NAMER` | 設為 `native`：在 tmux 裡，把 Claude Code 自己取的對話標題和一個顏色放到輸入框邊框 |

設定檔 `handlers:` 底下的處理器模組：

| 層級 | 模組 | 預設 |
|---|---|---|
| `core` | `safety`（shell、密鑰、skill 和 commit 檢查關卡）、`stopgate`（回合結束與 subagent 完成檢查關卡）、`rewrite`、`doc_swap` | 開啟 |
| `workflow` | `briefing`、`distill`、`maintenance`、`sessionflow`、`plan_impl_notice`、`caption_ship` | 開啟 |
| `workflow` | `pm_autopilot`（需要 `gh`）、`deckcast` | 關閉 |
| `integrations` | `notify`、`telemetry`、`relay`、`sentinel_notify`、`external` | 關閉，可自行開啟 |

## 事件

處理器註冊了 11 個事件：`PreToolUse`、`PostToolUse`、`PermissionRequest`、`UserPromptSubmit`、`SessionStart`、`SessionEnd`、`Stop`、`SubagentStart`、`SubagentStop`、`PreCompact` 和 `Notification`。CLI 傳來的其他事件會得到不執行任何動作的回覆。

多數 CLI 每回合會觸發 `Stop`，結束時觸發一次 `SessionEnd`，兩者各自執行對應的處理器。`agy`、`opencode` 和 `gemini` 沒有每回合的 `Stop`；在這些 CLI 中，工作階段結束時會先執行 `Stop` 處理器，再執行 `SessionEnd` 處理器。

## 效能

根據 Apple silicon Mac 上 2026-12-10 至 12-12 的 `dispatch_timing` 紀錄測得。

| 事件 | 處理器數 | 中位數 | 最慢的 10% |
|---|---|---|---|
| `PreToolUse` | 12 | 14 ms | — |
| `UserPromptSubmit`（樹狀） | 9 | 32 ms | 1.9 s，來自透過 HTTP 取回記憶的處理器 |

每次派發都會將一筆 `dispatch_timing` 紀錄（事件、模式、實際耗時、處理器耗時、跳過數量）寫入 `<spool>/handler-timings.jsonl`。

## 已知限制

- **Kimi**：尚未對應自己的工具名稱，因此 Kimi 的 shell 呼叫不會進入 shell 檢查關卡。
- **Codex**：`apply_patch` 會把修補內容放在 `command`，因此檔案編輯檢查關卡不涵蓋 Codex 的修補。
- **Hermes**：V4A 格式的 `patch` 呼叫沒有路徑，因此檔案編輯檢查關卡看不到它。
- **改寫**不會套用於 `codex`、`kimi` 或 `hermes`：三者對修改後輸入的封裝格式各有要求，目前只實作了 Claude 的格式。
- **Grok** 和 **Copilot** 也會載入 `~/.claude/settings.json` 中 Claude Code 的 hook。如果兩邊都接上，同一個工作階段可能會執行兩次處理器。
- **Copilot**：hook 沒有封鎖的每個呼叫都會收到明確的 `allow`。在互動式工作階段中，這可能跳過 Copilot 自己的確認提示；尚未驗證。
- **OpenCode** 透過在 `tool.execute.before` 拋出錯誤來封鎖，但其文件沒有描述這種做法；尚未在 1.19 上驗證。
- **Pi** 需要像 OpenCode 轉接程式那樣，由 TypeScript 擴充功能呼叫執行檔。
- **Windows** 尚未建置。

## 疑難排解

| 問題 | 檢查方式 |
|---|---|
| hook 一直沒有觸發 | 設定 `HOOK_OBSERVATORY_CAPTURE_DIR=/tmp/hookcap` 後執行 CLI：若該事件沒有產生檔案，表示 CLI 根本沒有呼叫 hook。檢查上表中該 CLI 的設定路徑與事件名稱。 |
| 檢查關卡沒有封鎖 | 查看記錄下來的 `tool_name`：在該 `--dialect` 下，它必須對應到標準名稱（shell 對應 `Bash`）。 |
| "N handlers timed out" | 5 秒預算已用盡。查看 `<spool>/handler-timings.jsonl`，找出耗時較長的處理器。 |
| 讀到錯誤的設定 | `HOOK_OBSERVATORY_ROOT` 決定從哪裡讀取 `config.yaml`。 |

## 開發

```sh
make vet
gofmt -l internal/ cmd/
make test
go test -race ./internal/core/...
```

<details>
<summary>專案目錄</summary>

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

本專案維護於上游 Workshop monorepo 的 `stations/hook-observatory/`，再以 `git subtree split` 發布到這裡，並以 fast-forward 推送。歡迎提交 pull request；變更會先套用到上游。

## 授權

[MIT](LICENSE)。
