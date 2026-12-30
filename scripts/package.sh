#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
version=$1
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ $(dist/cleanr --version) == "$version" ]]
archive="cleanr-$version-darwin-arm64.tar.gz"
mkdir -p Formula
(
    cd dist
    COPYFILE_DISABLE=1 tar -czf "$archive" cleanr
    shasum -a 256 "$archive" > SHA256SUMS
)
hash=$(awk '{print $1}' dist/SHA256SUMS)
sed -e "s/@VERSION@/$version/g" -e "s/@SHA256@/$hash/g" packaging/cleanr.rb.in > Formula/cleanr.rb
ruby -c Formula/cleanr.rb
