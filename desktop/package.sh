#!/usr/bin/env bash
# Builds the crew desktop app for the platform this runs on, puts the crew CLI
# inside it, checks that both start, and archives them in desktop/build/dist/:
#
#   windows  crew-desktop-<version>-windows-<arch>.zip      crew-desktop.exe and crew.exe
#   macOS    crew-desktop-<version>-darwin-universal.zip    crew.app for Apple silicon and Intel,
#                                                            crew in Contents/MacOS
#   linux    crew-desktop-<version>-linux-<arch>.tar.gz     crew-desktop, crew, a launcher and install.sh
#
# Needs Go, Node and the wails CLI (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1);
# on macOS also the Xcode command line tools, and on Linux GTK 3 and WebKitGTK
# development packages.
#
#   ./package.sh [version]     the version defaults to the crew CLI's

set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/.." && pwd)"
version="${1:-$(sed -n 's/^const version = "\(.*\)"$/\1/p' "$root/cmd/crew/main.go")}"
os="$(go env GOOS)"
arch="$(go env GOARCH)"
dist="$here/build/dist"

build_args=""
case "$os" in
darwin)
  # One app for both Apple silicon and Intel Macs.
  arch="universal"
  build_args="-platform darwin/universal"
  ;;
linux)
  if pkg-config --exists webkit2gtk-4.1 2>/dev/null; then
    # Newer distributions ship WebKitGTK 4.1 only.
    build_args="-tags webkit2_41"
  fi
  ;;
esac
name="crew-desktop-$version-$os-$arch"

echo "Building the desktop app $version for $os/$arch"
cd "$here"
# shellcheck disable=SC2086
wails build -clean -skipbindings -trimpath $build_args -ldflags "-s -w -X main.version=$version"

exe=""
if [ "$os" = windows ]; then
  exe=".exe"
fi
crew="$here/build/bin/crew$exe"
echo "Building the crew CLI"
build_crew() { # build_crew <output> [GOARCH]
  (cd "$root" && CGO_ENABLED=0 GOARCH="${2:-$(go env GOARCH)}" go build -trimpath -ldflags "-s -w" -o "$1" ./cmd/crew)
}
if [ "$os" = darwin ]; then
  build_crew "$crew-arm64" arm64
  build_crew "$crew-amd64" amd64
  lipo -create -output "$crew" "$crew-arm64" "$crew-amd64"
  rm -f "$crew-arm64" "$crew-amd64"
else
  build_crew "$crew"
fi

# check_start <app> <crew> [launcher...] runs crew version and starts the app
# far enough to print its environment (no window opens), so a binary that
# cannot load or link fails the build. The environment is never printed.
check_start() {
  local app="$1" cli="$2" out
  shift 2
  "$@" "$cli" version
  out="$("$@" "$app" --crew-print-env __crew_check__ 2>&1 || true)"
  case "$out" in
  *'__crew_check__{'*'}__crew_check__'*) echo "$(basename "$app") starts${1:+ under $*}" ;;
  *)
    echo "$(basename "$app") did not start${1:+ under $*} (${#out} bytes of output)" >&2
    exit 1
    ;;
  esac
}

mkdir -p "$dist"
rm -rf "${dist:?}"/crew-desktop-*

case "$os" in
windows)
  check_start "$here/build/bin/crew-desktop.exe" "$crew"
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
  main="$app/Contents/MacOS/$(/usr/libexec/PlistBuddy -c 'Print :CFBundleExecutable' "$app/Contents/Info.plist")"
  if [ -e "$app/Contents/MacOS/crew" ]; then
    echo "$app already has a Contents/MacOS/crew; the app's executable must have another name" >&2
    exit 1
  fi
  mv "$crew" "$app/Contents/MacOS/crew"
  for bin in "$main" "$app/Contents/MacOS/crew"; do
    archs="$(lipo -archs "$bin")"
    case " $archs " in
    *" x86_64 "*" arm64 "* | *" arm64 "*" x86_64 "*) echo "$(basename "$bin"): $archs" ;;
    *)
      echo "$(basename "$bin") is not universal: $archs" >&2
      exit 1
      ;;
    esac
  done
  # Ad-hoc signatures keep the bundle consistent (Apple silicon refuses
  # unsigned code). They are not a Developer ID signature: Gatekeeper still
  # asks on first open.
  codesign --force --sign - "$app/Contents/MacOS/crew"
  codesign --force --sign - "$app"
  codesign --verify --strict "$app"
  check_start "$main" "$app/Contents/MacOS/crew" arch -arm64
  if arch -x86_64 /usr/bin/true 2>/dev/null; then
    check_start "$main" "$app/Contents/MacOS/crew" arch -x86_64
  else
    echo "Rosetta is not installed here, so the Intel slices were built but not started"
  fi
  ditto -c -k --sequesterRsrc --keepParent "$app" "$dist/$name.zip"
  ;;
linux)
  check_start "$here/build/bin/crew-desktop" "$crew"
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
