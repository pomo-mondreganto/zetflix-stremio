#!/bin/bash
# Notarizes dist/Zetflix-<version>.zip and .dmg if Apple notarization credentials are present.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="${VERSION:-$(node -p "require('$ROOT/package.json').version")}"
APP="$ROOT/dist/Zetflix.app"
ZIP="$ROOT/dist/Zetflix-$VERSION.zip"
DMG="$ROOT/dist/Zetflix-$VERSION.dmg"

if [[ -z "${APPLE_ID:-}" || -z "${APPLE_APP_PASSWORD:-}" || -z "${APPLE_TEAM_ID:-}" ]]; then
  echo "Skipping notarization (APPLE_ID / APPLE_APP_PASSWORD / APPLE_TEAM_ID not set)."
  exit 0
fi

if [[ ! -d "$APP" ]]; then
  echo "error: $APP not found; run scripts/build-macos-app.sh first" >&2
  exit 1
fi

echo "Notarizing app archive..."
xcrun notarytool submit "$ZIP" \
  --apple-id "$APPLE_ID" \
  --team-id "$APPLE_TEAM_ID" \
  --password "$APPLE_APP_PASSWORD" \
  --wait
xcrun stapler staple "$APP"
xcrun stapler validate "$APP"

# Re-zip the stapled app and rebuild the DMG so both carry the ticket.
rm -f "$ZIP"
ditto -c -k --keepParent "$APP" "$ZIP"
rm -f "$DMG"
hdiutil create -volname "Zetflix" -srcfolder "$APP" -ov -format UDZO "$DMG" >/dev/null

echo "Notarizing DMG..."
xcrun notarytool submit "$DMG" \
  --apple-id "$APPLE_ID" \
  --team-id "$APPLE_TEAM_ID" \
  --password "$APPLE_APP_PASSWORD" \
  --wait
xcrun stapler staple "$DMG"
xcrun stapler validate "$DMG"
echo "Notarization complete."
