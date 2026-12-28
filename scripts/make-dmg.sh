#!/bin/bash
# Creates a drag-install DMG: volume contains Zetflix.app and an Applications symlink.
set -euo pipefail

APP="${1:?usage: make-dmg.sh /path/to/Zetflix.app /path/to/output.dmg}"
DMG="${2:?usage: make-dmg.sh /path/to/Zetflix.app /path/to/output.dmg}"

if [[ ! -d "$APP" ]]; then
  echo "error: app bundle not found: $APP" >&2
  exit 1
fi

STAGE="$(mktemp -d "${TMPDIR:-/tmp}/zetflix-dmg.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT

ditto "$APP" "$STAGE/Zetflix.app"
ln -s /Applications "$STAGE/Applications"

mkdir -p "$(dirname "$DMG")"
rm -f "$DMG"
hdiutil create \
  -volname "Zetflix" \
  -srcfolder "$STAGE" \
  -fs HFS+ \
  -format UDZO \
  -ov \
  "$DMG" >/dev/null
