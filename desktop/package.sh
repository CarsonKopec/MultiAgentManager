#!/usr/bin/env bash
# Builds the crew desktop app for the platform this runs on, puts the crew CLI
# inside it and archives both in desktop/build/dist/:
#
#   windows  crew-desktop-<version>-windows-<arch>.zip  crew-desktop.exe and crew.exe
#   macOS    crew-desktop-<version>-darwin-<arch>.zip   crew.app, crew in Contents/MacOS
#   linux    crew-desktop-<version>-linux-<arch>.tar.gz crew-desktop, crew, a launcher and install.sh
#
# Needs Go, Node and the wails CLI (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1);
# on Linux also GTK 3 and WebKitGTK development packages.
#
#   ./package.sh [version]     the version defaults to the crew CLI's

set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/.." && pwd)"
version="${1:-$(sed -n 's/^const version = "\(.*\)"$/\1/p' "$root/cmd/crew/main.go")}"
os="$(go env GOOS)"
arch="$(go env GOARCH)"
name="crew-desktop-$version-$os-$arch"
dist="$here/build/dist"

tags=""
if [ "$os" = linux ] && pkg-config --exists webkit2gtk-4.1 2>/dev/null; then
  # Newer distributions ship WebKitGTK 4.1 only.
  tags="-tags webkit2_41"
fi

echo "Building the desktop app $version for $os/$arch"
cd "$here"
# shellcheck disable=SC2086
wails build -clean -skipbindings -trimpath $tags -ldflags "-s -w -X main.version=$version"

exe=""
if [ "$os" = windows ]; then
  exe=".exe"
fi
crew="$here/build/bin/crew$exe"
echo "Building the crew CLI"
(cd "$root" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$crew" ./cmd/crew)

mkdir -p "$dist"
rm -rf "${dist:?}"/crew-desktop-*

case "$os" in
windows)
  stage="$dist/$name"
  mkdir -p "$stage"
  cp "$here/build/bin/crew-desktop.exe" "$crew" "$stage/"
  # Windows' own tar (bsdtar) writes a standard zip; Compress-Archive in
  # Windows PowerShell 5.1 writes backslash separators.
  (cd "$dist" && "$(cygpath -u "$SYSTEMROOT")/System32/tar.exe" -a -cf "$name.zip" "$name")
  rm -rf "$stage"
  ;;
darwin)
  app="$(find "$here/build/bin" -maxdepth 1 -name '*.app' -print -quit)"
  if [ -z "$app" ]; then
    echo "wails build made no .app bundle" >&2
    exit 1
  fi
  if [ -e "$app/Contents/MacOS/crew" ]; then
    echo "$app already has a Contents/MacOS/crew; the app's executable must have another name" >&2
    exit 1
  fi
  mv "$crew" "$app/Contents/MacOS/crew"
  # An ad-hoc signature keeps the bundle consistent on Apple silicon. It is
  # not a Developer ID signature: Gatekeeper still asks on first open.
  codesign --force --deep --sign - "$app"
  ditto -c -k --sequesterRsrc --keepParent "$app" "$dist/$name.zip"
  ;;
linux)
  stage="$dist/$name"
  mkdir -p "$stage"
  cp "$here/build/bin/crew-desktop" "$crew" "$stage/"
  cp "$here/build/appicon.png" "$stage/crew-desktop.png"
  cp "$here/packaging/linux/crew-desktop.desktop" "$here/packaging/linux/install.sh" "$stage/"
  chmod 755 "$stage/crew-desktop" "$stage/crew" "$stage/install.sh"
  tar -C "$dist" -czf "$dist/$name.tar.gz" "$name"
  rm -rf "$stage"
  ;;
*)
  echo "no packaging for $os" >&2
  exit 1
  ;;
esac

ls -l "$dist"
