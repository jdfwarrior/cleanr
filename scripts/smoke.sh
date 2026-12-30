#!/usr/bin/env bash
# A real model check, using the public speech fixture from transcribe.cpp.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fixture=(build/transcribe.cpp-*/samples/jfk.wav)
ffmpeg -v error -f lavfi -i color=size=160x90:rate=10 -i "${fixture[0]}" \
  -shortest -c:v mpeg4 -c:a aac "$tmp/speech.mp4"
printf 'country\n' > "$tmp/words.txt"
# No installed helpers should be reachable by name.
PATH=/usr/bin:/bin dist/cleanr --words "$tmp/words.txt" --dry-run "$tmp/speech.mp4" > "$tmp/times"
grep -Eq '^[0-9]+:[0-9]+:[0-9]+' "$tmp/times" || { echo "No word times for 'country'" >&2; exit 1; }
PATH=/usr/bin:/bin dist/cleanr --thorough --words "$tmp/words.txt" "$tmp/speech.mp4"
output="$tmp/speech {edition-Clean}.mp4"
test -s "$output"
ffmpeg -v error -i "$output" -af silencedetect=noise=-60dB:d=0.25,ametadata=print:file=- \
  -vn -f null - > "$tmp/silence"
grep -q 'lavfi.silence_start' "$tmp/silence"
