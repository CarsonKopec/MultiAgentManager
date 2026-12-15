#!/usr/bin/env bash
# Checks that the crew program, the desktop app and the VS Code extension
# carry one version and, given a version or tag (1.2.3 or v1.2.3), that it is
# that one. The release workflow runs it on the tag it publishes.
#
#   scripts/check-versions.sh [VERSION]

set -euo pipefail
cd "$(dirname "$0")/.."
crew="$(sed -n 's/^const version = "\([^"]*\)".*/\1/p' cmd/crew/main.go)"
app="$(sed -n 's/.*"productVersion": "\([^"]*\)".*/\1/p' desktop/wails.json)"
ext="$(sed -n 's/^  "version": "\([^"]*\)".*/\1/p' editors/vscode/package.json | head -n 1)"
echo "crew $crew, desktop app $app, VS Code extension $ext"
if [ -z "$crew" ] || [ "$crew" != "$app" ] || [ "$crew" != "$ext" ]; then
  echo "The versions differ; scripts/release.sh VERSION sets them all." >&2
  exit 1
fi
if [ $# -gt 0 ] && [ "${1#v}" != "$crew" ]; then
  echo "$1 is not the version in the code ($crew); scripts/release.sh ${1#v} sets it." >&2
  exit 1
fi
