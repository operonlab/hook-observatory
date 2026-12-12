# hook-observatory — agy completion-TTS watcher

## Why this exists

agy (Antigravity CLI) fires its Stop-type hooks **fire-and-forget**, but as of
agy 1.0.8 it never actually spawns the configured hook binary for them — it logs
`..._Stop_0_0": executing command` and the exec never happens. (Verified
2026-06-14 with a dual-channel stderr+file probe: agy's *synchronous*
`PreToolUse` hooks DO spawn the binary; only the fire-and-forget `Stop`/`Subagent`
hooks don't. So it's an agy bug in its fire-and-forget exec path, not something
hook-observatory can fix from the hook side.)

Effect: completion TTS ("少爺，任務完成了") never plays when an agy turn ends,
even though it works for Claude Code.

## Workaround: log-watcher daemon

`hook-observatory --agy-log-watcher` is a long-lived daemon that tails agy's own
CLI log (`~/.gemini/antigravity-cli/log/cli-*.log`, newest) and fires the same
`EnqueueTTS` path when it sees the turn-end marker agy writes. It bypasses the
broken hook entirely.

### Dependency — keep the Stop hook configured

The marker only appears because the Stop hook is **registered** in
`~/.gemini/config/hooks.json` (and `~/.gemini/antigravity-cli/hooks.json`):
agy logs the "executing command" attempt even though the spawn never lands. If
you remove the `hook-observatory Stop --dialect=agy` entry, agy stops logging the
marker and the watcher goes silent. Leave the entry in place — when agy
eventually fixes its fire-and-forget exec, the hook will start working and the
watcher becomes redundant (harmless: debounce + the hook's own detach path mean
no double-fire in practice; remove the daemon then if desired).

## Install

```bash
cp deploy/com.joneshong.hookobs-agy-watcher.plist ~/Library/LaunchAgents/
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.joneshong.hookobs-agy-watcher.plist
launchctl kickstart -k gui/$(id -u)/com.joneshong.hookobs-agy-watcher
```

After `make install` swaps the binary, refresh the running daemon:

```bash
launchctl kickstart -k gui/$(id -u)/com.joneshong.hookobs-agy-watcher
```

## Verify

```bash
launchctl print gui/$(id -u)/com.joneshong.hookobs-agy-watcher | grep -E 'state|pid'
cat /tmp/hookobs-agy-watcher.pid
```

Then ask agy a question; on turn-end you should hear "少爺，任務完成了".

---

# Claude Voice — resident TTS player

`voice-player/` builds `/Applications/Claude Voice.app`, a long-lived player the
voicenotify handler sends each TTS file to over `/tmp/claude-voice-player.sock`.

## Why this exists

SoundSource (ARK) taps a process ~0.5s after it starts audio IO, and only if
SoundSource has a setting for that app. A fresh `afplay` per notification leaked
its opening at the raw device level every time. A resident app that SoundSource
knows is tapped *before* its IO starts (measured: muter ~190ms ahead of IO,
including the first play after a restart), and gets its own volume/mute row.

It must be an AppKit app (LaunchServices-registered): a bare AVFoundation
process is never listed or tapped by SoundSource.

## Install

```bash
voice-player/build.sh --install   # build, stage-swap into /Applications, (re)start launchd
```

One-time: add `/Applications/Claude Voice.app` in SoundSource (Add Application)
and touch its volume, so SoundSource stores a setting for it. Without that it is
not tapped at all and plays at the device's raw level.

If the socket is unreachable, voicenotify falls back to afplay with 0.8s of
lead-in silence and logs `fallback_afplay` (debug log `/tmp/voice-notify.log`).
