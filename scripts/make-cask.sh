#!/bin/bash
# Generates the Homebrew cask for a release DMG.
# Usage: make-cask.sh <version> <path/to/Zetflix-<version>.dmg> [tap-repo-url]
set -euo pipefail

VERSION="${1:?usage: make-cask.sh <version> <dmg> [tap-repo-url]}"
DMG="${2:?usage: make-cask.sh <version> <dmg> [tap-repo-url]}"
REPO_URL="${3:-https://github.com/pomo-mondreganto/zetflix-stremio}"

if [[ ! -f "$DMG" ]]; then
  echo "error: DMG not found: $DMG" >&2
  exit 1
fi

SHA256="$(shasum -a 256 "$DMG" | awk '{print $1}')"

cat <<EOF
cask "zetflix" do
  version "${VERSION}"
  sha256 "${SHA256}"

  url "${REPO_URL}/releases/download/v#{version}/Zetflix-#{version}.dmg"
  name "Zetflix"
  desc "Zetflix addon and menu-bar app for Stremio"
  homepage "${REPO_URL}"

  auto_updates true
  depends_on macos: :ventura

  app "Zetflix.app"

  postflight_steps do
    run "/usr/bin/xattr",
        args: ["-dr", "com.apple.quarantine", "/Applications/Zetflix.app"],
        writable_paths: ["/Applications/Zetflix.app"]
  end

  uninstall launchctl: "org.zetflix.stremio",
            quit:      "org.zetflix.stremio.app"

  zap trash: [
    "~/Library/LaunchAgents/org.zetflix.stremio.plist",
    "~/Library/Logs/zetflix-stremio.log",
    "~/Library/Logs/zetflix-stremio.err.log",
    "~/Library/Preferences/org.zetflix.stremio.app.plist",
  ]
end
EOF
