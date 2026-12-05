#!/bin/sh
# Installs crew and the crew desktop app for this user: both programs in
# ~/.local/bin and a launcher in the applications menu.

set -eu

here="$(cd "$(dirname "$0")" && pwd)"
bin="${XDG_BIN_HOME:-$HOME/.local/bin}"
data="${XDG_DATA_HOME:-$HOME/.local/share}"

mkdir -p "$bin" "$data/applications" "$data/icons/hicolor/1024x1024/apps"
install -m 755 "$here/crew" "$here/crew-desktop" "$bin/"
install -m 644 "$here/crew-desktop.png" "$data/icons/hicolor/1024x1024/apps/crew-desktop.png"
sed "s|^Exec=.*|Exec=$bin/crew-desktop|" "$here/crew-desktop.desktop" >"$data/applications/crew-desktop.desktop"
command -v update-desktop-database >/dev/null 2>&1 && update-desktop-database "$data/applications" || true

echo "Installed crew and crew-desktop in $bin."
case ":$PATH:" in
*":$bin:"*) ;;
*) echo "Add $bin to your PATH to run crew from a terminal." ;;
esac
