<!-- doctype: contract -->
<h1 align="center">hook-observatory</h1>

<p align="center"><b>すべてのコーディングエージェント CLI で使える、1 つの hook バイナリ。</b></p>

<p align="center"><a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue"></a> <img alt="Go 1.25 or later" src="https://img.shields.io/badge/Go-1.25%2B-00add8"> <img alt="macOS and Linux" src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux-black"> <a href="https://github.com/operonlab/hook-observatory/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/operonlab/hook-observatory"></a></p>

<p align="center"><a href="README.md">English</a> · <a href="README.zh-TW.md">繁體中文</a> · 日本語 · <a href="README.ko.md">한국어</a></p>

Claude Code、Codex、Antigravity、Grok、Copilot などの hook を、すべて同じバイナリに向けます。標準入力からイベントを読み取り、該当するハンドラー（安全性チェック、書き換え、コンテキストの追加、通知、テレメトリー）を実行し、呼び出し元の CLI が求める形式で返します。ルールは一度書くだけで、使うエージェントすべてに適用できます。

<p align="center"><img src="docs/readme/how-it-works.svg" width="900" alt="9 種類のコーディングエージェント CLI が hook イベントを 1 つの hook-observatory バイナリに送る。バイナリは CLI ごとのデータを解析し、共有ハンドラーを順番に、または動作ツリーで実行して、その CLI の形式で結果を返す。"></p>

## 処理できること

| | 例 | イベント |
|---|---|---|
| **ゲート** | 破壊的なシェルコマンド、秘密情報の漏えい、未検証のコミット、危険な skill ファイルをブロック | `PreToolUse`、`Stop`、`SubagentStop` |
| **書き換え** | シェルコマンドの書き換え、編集後のファイル整形 | `PreToolUse`、`PostToolUse` |
| **コンテキスト** | 関連する記憶、開始時の要約、引き継ぎメモを取得 | `UserPromptSubmit`、`SessionStart`、`SubagentStart` |
| **通知** | 作業の完了時や対応が必要なときに、音声とターミナルで通知 | `Stop`、`Notification` |
| **テレメトリー** | ハンドラーとディスパッチごとの所要時間、イベントのスプール | すべてのイベント |

ハンドラーはモジュールに分かれており、設定で有効・無効を切り替えられます。ほかのローカルサービスと通信する連携は、初期状態では無効です。

## 対応 CLI

2026-12-12 時点で、各 CLI のインストール済みバージョンとドキュメントを確認しました。

| CLI | 確認したバージョン | Hook の設定場所 | `--dialect` | 状態 |
|---|---|---|---|---|
| Claude Code | 2.1.345 | `~/.claude/settings.json`。`install.sh` が書き込みます | `claude`（既定） | ✅ 実機確認済み |
| Antigravity (`agy`) | 1.5.30 | `~/.gemini/config/hooks.json` | `agy` | ✅ 実機確認済み |
| Grok CLI | 1.0.62 | `~/.grok/hooks/*.json` | `grok` | ✅ 実機確認済み |
| GitHub Copilot CLI | 1.0.124 | `~/.copilot/settings.json` の `hooks`、または `~/.copilot/hooks/*.json` | `copilot` | ✅ 実機確認済み |
| Codex CLI | 0.177.1 | `~/.codex/hooks.json`。`features.hooks = true` を設定し、`/hooks` で hook を信頼済みにします | `codex` | 🧪 テスト済み |
| Qwen Code | 0.29.8 | `~/.qwen/settings.json` の `hooks` | `qwen` | 🧪 テスト済み |
| Hermes Agent | 1.0.2 | `~/.hermes/config.yaml` の `hooks:`。`~/.hermes/shell-hooks-allowlist.json` で許可します | `hermes` | 🧪 テスト済み |
| OpenCode | 1.19.6 | プラグイン用の仲介コード [`integrations/opencode/hook-observatory.js`](integrations/opencode/hook-observatory.js) | `opencode` | 🧪 テスト済み |
| Kimi Code | 0.36.1 | `~/.kimi-code/config.toml` の `[[hooks]]` | `kimi` | ⚠️ 一部対応 |
| Gemini CLI | 提供終了 | 既存のインストール向けに維持 | `gemini` | 🧪 テスト済み |
| Pi | 1.3.0 | プロセス内の TypeScript 拡張 | — | ❌ 非対応 |

✅ **実機確認済み**：hook を接続した実際の CLI に問題のあるシェルコマンドを送り、CLI が拒否することを確認しました。🧪 **テスト済み**：データの解析、ツール名の対応付け、ブロック時の終了コードはテストで確認していますが、実際の CLI では実行していません。⚠️ **一部対応**：データは解析できますが、その CLI のシェル呼び出しはまだシェルゲートに届きません。

## 特長

- **どの CLI も同じ扱い。** `--dialect` が変えるのは、データの読み方と結果の書き方だけです。CLI 固有のツール名は共通の名前に対応付けます（`run_terminal_command`、`terminal`、`run_command` はすべて `Bash` になります）。そのため、1 つのシェルゲートですべてのエージェントを扱えます。
- **CLI ごとの形式で返答。** 各 CLI が読める JSON と従う終了コードを返します。Codex、Grok、Hermes、Copilot、Qwen では、呼び出しをブロックすると終了コード 2 に加え、標準エラー出力に理由を出します。
- **CLI が許す場合は障害時に処理を続行。** panic や不正なデータを受けた場合は、エラーではなく空の結果を返します。ほとんどの CLI は続行します。ただし agy と Copilot は明示的な `allow` がない呼び出しを拒否するため、この 2 つではクラッシュすると呼び出しがブロックされます。
- **安全なものは並列実行。** イベントごとにツリーによるディスパッチを選べます。状態を共有しないハンドラーは同時に実行され、出力は順番に実行した場合とバイト単位で同じです。詳しくは[ディスパッチ](#ディスパッチ)を参照してください。
- **インタープリター不要。** 約 9 MB の Go バイナリ 1 つだけです。12 個のハンドラーを実行する `PreToolUse` の所要時間の中央値は 14 ms です。
- **新しい CLI を接続しやすい。** `HOOK_OBSERVATORY_CAPTURE_DIR` を設定すると、すべてのデータと応答をイベントごとに 1 ファイルへ記録します。

## インストール

### Homebrew

macOS と Linux に対応しています。

```sh
brew install operonlab/tap/hook-observatory
hook-observatory-setup   # copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`brew upgrade` のあとは `hook-observatory-setup` をもう一度実行してください。`hook-observatory-setup --uninstall` は追加した設定を削除します。

### ソースからビルド

Go 1.25+ と `jq` が必要です。

```sh
git clone https://github.com/operonlab/hook-observatory.git
cd hook-observatory
./install.sh   # build, copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`install.sh` はバイナリを `~/.claude/hooks/hook-observatory` に置き、11 のイベントの設定を `~/.claude/settings.json` に追加します。既存の hook は残ります。クローンしたディレクトリの中で実行してください。隣にあるソースからビルドするため、`curl` からパイプで実行しても動きません。`./install.sh --uninstall` は追加した設定を削除しますが、バイナリは自分で削除するまで残ります。

macOS では、`git pull` のあとに `make install` でバイナリを再ビルドしてその場で置き換えられます（ad-hoc 署名、スモークテスト、アトミックな置き換え）。`settings.json` には触れないので、最初は `./install.sh` を実行してください。

## 別の CLI に接続する

どの hook 設定も同じコマンドを実行します。CLI 独自のイベント名があっても、最初の引数には共通のイベント名を渡してください。

```sh
~/.claude/hooks/hook-observatory PreToolUse --dialect=grok
```

| CLI 側のイベント | 最初の引数 |
|---|---|
| `PreToolUse`、`preToolUse`（Copilot）、`pre_tool_call`（Hermes） | `PreToolUse` |
| `PostToolUse`、`postToolUse`、`post_tool_call` | `PostToolUse` |
| `UserPromptSubmit`、`userPromptSubmitted` | `UserPromptSubmit` |
| ターンごとの終了：`Stop`、`agentStop`（Copilot）、`post_llm_call`（Hermes） | `Stop` |
| `SessionStart`、`SessionEnd`、`on_session_end`（Hermes） | `SessionStart`、`SessionEnd` |

ターンごとの終了を `Stop` に接続しなければ、その CLI で `Stop` ハンドラーは実行されません。`--modules=a,b` は、実行対象を指定したハンドラーモジュールに絞ります。

## ディスパッチ

各イベントのハンドラーは 2 段階で実行されます。ゲートを先に実行し、時間制限は設けません。残りのハンドラーは合計 5 秒の時間枠を共有します。開始したハンドラーは必ず最後まで実行され、時間枠またはイベントの hook タイムアウトまでに開始できなかったものはスキップされ、報告されます。

| | 順次実行（既定） | ツリー実行（イベントごとに選択） |
|---|---|---|
| 順序 | 登録順に 1 つずつ実行 | `Parallel` のハンドラーは同時に実行し、残りはその横で順序を保って実行 |
| 出力 | — | 登録順に結合。スキップがなければ順次実行とバイト単位で同じ |
| 時間枠を使い切った場合 | 後続のハンドラーをスキップ | `Parallel` のハンドラーは開始済みなので最後まで実行 |
| 有効にする方法 | — | `dispatcher.tree_events: [UserPromptSubmit]` または `HOOK_OBS_TREE_EVENTS=UserPromptSubmit,PreToolUse` |

ハンドラーが `Parallel` とされるのは、同じイベントのほかのハンドラーとファイル、キー、プロセス全体の状態を共有しない場合だけです。`SubagentStop` をツリーモードにすると、完了ゲートはプロジェクトのチェック（ruff、lint、typecheck）も自動検出し、最大 3 つ同時に実行します。プロジェクトの `.verify.json` は、`"parallel": true` を設定しない限り順次実行されます。

ゲートは手順を忘れたエージェントへの注意であり、サンドボックスではありません。意図して回避しようとするプログラムは防げません。

## 設定

既定値（`config.example.yaml`）はバイナリに組み込まれています。上書き設定はルートディレクトリの `config.yaml` に書きます。ルートの既定は `~/.hook-observatory/` で、インストーラーが最初の 1 部をそこに置きます。

| 変数 | 役割 |
|---|---|
| `HOOK_OBSERVATORY_ROOT` | ルートディレクトリ。既定値は `~/.hook-observatory`。`~/workshop/stations/hook-observatory`（上流の monorepo）があればそちらを使います |
| `HOOK_DISPATCHER_ROOT` | 同じ設定の古い名前。現在も使えます |
| `HOOK_OBS_TREE_EVENTS` | ツリー実行するイベントをカンマ区切りで指定。`dispatcher.tree_events` を上書きします |
| `HOOK_OBSERVATORY_CAPTURE_DIR` | すべてのデータと応答を `<dir>/<event>.jsonl` に記録 |
| `CLAUDE_SESSION_NAMER` | `native` にすると、tmux 内で Claude Code 自身のセッション名と色を入力欄の枠に表示 |

設定の `handlers:` 以下にあるハンドラーモジュール：

| 区分 | モジュール | 既定値 |
|---|---|---|
| `core` | `safety`（シェル、秘密情報、skill、コミットのゲート）、`stopgate`（ターン終了とサブエージェント完了のゲート）、`rewrite`、`doc_swap` | 有効 |
| `workflow` | `briefing`、`distill`、`maintenance`、`sessionflow`、`plan_impl_notice`、`caption_ship` | 有効 |
| `workflow` | `pm_autopilot`（`gh` が必要）、`deckcast` | 無効 |
| `integrations` | `notify`、`telemetry`、`relay`、`sentinel_notify`、`external` | 無効。必要に応じて有効化 |

## イベント

ハンドラーは 11 のイベントに登録されています：`PreToolUse`、`PostToolUse`、`PermissionRequest`、`UserPromptSubmit`、`SessionStart`、`SessionEnd`、`Stop`、`SubagentStart`、`SubagentStop`、`PreCompact`、`Notification`。CLI が送るほかのイベントには、何もしない応答を返します。

ほとんどの CLI は各ターンの後に `Stop`、終了時に 1 回 `SessionEnd` を発火し、それぞれのハンドラーを実行します。ターンごとの `Stop` がない `agy`、`opencode`、`gemini` では、セッション終了時に `Stop` ハンドラー、その後 `SessionEnd` ハンドラーを実行します。

## パフォーマンス

Apple silicon Mac 上の 2026-12-10 から 12-12 までの `dispatch_timing` 行から測定しました。

| イベント | ハンドラー数 | 中央値 | 遅い方の 10% |
|---|---|---|---|
| `PreToolUse` | 12 | 14 ms | — |
| `UserPromptSubmit`（ツリー） | 9 | 32 ms | 1.9 s。HTTP で記憶を呼び出すハンドラー |

ディスパッチのたびに `dispatch_timing` 行（イベント、モード、実経過時間、ハンドラー時間、スキップ数）を `<spool>/handler-timings.jsonl` に書き込みます。

## 既知の制限

- **Kimi**：独自のツール名への対応付けがまだないため、Kimi のシェル呼び出しはシェルゲートに届きません。
- **Codex**：`apply_patch` はパッチを `command` に入れるため、ファイル編集ゲートは Codex のパッチを対象にできません。
- **Hermes**：V4A 形式の `patch` 呼び出しにはパスがないため、ファイル編集ゲートから見えません。
- **書き換え**は `codex`、`kimi`、`hermes` には適用されません。変更された入力に対してそれぞれ別の形式が必要で、Claude 用の形式だけが実装されています。
- **Grok** と **Copilot** は `~/.claude/settings.json` から Claude Code の hook も読み込みます。両方に接続すると、1 セッションでハンドラーが 2 回動くことがあります。
- **Copilot**：hook がブロックしないすべての呼び出しに、明示的な `allow` を返します。対話セッションでは Copilot 自身の確認画面が省かれる可能性がありますが、未検証です。
- **OpenCode** は `tool.execute.before` から例外を投げてブロックしますが、ドキュメントには記載されていません。1.19 では未検証です。
- **Pi** には、OpenCode の仲介コードと同様にバイナリを呼び出す TypeScript 拡張が必要です。
- **Windows** 向けのビルドはありません。

## トラブルシューティング

| 問題 | 確認すること |
|---|---|
| hook が一度も動かない | `HOOK_OBSERVATORY_CAPTURE_DIR=/tmp/hookcap` を設定して CLI を実行してください。そのイベントのファイルがなければ、CLI は hook を呼んでいません。上の表でその CLI の設定パスとイベント名を確認してください。 |
| ゲートがブロックしなかった | 記録された `tool_name` を確認してください。その `--dialect` で共通の名前（シェルなら `Bash`）に対応付けられる必要があります。 |
| "N handlers timed out" | 5 秒の時間枠を使い切りました。`<spool>/handler-timings.jsonl` で時間のかかるハンドラーを確認してください。 |
| 別の設定が使われる | `HOOK_OBSERVATORY_ROOT` によって `config.yaml` の読み込み元が決まります。 |

## 開発

```sh
make vet
gofmt -l internal/ cmd/
make test
go test -race ./internal/core/...
```

<details>
<summary>プロジェクトの構成</summary>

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

このプロジェクトは上流の Workshop monorepo の `stations/hook-observatory/` で管理し、`git subtree split` でここに公開して fast-forward でプッシュしています。プルリクエストを歓迎します。変更はまず上流に適用されます。

## ライセンス

[MIT](LICENSE)。
