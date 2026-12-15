#!/usr/bin/env bash
# Starts a release: sets VERSION in the crew program, the desktop app and the
# VS Code extension, commits that and tags it vVERSION. Pushing the tag runs
# the release workflow, which builds the installers and publishes the GitHub
# release that installed apps and extensions update from.
#
#   scripts/release.sh 1.2.3
#   git push origin HEAD v1.2.3

set -euo pipefail
v="${1:-}"
if ! [[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "usage: scripts/release.sh VERSION, such as 1.2.3" >&2
  exit 1
fi
cd "$(dirname "$0")/.."
if ! git diff --quiet || ! git diff --cached --quiet; then
  echo "Commit or stash your changes first: the release commit holds only the version." >&2
  exit 1
fi
if git rev-parse -q --verify "refs/tags/v$v" >/dev/null; then
  echo "v$v is already tagged." >&2
  exit 1
fi
sed -i.bak "s/^const version = \"[^\"]*\"/const version = \"$v\"/" cmd/crew/main.go
sed -i.bak "s/\"productVersion\": \"[^\"]*\"/\"productVersion\": \"$v\"/" desktop/wails.json
rm -f cmd/crew/main.go.bak desktop/wails.json.bak
# Only the version fields: npm version would reformat package.json.
(cd editors/vscode && node -e '
const fs = require("fs");
const v = process.argv[1];
const pkg = fs.readFileSync("package.json", "utf8");
fs.writeFileSync("package.json", pkg.replace(/^(  "version": ")[^"]*"/m, `$1${v}"`));
const lock = JSON.parse(fs.readFileSync("package-lock.json", "utf8"));
lock.version = v;
lock.packages[""].version = v;
fs.writeFileSync("package-lock.json", JSON.stringify(lock, null, 2) + "\n");
' "$v")
scripts/check-versions.sh "$v"
git add cmd/crew/main.go desktop/wails.json editors/vscode/package.json editors/vscode/package-lock.json
git commit -q -m "Release $v"
git tag -a "v$v" -m "crew $v"
echo "Tagged v$v. To publish it: git push origin HEAD v$v"
