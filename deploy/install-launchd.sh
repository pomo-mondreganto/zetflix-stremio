#!/bin/sh
# Install the Zetflix Stremio addon as a per-user launchd Background agent.
set -eu

REPO_DIR="$(cd "$(dirname "$0")/.." && pwd)"
PLIST_SRC="$REPO_DIR/deploy/org.zetflix.stremio.plist"
PLIST_DST="$HOME/Library/LaunchAgents/org.zetflix.stremio.plist"
LABEL="org.zetflix.stremio"
UID_NUM="$(id -u)"

mkdir -p "$HOME/Library/LaunchAgents" "$HOME/Library/Logs"
( cd "$REPO_DIR/daemon" && go build -trimpath -ldflags "-s -w" -o zetflix-daemon . )
sed "s|/Users/rnikitin/repos/zetflix-stremio|$REPO_DIR|g" "$PLIST_SRC" > "$PLIST_DST"
chmod 644 "$PLIST_DST"
plutil -lint "$PLIST_DST"

# Remove any previous registration in either session domain.
launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
launchctl bootout "user/$UID_NUM/$LABEL" 2>/dev/null || true

# Background session lives in user/<uid> and is not subject to the GUI
# session's on-demand-only throttling.
launchctl bootstrap "user/$UID_NUM" "$PLIST_DST"
launchctl kickstart -k "user/$UID_NUM/$LABEL" 2>/dev/null || true

echo "Installed and started $LABEL"
echo "  plist: $PLIST_DST"
echo "  logs:  $HOME/Library/Logs/zetflix-stremio.log"
echo "  url:   http://127.0.0.1:7077/manifest.json"
