#!/usr/bin/env bash
# Builds the crew desktop app for the platform this runs on, puts the crew CLI
# inside it, checks that both start, and archives them and builds the
# system's installer in desktop/build/dist/:
#
#   windows  crew-desktop-<version>-windows-<arch>.zip      crew-desktop.exe and crew.exe
#            crew-setup-<version>-windows-<arch>.exe        the installer (NSIS's makensis)
#   macOS    crew-desktop-<version>-darwin-universal.zip    crew.app for Apple silicon and Intel,
#                                                            crew in Contents/MacOS
#            crew-setup-<version>-darwin-universal.pkg      the installer: crew.app in Applications,
#                                                            crew in /usr/local/bin
#   linux    crew-desktop-<version>-linux-<arch>.tar.gz     crew-desktop, crew, a launcher and install.sh
#            crew_<version>_<arch>.deb                      for Debian and Ubuntu (dpkg-deb)
#            crew-<version>-1.<machine>.rpm                 for Fedora and openSUSE (rpmbuild)
#
# Needs Go, Node and the wails CLI (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1);
# on macOS also the Xcode command line tools, and on Linux GTK 3 and WebKitGTK
# development packages. An installer whose tool is missing is skipped, unless
# CREW_INSTALLER=required (as in CI), which makes that an error.
#
#   ./package.sh [version]     the version defaults to the crew CLI's

set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/.." && pwd)"
version="${1:-$(sed -n 's/^const version = "\(.*\)"$/\1/p' "$root/cmd/crew/main.go")}"
os="$(go env GOOS)"
arch="$(go env GOARCH)"
dist="$here/build/dist"
# The GitHub repository crew is released from (CI's own); the app looks there
# for updates.
repo="${GITHUB_REPOSITORY:-$(sed -n 's/^var releaseRepo = "\([^"]*\)".*/\1/p' "$here/update.go")}"

# skip_installer <tool> <system>: no installer without its tool, which is an
# error when CREW_INSTALLER=required.
skip_installer() {
  if [ "${CREW_INSTALLER:-}" = required ]; then
    echo "$1 is needed to build the $2 installer" >&2
    exit 1
  fi
  echo "Skipping the $2 installer: $1 is not installed"
}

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
wails build -clean -skipbindings -trimpath $build_args -ldflags "-s -w -X main.version=$version -X main.releaseRepo=$repo"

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
rm -rf "${dist:?}"/crew-desktop-* "$dist"/crew-setup-* "$dist"/crew_*.deb "$dist"/crew-*.rpm
pkg="$here/build/pkg"
rm -rf "$pkg"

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

  makensis="$(command -v makensis || true)"
  for p in "/c/Program Files (x86)/NSIS/makensis.exe" "/c/Program Files/NSIS/makensis.exe"; do
    if [ -z "$makensis" ] && [ -x "$p" ]; then
      makensis="$p"
    fi
  done
  if [ -n "$makensis" ]; then
    echo "Building the installer"
    # -D, not /D: Git Bash would read /D... as a path.
    "$makensis" -V2 -DVERSION="$version" -DFILE_VERSION="${version%%-*}.0" -DREPO="$repo" \
      -DAPP_EXE="$(cygpath -w "$here/build/bin/crew-desktop.exe")" -DCREW_EXE="$(cygpath -w "$crew")" \
      -DOUT_FILE="$(cygpath -w "$dist/crew-setup-$version-windows-$arch.exe")" \
      "$(cygpath -w "$here/packaging/windows/crew.nsi")"
  else
    skip_installer makensis Windows
  fi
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
    archs=" $(lipo -archs "$bin") "
    if [[ "$archs" == *" x86_64 "* && "$archs" == *" arm64 "* ]]; then
      echo "$(basename "$bin"):$archs"
    else
      echo "$(basename "$bin") is not universal:$archs" >&2
      exit 1
    fi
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

  # The installer puts crew.app in Applications (always there: not moved to
  # a copy elsewhere) and links crew into /usr/local/bin. Files an installer
  # writes are not quarantined, so the app opens without Gatekeeper asking.
  echo "Building the installer"
  mkdir -p "$pkg/root/Applications"
  ditto "$app" "$pkg/root/Applications/crew.app"
  pkgbuild --analyze --root "$pkg/root" "$pkg/components.plist"
  plutil -replace 0.BundleIsRelocatable -bool NO "$pkg/components.plist"
  ident="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$app/Contents/Info.plist")"
  pkgbuild --root "$pkg/root" --component-plist "$pkg/components.plist" --scripts "$here/packaging/macos/scripts" \
    --identifier "$ident" --version "$version" --install-location / "$pkg/crew.pkg"
  productbuild --package "$pkg/crew.pkg" "$dist/crew-setup-$version-darwin-universal.pkg"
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

  # The packages install crew and crew-desktop in /usr/bin, with the
  # launcher and icon in /usr/share.
  tree="$pkg/root"
  mkdir -p "$tree/usr/bin" "$tree/usr/share/applications" "$tree/usr/share/icons/hicolor/1024x1024/apps"
  install -m 755 "$here/build/bin/crew-desktop" "$crew" "$tree/usr/bin/"
  install -m 644 "$here/packaging/linux/crew-desktop.desktop" "$tree/usr/share/applications/"
  install -m 644 "$here/build/appicon.png" "$tree/usr/share/icons/hicolor/1024x1024/apps/crew-desktop.png"
  summary="Supervise teams of AI agents working on your repositories"
  if command -v dpkg-deb >/dev/null; then
    echo "Building the Debian package"
    mkdir -p "$tree/DEBIAN"
    cat >"$tree/DEBIAN/control" <<CONTROL
Package: crew
Version: $version
Architecture: $arch
Maintainer: crew <https://github.com/$repo/issues>
Installed-Size: $(du -sk "$tree/usr" | cut -f1)
Depends: libgtk-3-0t64 | libgtk-3-0, libwebkit2gtk-4.1-0
Section: devel
Priority: optional
Homepage: https://github.com/$repo
Description: $summary
 The crew desktop app, and the crew program it drives.
CONTROL
    dpkg-deb --build --root-owner-group "$tree" "$dist/crew_${version}_${arch}.deb"
    rm -rf "${tree:?}/DEBIAN"
  else
    skip_installer dpkg-deb Debian
  fi
  if command -v rpmbuild >/dev/null; then
    echo "Building the RPM package"
    case "$arch" in
    amd64) machine=x86_64 ;;
    arm64) machine=aarch64 ;;
    *) machine="$arch" ;;
    esac
    mkdir -p "$pkg/rpm"
    cat >"$pkg/rpm/crew.spec" <<SPEC
Name: crew
Version: ${version//-/\~}
Release: 1
Summary: $summary
License: NOASSERTION
URL: https://github.com/$repo
Requires: gtk3, webkit2gtk4.1
AutoReqProv: no
%global debug_package %{nil}
%global __strip /bin/true
%global _build_id_links none

%description
The crew desktop app, and the crew program it drives.

%install
mkdir -p %{buildroot}
cp -a "$tree/usr" %{buildroot}/

%files
%defattr(-,root,root,-)
/usr/bin/crew
/usr/bin/crew-desktop
/usr/share/applications/crew-desktop.desktop
/usr/share/icons/hicolor/1024x1024/apps/crew-desktop.png
SPEC
    rpmbuild -bb --target "$machine" --define "_topdir $pkg/rpm" --define "_rpmdir $dist" \
      --define "_build_name_fmt %{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}.rpm" "$pkg/rpm/crew.spec"
  else
    skip_installer rpmbuild RPM
  fi
  ;;
*)
  echo "no packaging for $os" >&2
  exit 1
  ;;
esac

ls -l "$dist"
