#!/bin/bash
# Builds dist/Zetflix.app, dist/Zetflix-<version>.zip and dist/Zetflix-<version>.dmg
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APP_NAME="Zetflix"
VERSION="${VERSION:-$(node -p "require('$ROOT/package.json').version")}"
BUILD_NUMBER="${BUILD_NUMBER:-$(date +%Y%m%d%H%M)}"
TARGET_ARCH="${TARGET_ARCH:-$(uname -m)}"
GITHUB_REPOSITORY="${GITHUB_REPOSITORY:-}"

SU_FEED_URL="${SU_FEED_URL:-}"
SPARKLE_PUBLIC_KEY="${SPARKLE_PUBLIC_KEY:-kd4V9ZDI3buC7n7aTn9uk0fJvhqjrakzZEy9AyduM8g=}"
SIGN_IDENTITY="${SIGN_IDENTITY:-}"

if [[ -z "$SU_FEED_URL" ]]; then
  if [[ -n "$GITHUB_REPOSITORY" ]]; then
    SU_FEED_URL="https://github.com/${GITHUB_REPOSITORY}/releases/latest/download/appcast.xml"
  else
    SU_FEED_URL="https://github.com/OWNER/REPO/releases/latest/download/appcast.xml"
  fi
fi

# --- Locate Node runtime -----------------------------------------------------
NODE_BIN="${NODE_PATH:-$(command -v node || true)}"
if [[ -z "$NODE_BIN" || ! -x "$NODE_BIN" ]]; then
  echo "error: node not found (set NODE_PATH)" >&2
  exit 1
fi

# --- Locate full-featured ffmpeg with VideoToolbox/AudioToolbox -------------
FFMPEG_BIN="${FFMPEG_PATH:-}"
if [[ -z "$FFMPEG_BIN" ]]; then
  for candidate in \
    "/Applications/Stremio.app/Contents/MacOS/ffmpeg" \
    "/opt/homebrew/bin/ffmpeg" \
    "/usr/local/bin/ffmpeg" \
    "$(command -v ffmpeg || true)"
  do
    if [[ -n "$candidate" && -x "$candidate" ]]; then
      FFMPEG_BIN="$candidate"
      break
    fi
  done
fi
if [[ -z "$FFMPEG_BIN" || ! -x "$FFMPEG_BIN" ]]; then
  echo "error: ffmpeg not found (set FFMPEG_PATH)" >&2
  exit 1
fi
if ! "$FFMPEG_BIN" -hide_banner -encoders 2>/dev/null | grep -q "h264_videotoolbox"; then
  echo "error: $FFMPEG_BIN lacks h264_videotoolbox" >&2
  exit 1
fi
if ! "$FFMPEG_BIN" -hide_banner -encoders 2>/dev/null | grep -q "aac_at"; then
  echo "error: $FFMPEG_BIN lacks aac_at" >&2
  exit 1
fi

echo "Building Zetflix $VERSION ($BUILD_NUMBER) for $TARGET_ARCH"
echo "  node:   $NODE_BIN ($(file -b "$NODE_BIN" | cut -d, -f1-2))"
echo "  ffmpeg: $FFMPEG_BIN"

# --- Build Swift menu-bar app ------------------------------------------------
cd "$ROOT/app"
SWIFT_ARGS=(-c release)
if [[ "$TARGET_ARCH" != "$(uname -m)" ]]; then
  SWIFT_ARGS+=(--arch "$TARGET_ARCH")
fi
swift build "${SWIFT_ARGS[@]}"

BIN_DIR="$(swift build "${SWIFT_ARGS[@]}" --show-bin-path 2>/dev/null || true)"
if [[ -n "$BIN_DIR" && -x "$BIN_DIR/Zetflix" ]]; then
  APP_BIN="$BIN_DIR/Zetflix"
elif [[ -x "$ROOT/app/.build/release/Zetflix" ]]; then
  APP_BIN="$ROOT/app/.build/release/Zetflix"
elif [[ -x "$ROOT/app/.build/${TARGET_ARCH}-apple-macosx/release/Zetflix" ]]; then
  APP_BIN="$ROOT/app/.build/${TARGET_ARCH}-apple-macosx/release/Zetflix"
else
  echo "error: could not locate built Zetflix binary" >&2
  exit 1
fi

SPARKLE_FRAMEWORK="$(find "$ROOT/app/.build/artifacts" -type d -name Sparkle.framework 2>/dev/null | head -1 || true)"
if [[ -z "$SPARKLE_FRAMEWORK" ]]; then
  SPARKLE_FRAMEWORK="$(find "$ROOT/app/.build" -type d -name Sparkle.framework 2>/dev/null | head -1 || true)"
fi
if [[ -z "$SPARKLE_FRAMEWORK" ]]; then
  echo "error: Sparkle.framework not found in Swift build artifacts" >&2
  exit 1
fi

DIST="$ROOT/dist"
APP="$DIST/$APP_NAME.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Frameworks" "$APP/Contents/Resources/daemon"

cp "$APP_BIN" "$APP/Contents/MacOS/Zetflix"
cp -R "$SPARKLE_FRAMEWORK" "$APP/Contents/Frameworks/Sparkle.framework"
cp "$ROOT/app/AppIcon.icns" "$APP/Contents/Resources/AppIcon.icns"

# Daemon payload (Node source + dependencies + bundled runtime + ffmpeg)
cp -R "$ROOT/src" "$APP/Contents/Resources/daemon/src"
cp "$ROOT/package.json" "$APP/Contents/Resources/daemon/package.json"
cp -R "$ROOT/node_modules" "$APP/Contents/Resources/daemon/node_modules"
cp -L "$NODE_BIN" "$APP/Contents/Resources/daemon/node"
cp -L "$FFMPEG_BIN" "$APP/Contents/Resources/daemon/ffmpeg"
chmod +x "$APP/Contents/Resources/daemon/node" "$APP/Contents/Resources/daemon/ffmpeg"

# Info.plist
python3 - "$ROOT/app/Info.plist.template" "$APP/Contents/Info.plist" \
  "$VERSION" "$BUILD_NUMBER" "$SU_FEED_URL" "$SPARKLE_PUBLIC_KEY" <<'PY'
import sys
template_path, out_path, version, build, feed, key = sys.argv[1:7]
text = open(template_path).read()
text = text.replace("__VERSION__", version)
text = text.replace("__BUILD__", build)
text = text.replace("__FEED_URL__", feed)
text = text.replace("__PUBLIC_KEY__", key)
open(out_path, "w").write(text)
PY
printf 'APPL????' > "$APP/Contents/PkgInfo"

# Ensure Sparkle resolves from the app bundle.
install_name_tool -add_rpath @executable_path/../Frameworks "$APP/Contents/MacOS/Zetflix" 2>/dev/null || true

# --- Sign --------------------------------------------------------------------
if [[ -n "$SIGN_IDENTITY" ]]; then
  echo "Signing with: $SIGN_IDENTITY"
  FW="$APP/Contents/Frameworks/Sparkle.framework"
  sign_item() {
    codesign --force --options runtime --timestamp --preserve-metadata=entitlements --sign "$SIGN_IDENTITY" "$1"
  }
  codesign --force --options runtime --timestamp --entitlements "$ROOT/app/node.entitlements" --sign "$SIGN_IDENTITY" "$APP/Contents/Resources/daemon/node"
  codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" "$APP/Contents/Resources/daemon/ffmpeg"
  # Sign Sparkle inside-out, preserving Sparkle's own helper entitlements.
  sign_item "$FW/Versions/B/Autoupdate"
  sign_item "$FW/Versions/B/Updater.app/Contents/MacOS/Updater"
  sign_item "$FW/Versions/B/Updater.app"
  sign_item "$FW/Versions/B/XPCServices/Installer.xpc"
  sign_item "$FW/Versions/B/XPCServices/Downloader.xpc"
  sign_item "$FW/Versions/B/Sparkle"
  sign_item "$FW"
  codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" "$APP"
else
  echo "Ad-hoc signing (set SIGN_IDENTITY for a Developer ID build)"
  codesign --force --deep --sign - "$APP"
fi
codesign --verify --deep --strict --verbose=1 "$APP"

# --- Package -----------------------------------------------------------------
rm -f "$DIST/$APP_NAME-$VERSION.zip" "$DIST/$APP_NAME-$VERSION.dmg"
ditto -c -k --keepParent "$APP" "$DIST/$APP_NAME-$VERSION.zip"
hdiutil create -volname "$APP_NAME" -srcfolder "$APP" -ov -format UDZO "$DIST/$APP_NAME-$VERSION.dmg" >/dev/null

echo "Built:"
ls -lh "$DIST/$APP_NAME-$VERSION.zip" "$DIST/$APP_NAME-$VERSION.dmg" "$APP/Contents/MacOS/Zetflix"
