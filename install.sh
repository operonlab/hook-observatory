#!/usr/bin/env bash
# hook-observatory installer
#
# Registers the Go binary as Claude Code's hook executor by writing one entry
# per hook event (see EVENTS below) into ~/.claude/settings.json.
#
# The settings.json merge is idempotent and non-destructive: it only ever
# touches hook-observatory's OWN entries (matched by HOOK_MARKER, current +
# legacy paths) and leaves the user's hand-added hooks alone. Re-running with no
# changes is a byte-identical no-op (mtime untouched).
#
# Usage:
#   ./install.sh                       Build (if needed), deploy binary to
#                                      ~/.claude/hooks/, merge settings.json
#   ./install.sh --uninstall           Remove hook-observatory's entries from
#                                      settings.json (user hooks preserved; the
#                                      binary file is left in place — `rm` it
#                                      manually if you want)
#   ./install.sh --dry-run             Print what would change, touch nothing
#   ./install.sh --binary <path>       Use an existing binary instead of
#                                      building (for Homebrew formulae /
#                                      pre-built releases)
#
# Requires: bash 4+, jq. Build path additionally needs go and git.

set -euo pipefail

# ---------------------------------------------------------------------------
# Paths
# ---------------------------------------------------------------------------

OBSERVATORY_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLAUDE_DIR="${HOME}/.claude"
HOOKS_DIR="${CLAUDE_DIR}/hooks"
SETTINGS_JSON="${CLAUDE_DIR}/settings.json"
OBSERVATORY_TARGET="${HOOKS_DIR}/hook-observatory"
CONFIG_EXAMPLE="${OBSERVATORY_ROOT}/config.example.yaml"
# Where the binary reads config.yaml from; same order as ObservatoryRoot in internal/core/config.go.
config_root() {
  local monorepo="${HOME}/workshop/stations/hook-observatory"
  if [[ -n "${HOOK_OBSERVATORY_ROOT:-}" ]]; then echo "${HOOK_OBSERVATORY_ROOT/#\~/$HOME}"
  elif [[ -n "${HOOK_DISPATCHER_ROOT:-}" ]]; then echo "${HOOK_DISPATCHER_ROOT/#\~/$HOME}"
  elif [[ -d "$monorepo" ]]; then echo "$monorepo"
  else echo "${HOME}/.hook-observatory"
  fi
}
CONFIG_USER="$(config_root)/config.yaml"

# ---------------------------------------------------------------------------
# Hook events and their default timeouts (seconds). Using parallel arrays +
# case lookup instead of associative arrays so this works on macOS's stock
# bash 3.2. Runtime can override via config.yaml `hook_timeouts:` block —
# this script only seeds the initial settings.json.
# ---------------------------------------------------------------------------

EVENTS=(
  PreToolUse PermissionRequest PostToolUse Stop Notification
  SessionStart SessionEnd SubagentStart SubagentStop
  UserPromptSubmit PreCompact
)

timeout_for() {
  case "$1" in
    PreToolUse)        echo 20  ;;
    PermissionRequest) echo 20  ;;
    PostToolUse)       echo 35  ;;
    Stop)              echo 20  ;;
    Notification)      echo 20  ;;
    SessionStart)      echo 35  ;;
    SessionEnd)        echo 20  ;;
    SubagentStart)     echo 10  ;;
    SubagentStop)      echo 120 ;;
    UserPromptSubmit)  echo 20  ;;
    PreCompact)        echo 10  ;;
    *) echo 20 ;;
  esac
}

# ---------------------------------------------------------------------------
# hook-observatory ownership markers + settings.json transforms.
#
# HOOK_MARKER matches the command strings that belong to hook-observatory — the
# current binary basename plus the legacy Python predecessor (dispatcher.py). It
# is path-independent, so entries left behind by a MOVED binary are still
# recognized and cleaned. Both merge and remove key on this marker so the
# installer only ever touches ITS OWN entries and never a user's hand-added hooks.
# ---------------------------------------------------------------------------

HOOK_MARKER='hook-observatory|dispatcher\.py'

# MERGE_JQ (args: $h = fresh hooks object, $marker): non-destructively fold our
# fresh entries into existing settings. Per event, drop our stale groups (marker
# match), KEEP the user's own groups verbatim, then append our fresh group.
# Events we no longer manage keep their user groups (dropped only when empty).
# Deterministic + idempotent: re-running yields byte-identical output.
MERGE_JQ='
  ((.hooks // {})) as $cur
  | (($cur | keys_unsorted) + ($h | keys_unsorted)) as $allk
  | (reduce $allk[] as $k ([]; if (index($k) == null) then . + [$k] else . end)) as $events
  | .hooks = (
      reduce $events[] as $e ({};
        ($cur[$e] // [] | map(select((.hooks // []) | any((.command // "") | test($marker)) | not))) as $kept
        | if ($h[$e] != null)
          then . + { ($e): ($kept + $h[$e]) }
          else (if ($kept | length) > 0 then . + { ($e): $kept } else . end)
          end
      )
    )
'

# REMOVE_JQ (arg: $marker): strip only our entries, preserve every user group,
# drop events that become empty. Idempotent.
REMOVE_JQ='
  .hooks = (
    (.hooks // {}) | to_entries
    | map(.value |= map(select((.hooks // []) | any((.command // "") | test($marker)) | not)))
    | map(select((.value | length) > 0))
    | from_entries
  )
'

# ---------------------------------------------------------------------------
# Args
# ---------------------------------------------------------------------------

mode="install"
dry_run=0
binary_override=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --uninstall) mode="uninstall"; shift ;;
    --dry-run)   dry_run=1; shift ;;
    --binary)    binary_override="$2"; shift 2 ;;
    --help|-h)
      sed -n '2,/^$/p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

log() { printf '%s\n' "$*" >&2; }
err() { printf 'ERROR: %s\n' "$*" >&2; }
maybe() {
  if [[ "$dry_run" -eq 1 ]]; then
    log "  (dry-run) $*"
  else
    eval "$@"
  fi
}

require_jq() {
  command -v jq >/dev/null 2>&1 || {
    err "jq is required (install: brew install jq)"
    exit 1
  }
}

# ---------------------------------------------------------------------------
# Build / locate binary
# ---------------------------------------------------------------------------

resolve_binary() {
  if [[ -n "$binary_override" ]]; then
    [[ -x "$binary_override" ]] || { err "binary not executable: $binary_override"; exit 1; }
    echo "$binary_override"
    return
  fi

  local local_bin="${OBSERVATORY_ROOT}/bin/hook-observatory"
  if [[ -x "$local_bin" ]]; then
    echo "$local_bin"
    return
  fi

  # Need to build
  command -v go >/dev/null 2>&1 || {
    err "Go binary missing and 'go' not in PATH. Run 'make build' or pass --binary."
    exit 1
  }
  log "Building hook-observatory..."
  if [[ "$dry_run" -eq 0 ]]; then
    (cd "$OBSERVATORY_ROOT" && make build >/dev/null)
  fi
  echo "$local_bin"
}

# ---------------------------------------------------------------------------
# settings.json manipulation
# ---------------------------------------------------------------------------

build_hooks_json() {
  # Emit a JSON object: { "<event>": [ { matcher, hooks: [{type, command, timeout}] } ] }
  local target="$1"
  local out="{"
  local first=1
  local evt timeout
  for evt in "${EVENTS[@]}"; do
    timeout=$(timeout_for "$evt")
    [[ "$first" -eq 1 ]] || out+=","
    first=0
    out+=$(printf '"%s":[{"matcher":"","hooks":[{"type":"command","command":"%s %s","timeout":%s}]}]' \
      "$evt" "$target" "$evt" "$timeout")
  done
  out+="}"
  echo "$out"
}

# atomic_write_if_changed <new-json-string> <label>
#   Writes new content only when it differs from the current file (byte-identical
#   no-op otherwise: mtime is left untouched, avoiding churn + a write race with
#   Claude Code rewriting the same file). temp-file + rename keeps the swap atomic.
atomic_write_if_changed() {
  local new="$1" label="$2" cur
  cur=$(jq '.' "$SETTINGS_JSON")
  if [[ "$new" == "$cur" ]]; then
    log "  $SETTINGS_JSON already current ($label — byte-identical no-op, mtime untouched)"
    return
  fi
  log "  $label"
  if [[ "$dry_run" -eq 0 ]]; then
    local tmp="${SETTINGS_JSON}.tmp.$$"
    printf '%s\n' "$new" > "$tmp"
    mv "$tmp" "$SETTINGS_JSON"
  fi
}

write_settings() {
  local target="$1"
  local hooks_json
  hooks_json=$(build_hooks_json "$target")

  mkdir -p "$(dirname "$SETTINGS_JSON")"
  if [[ ! -f "$SETTINGS_JSON" ]]; then
    log "  creating new $SETTINGS_JSON"
    if [[ "$dry_run" -eq 0 ]]; then
      jq -n --argjson h "$hooks_json" '{hooks: $h}' > "$SETTINGS_JSON"
    fi
    return
  fi

  # Idempotent, non-destructive merge: refresh OUR entries, preserve user hooks.
  local new
  if ! new=$(jq --argjson h "$hooks_json" --arg marker "$HOOK_MARKER" "$MERGE_JQ" "$SETTINGS_JSON"); then
    err "jq failed to compute merged settings.json — leaving $SETTINGS_JSON untouched"
    return 1
  fi
  atomic_write_if_changed "$new" "merged hook-observatory entries (user hooks preserved)"
}

remove_settings_hooks() {
  [[ -f "$SETTINGS_JSON" ]] || { log "  no $SETTINGS_JSON, nothing to remove"; return; }
  # Remove only OUR entries (current + legacy markers); user hooks stay.
  local new
  if ! new=$(jq --arg marker "$HOOK_MARKER" "$REMOVE_JQ" "$SETTINGS_JSON"); then
    err "jq failed to compute settings.json without hook-observatory entries — leaving $SETTINGS_JSON untouched"
    return 1
  fi
  atomic_write_if_changed "$new" "removed hook-observatory entries (user hooks preserved)"
}

# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

require_jq

if [[ "$mode" == "uninstall" ]]; then
  log "hook-observatory uninstaller"
  log "============================"
  remove_settings_hooks
  log ""
  log "Done. The binary at $OBSERVATORY_TARGET is left in place — remove it"
  log "manually if you no longer need it. Restart Claude Code to apply."
  exit 0
fi

log "hook-observatory installer"
log "=========================="

# 1. Resolve binary (build if needed, or use --binary)
log ""
log "[1/3] Locating binary..."
binary=$(resolve_binary)
log "  source: $binary"

# 2. Deploy binary
log ""
log "[2/3] Deploying → $OBSERVATORY_TARGET"
maybe "mkdir -p '$HOOKS_DIR'"
maybe "cp '$binary' '$OBSERVATORY_TARGET'"
maybe "chmod +x '$OBSERVATORY_TARGET'"
log "  installed"

# 3. Register hook events in settings.json (idempotent, non-destructive merge)
log ""
log "[3/3] Registering hooks → $SETTINGS_JSON"
write_settings "$OBSERVATORY_TARGET"

# 4. Optionally seed config.yaml from example
if [[ ! -f "$CONFIG_USER" ]]; then
  log ""
  log "[bonus] Seeding $CONFIG_USER from config.example.yaml"
  if [[ -f "$CONFIG_EXAMPLE" ]]; then
    maybe "mkdir -p '$(dirname "$CONFIG_USER")'"
    maybe "cp '$CONFIG_EXAMPLE' '$CONFIG_USER'"
    log "  created (edit to customize)"
  else
    log "  config.example.yaml missing, skipping"
  fi
fi

log ""
log "=========================="
log "Installation complete!"
log ""
log "Next steps:"
log "  1. Restart Claude Code to pick up the new hook entries"
log "  2. Edit $CONFIG_USER to enable/disable handlers"
log ""
log "To uninstall:  $0 --uninstall"
