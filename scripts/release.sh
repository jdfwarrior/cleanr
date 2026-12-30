#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:-}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'Usage: make release VERSION=0.1.0' >&2; exit 1; }
./scripts/publish.sh
gh workflow run release.yml --repo jdfwarrior/cleanr --ref main -f version="$version"
echo "Follow the build at https://github.com/jdfwarrior/cleanr/actions/workflows/release.yml"
