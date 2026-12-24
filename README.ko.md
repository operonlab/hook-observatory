<!-- doctype: contract -->
<h1 align="center">hook-observatory</h1>

<p align="center"><b>모든 코딩 에이전트 CLI에서 쓰는 하나의 hook 바이너리.</b></p>

<p align="center"><a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue"></a> <img alt="Go 1.25 or later" src="https://img.shields.io/badge/Go-1.25%2B-00add8"> <img alt="macOS and Linux" src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux-black"> <a href="https://github.com/operonlab/hook-observatory/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/operonlab/hook-observatory"></a></p>

<p align="center"><a href="README.md">English</a> · <a href="README.zh-TW.md">繁體中文</a> · <a href="README.ja.md">日本語</a> · 한국어</p>

Claude Code, Codex, Antigravity, Grok, Copilot 등의 모든 hook을 같은 바이너리에 연결하세요. 이 바이너리는 표준 입력에서 이벤트를 읽고 해당하는 핸들러(안전 검사, 명령 변경, 문맥 추가, 알림, 텔레메트리)를 실행한 뒤, 호출한 CLI가 기대하는 형식으로 결과를 돌려줍니다. 규칙을 한 번만 작성하면 사용하는 모든 에이전트에 적용할 수 있습니다.

<p align="center"><img src="docs/readme/how-it-works.svg" width="900" alt="9가지 코딩 에이전트 CLI가 hook 이벤트를 하나의 hook-observatory 바이너리로 보냅니다. 바이너리는 CLI별 데이터를 분석하고 공통 핸들러를 순서대로 또는 동작 트리로 실행한 뒤, 해당 CLI의 형식으로 결과를 반환합니다."></p>

## 처리하는 작업

| | 예시 | 이벤트 |
|---|---|---|
| **차단 검사** | 위험한 셸 명령, 비밀 정보 유출, 검증되지 않은 커밋, 위험한 skill 파일 차단 | `PreToolUse`, `Stop`, `SubagentStop` |
| **명령 변경** | 셸 명령 변경, 편집 후 파일 형식 정리 | `PreToolUse`, `PostToolUse` |
| **문맥** | 관련 기억, 시작 안내, 인계 메모 불러오기 | `UserPromptSubmit`, `SessionStart`, `SubagentStart` |
| **알림** | 작업이 끝나거나 사용자의 조치가 필요할 때 음성과 터미널로 알림 | `Stop`, `Notification` |
| **텔레메트리** | 핸들러와 디스패치별 소요 시간, 이벤트 스풀 기록 | 모든 이벤트 |

핸들러는 모듈로 나뉘며 설정에서 켜고 끌 수 있습니다. 다른 로컬 서비스와 통신하는 연동 기능은 기본적으로 꺼져 있습니다.

## 지원하는 CLI

2026-12-12에 각 CLI의 설치된 버전과 문서를 확인했습니다.

| CLI | 확인한 버전 | Hook 설정 위치 | `--dialect` | 상태 |
|---|---|---|---|---|
| Claude Code | 2.1.345 | `~/.claude/settings.json`, `install.sh`가 작성 | `claude`(기본값) | ✅ 실제 CLI 확인 |
| Antigravity (`agy`) | 1.5.30 | `~/.gemini/config/hooks.json` | `agy` | ✅ 실제 CLI 확인 |
| Grok CLI | 1.0.62 | `~/.grok/hooks/*.json` | `grok` | ✅ 실제 CLI 확인 |
| GitHub Copilot CLI | 1.0.124 | `~/.copilot/settings.json`의 `hooks` 또는 `~/.copilot/hooks/*.json` | `copilot` | ✅ 실제 CLI 확인 |
| Codex CLI | 0.177.1 | `~/.codex/hooks.json`, `features.hooks = true`를 설정하고 `/hooks`에서 hook을 신뢰하도록 승인 | `codex` | 🧪 테스트 확인 |
| Qwen Code | 0.29.8 | `~/.qwen/settings.json`의 `hooks` | `qwen` | 🧪 테스트 확인 |
| Hermes Agent | 1.0.2 | `~/.hermes/config.yaml`의 `hooks:`, `~/.hermes/shell-hooks-allowlist.json`에서 승인 | `hermes` | 🧪 테스트 확인 |
| OpenCode | 1.19.6 | 플러그인 연결 코드 [`integrations/opencode/hook-observatory.js`](integrations/opencode/hook-observatory.js) | `opencode` | 🧪 테스트 확인 |
| Kimi Code | 0.36.1 | `~/.kimi-code/config.toml`의 `[[hooks]]` | `kimi` | ⚠️ 일부 지원 |
| Gemini CLI | 지원 종료 | 기존 설치를 위해 유지 | `gemini` | 🧪 테스트 확인 |
| Pi | 1.3.0 | 프로세스 내 TypeScript 확장 | — | ❌ 지원하지 않음 |

✅ **실제 CLI 확인**: hook을 연결한 실제 CLI에 문제가 있는 셸 명령을 보내고 CLI가 거부하는지 확인했습니다. 🧪 **테스트 확인**: 데이터 분석, 도구 이름 매핑, 차단 종료 코드는 테스트로 확인했지만 실제 CLI를 통해 실행하지는 않았습니다. ⚠️ **일부 지원**: 데이터는 분석하지만, 해당 CLI의 셸 호출은 아직 셸 차단 검사에 도달하지 않습니다.

## 특징

- **모든 CLI를 같은 방식으로 다룹니다.** `--dialect`는 데이터를 읽고 결과를 쓰는 방식만 바꿉니다. CLI별 도구 이름은 공통 이름으로 매핑됩니다(`run_terminal_command`, `terminal`, `run_command`는 모두 `Bash`가 됩니다). 따라서 하나의 셸 차단 검사로 모든 에이전트를 다룰 수 있습니다.
- **CLI에 맞는 형식으로 응답합니다.** 각 CLI가 읽을 수 있는 JSON과 따르는 종료 코드를 돌려줍니다. Codex, Grok, Hermes, Copilot, Qwen은 호출이 차단되면 종료 코드 2와 함께 표준 오류 출력에서 이유를 확인할 수 있습니다.
- **CLI가 허용하면 오류 시 계속 진행합니다.** panic이 발생하거나 데이터 형식이 잘못되면 오류 대신 빈 결과를 돌려줍니다. 대부분의 CLI는 계속 진행합니다. 다만 agy와 Copilot은 명시적인 `allow`가 없는 호출을 거부하므로, 이 둘에서는 충돌이 호출 차단으로 이어집니다.
- **안전한 경우 병렬로 실행합니다.** 이벤트별로 트리 디스패치를 선택할 수 있습니다. 상태를 공유하지 않는 핸들러는 동시에 실행되며, 출력은 순차 실행과 바이트 단위까지 같습니다. 자세한 내용은 [디스패치](#디스패치)를 참고하세요.
- **인터프리터가 필요 없습니다.** 약 9 MB인 Go 바이너리 하나만 사용합니다. 핸들러 12개를 실행하는 `PreToolUse`의 소요 시간 중앙값은 14 ms입니다.
- **새 CLI를 연결하기 쉽습니다.** `HOOK_OBSERVATORY_CAPTURE_DIR`를 설정하면 모든 데이터와 응답이 이벤트마다 파일 하나에 기록됩니다.

## 설치

### Homebrew

macOS와 Linux를 지원합니다.

```sh
brew install operonlab/tap/hook-observatory
hook-observatory-setup   # copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`brew upgrade` 후에는 `hook-observatory-setup`을 다시 실행하세요. `hook-observatory-setup --uninstall`은 추가한 항목을 제거합니다.

### 소스에서 빌드

Go 1.25+와 `jq`가 필요합니다.

```sh
git clone https://github.com/operonlab/hook-observatory.git
cd hook-observatory
./install.sh   # build, copy to ~/.claude/hooks/, register the hooks in ~/.claude/settings.json
```

`install.sh`는 바이너리를 `~/.claude/hooks/hook-observatory`에 두고, 기존 hook을 유지하면서 11개 이벤트의 항목을 `~/.claude/settings.json`에 병합합니다. 복제한 디렉터리 안에서 실행하세요. 옆에 있는 소스로 빌드하기 때문에 `curl`에서 파이프로 실행하면 동작하지 않습니다. `./install.sh --uninstall`은 추가한 항목을 제거합니다. 바이너리는 직접 삭제할 때까지 남습니다.

macOS에서는 `git pull` 후 `make install`로 바이너리를 다시 빌드해 그 자리에서 교체할 수 있습니다(ad-hoc 서명, 스모크 테스트, 원자적 교체). `settings.json`은 건드리지 않으므로 처음에는 `./install.sh`를 먼저 실행하세요.

## 다른 CLI 연결

모든 hook 항목은 같은 명령을 실행합니다. CLI에서 이벤트를 다른 이름으로 부르더라도 첫 번째 인수로 공통 이벤트 이름을 전달하세요.

```sh
~/.claude/hooks/hook-observatory PreToolUse --dialect=grok
```

| CLI의 이벤트 | 첫 번째 인수 |
|---|---|
| `PreToolUse`, `preToolUse`(Copilot), `pre_tool_call`(Hermes) | `PreToolUse` |
| `PostToolUse`, `postToolUse`, `post_tool_call` | `PostToolUse` |
| `UserPromptSubmit`, `userPromptSubmitted` | `UserPromptSubmit` |
| 각 턴 종료: `Stop`, `agentStop`(Copilot), `post_llm_call`(Hermes) | `Stop` |
| `SessionStart`, `SessionEnd`, `on_session_end`(Hermes) | `SessionStart`, `SessionEnd` |

각 턴의 종료를 `Stop`에 연결하지 않으면 해당 CLI에서 `Stop` 핸들러가 실행되지 않습니다. `--modules=a,b`는 실행 대상을 지정한 핸들러 모듈로 제한합니다.

## 디스패치

각 이벤트의 핸들러는 두 단계로 실행됩니다. 차단 검사가 먼저 실행되며 시간 제한이 없습니다. 나머지는 5초의 시간 예산을 공유합니다. 이미 시작한 핸들러는 끝까지 실행되고, 예산이나 이벤트의 hook 시간 제한이 끝날 때까지 시작하지 못한 핸들러는 건너뛰고 보고합니다.

| | 순차 실행(기본값) | 트리 실행(이벤트별 선택) |
|---|---|---|
| 순서 | 등록된 순서대로 하나씩 실행 | `Parallel`로 표시된 핸들러는 동시에 실행하고, 나머지는 옆에서 순서를 유지하며 실행 |
| 출력 | — | 등록 순서대로 병합. 건너뛴 핸들러가 없다면 순차 실행과 바이트 단위까지 같음 |
| 예산이 소진되면 | 뒤의 핸들러를 건너뜀 | `Parallel` 핸들러는 이미 시작했으므로 계속 실행 |
| 켜는 방법 | — | `dispatcher.tree_events: [UserPromptSubmit]` 또는 `HOOK_OBS_TREE_EVENTS=UserPromptSubmit,PreToolUse` |

핸들러가 `Parallel`로 표시되는 것은 같은 이벤트의 다른 핸들러와 파일, 키, 프로세스 전체 상태를 공유하지 않을 때뿐입니다. `SubagentStop`을 트리 모드로 실행하면 완료 검사에서도 프로젝트의 검사(ruff, lint, typecheck)를 자동으로 찾아 최대 세 개를 동시에 실행합니다. 프로젝트의 `.verify.json`은 `"parallel": true`를 설정하지 않으면 순차적으로 실행합니다.

이 차단 검사는 단계를 빠뜨린 에이전트에게 알려 주는 장치이지 샌드박스가 아닙니다. 작정하고 피하려는 프로그램은 막지 못합니다.

## 설정

기본값(`config.example.yaml`)은 바이너리에 들어 있습니다. 사용자 설정은 루트 디렉터리의 `config.yaml`에 씁니다. 루트의 기본값은 `~/.hook-observatory/`이며, 설치 프로그램이 첫 사본을 그곳에 둡니다.

| 변수 | 용도 |
|---|---|
| `HOOK_OBSERVATORY_ROOT` | 루트 디렉터리. 기본값은 `~/.hook-observatory`이며, `~/workshop/stations/hook-observatory`(상위 monorepo)가 있으면 그곳을 사용합니다 |
| `HOOK_DISPATCHER_ROOT` | 같은 설정의 이전 이름이며 여전히 사용할 수 있음 |
| `HOOK_OBS_TREE_EVENTS` | 트리로 실행할 이벤트를 쉼표로 구분해 지정. `dispatcher.tree_events`를 덮어씀 |
| `HOOK_OBSERVATORY_CAPTURE_DIR` | 모든 데이터와 응답을 `<dir>/<event>.jsonl`에 기록 |
| `CLAUDE_SESSION_NAMER` | `native`로 설정하면 tmux에서 Claude Code가 붙인 세션 제목과 색상을 입력란 테두리에 표시 |

설정의 `handlers:` 아래에 있는 핸들러 모듈:

| 계층 | 모듈 | 기본값 |
|---|---|---|
| `core` | `safety`(셸, 비밀 정보, skill, 커밋 차단 검사), `stopgate`(턴 종료와 하위 에이전트 완료 검사), `rewrite`, `doc_swap` | 켜짐 |
| `workflow` | `briefing`, `distill`, `maintenance`, `sessionflow`, `plan_impl_notice`, `caption_ship` | 켜짐 |
| `workflow` | `pm_autopilot`(`gh` 필요), `deckcast` | 꺼짐 |
| `integrations` | `notify`, `telemetry`, `relay`, `sentinel_notify`, `external` | 꺼짐. 필요하면 켤 수 있음 |

## 이벤트

핸들러는 11개 이벤트에 등록됩니다: `PreToolUse`, `PostToolUse`, `PermissionRequest`, `UserPromptSubmit`, `SessionStart`, `SessionEnd`, `Stop`, `SubagentStart`, `SubagentStop`, `PreCompact`, `Notification`. CLI가 보내는 다른 이벤트에는 아무 작업도 하지 않는 응답을 돌려줍니다.

대부분의 CLI는 각 턴 뒤에 `Stop`을, 종료할 때 `SessionEnd`를 한 번 발생시키며 각각의 핸들러를 실행합니다. 턴마다 발생하는 `Stop`이 없는 `agy`, `opencode`, `gemini`에서는 세션 종료 시 `Stop` 핸들러를 먼저 실행한 뒤 `SessionEnd` 핸들러를 실행합니다.

## 성능

Apple silicon Mac에서 2026-12-10부터 12-12까지 기록된 `dispatch_timing` 행을 바탕으로 측정했습니다.

| 이벤트 | 핸들러 수 | 중앙값 | 느린 쪽 10% |
|---|---|---|---|
| `PreToolUse` | 12 | 14 ms | — |
| `UserPromptSubmit`(트리) | 9 | 32 ms | 1.9 s, HTTP로 기억을 불러오는 핸들러 |

디스패치할 때마다 `dispatch_timing` 행(이벤트, 모드, 경과 시간, 핸들러 시간, 건너뛴 수)을 `<spool>/handler-timings.jsonl`에 기록합니다.

## 알려진 제한 사항

- **Kimi**: 자체 도구 이름이 아직 매핑되지 않아 Kimi의 셸 호출이 셸 차단 검사에 도달하지 않습니다.
- **Codex**: `apply_patch`는 패치를 `command`에 담으므로 파일 편집 검사가 Codex 패치를 다루지 못합니다.
- **Hermes**: V4A 형식의 `patch` 호출에는 경로가 없어 파일 편집 검사에서 볼 수 없습니다.
- **명령 변경**은 `codex`, `kimi`, `hermes`에 적용되지 않습니다. 변경된 입력을 담는 형식이 CLI마다 다르고 Claude용 형식만 구현되어 있습니다.
- **Grok**과 **Copilot**도 `~/.claude/settings.json`에서 Claude Code의 hook을 불러옵니다. 둘 다 연결하면 한 세션에서 핸들러가 두 번 실행될 수 있습니다.
- **Copilot**: hook이 차단하지 않는 모든 호출에 명시적인 `allow`를 반환합니다. 대화형 세션에서 Copilot 자체 확인 창을 건너뛸 수 있지만 아직 검증하지 않았습니다.
- **OpenCode**는 `tool.execute.before`에서 예외를 던져 차단합니다. 문서에는 이 방식이 설명되어 있지 않으며 1.19에서 검증하지 않았습니다.
- **Pi**에는 OpenCode 연결 코드처럼 바이너리를 호출하는 TypeScript 확장이 필요합니다.
- **Windows**용 빌드는 없습니다.

## 문제 해결

| 문제 | 확인할 것 |
|---|---|
| hook이 전혀 실행되지 않음 | `HOOK_OBSERVATORY_CAPTURE_DIR=/tmp/hookcap`을 설정하고 CLI를 실행하세요. 해당 이벤트의 파일이 없다면 CLI가 hook을 호출하지 않은 것입니다. 위 표에서 해당 CLI의 설정 경로와 이벤트 이름을 확인하세요. |
| 차단 검사가 호출을 막지 못함 | 기록된 `tool_name`을 확인하세요. 해당 `--dialect`에서 공통 이름(셸은 `Bash`)으로 매핑되어야 합니다. |
| "N handlers timed out" | 5초 예산이 소진되었습니다. `<spool>/handler-timings.jsonl`에서 느린 핸들러를 확인하세요. |
| 잘못된 설정을 사용함 | `HOOK_OBSERVATORY_ROOT`가 `config.yaml`을 읽는 위치를 결정합니다. |

## 개발

```sh
make vet
gofmt -l internal/ cmd/
make test
go test -race ./internal/core/...
```

<details>
<summary>프로젝트 구성</summary>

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

이 프로젝트는 상위 Workshop monorepo의 `stations/hook-observatory/`에서 관리하고, `git subtree split`으로 이곳에 게시해 fast-forward로 푸시합니다. Pull request를 환영하며 변경 사항은 먼저 상위 저장소에 적용됩니다.

## 라이선스

[MIT](LICENSE).
