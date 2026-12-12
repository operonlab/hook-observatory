#!/bin/bash
# Build "Claude Voice.app" and, with --install, stage-swap it into
# /Applications and restart the launchd agent.
set -u
cd "$(dirname "$0")"

APP="build/Claude Voice.app"
DEST="/Applications/Claude Voice.app"
LABEL="com.joneshong.claude-voice"

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS"
cp Info.plist "$APP/Contents/Info.plist"
swiftc -O -o "$APP/Contents/MacOS/claude-voice" main.swift -framework AVFoundation -framework AppKit || { echo "BUILD FAILED"; exit 1; }
codesign --force --sign - "$APP" || { echo "CODESIGN FAILED"; exit 1; }
"$APP/Contents/MacOS/claude-voice" --version >/dev/null || { echo "SMOKE FAILED"; exit 1; }
echo "Built: $(pwd)/$APP"

[ "${1:-}" = "--install" ] || exit 0

rm -rf "$DEST.new"
cp -R "$APP" "$DEST.new"
codesign --force --sign - "$DEST.new" || { echo "CODESIGN FAILED (staged)"; exit 1; }
"$DEST.new/Contents/MacOS/claude-voice" --version >/dev/null || { echo "SMOKE FAILED — staged app kept at $DEST.new"; exit 1; }
rm -rf "$DEST.old"
if [ -e "$DEST" ]; then mv "$DEST" "$DEST.old" || { echo "SWAP FAILED — live app untouched"; exit 1; }; fi
if ! mv "$DEST.new" "$DEST"; then
  [ -e "$DEST.old" ] && mv "$DEST.old" "$DEST"
  echo "SWAP FAILED — previous app restored"; exit 1
fi
rm -rf "$DEST.old"
echo "Installed: $DEST"

PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
[ -f "$PLIST" ] || cp "../deploy/$LABEL.plist" "$PLIST"
launchctl print "gui/$(id -u)/$LABEL" >/dev/null 2>&1 || launchctl bootstrap "gui/$(id -u)" "$PLIST"
launchctl kickstart -k "gui/$(id -u)/$LABEL"
