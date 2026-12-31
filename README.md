# Cleanr

Mute profanity in a movie and keep the original. Cleanr listens to the English audio with [Cohere Transcribe 2 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano), finds the timestamps of matching words, and writes a separate Plex edition alongside the source.

```sh
cleanr "/Movies/Example (2025).mp4"
# /Movies/Example (2025) {edition-Clean}.mp4
```

**One executable, offline processing.** The standalone build includes the speech model, recognition engine, FFmpeg, and FFprobe. It needs no API key, Node.js, Python, or runtime download. Audio stays on the machine. Cleanr keeps the transcript in memory and removes temporary files on normal exit.

## Install

The Homebrew release targets Apple Silicon Macs running macOS 15 or newer. After the first [release](https://github.com/jdfwarrior/cleanr/releases), install from the tap in this repository.

```sh
brew tap jdfwarrior/cleanr https://github.com/jdfwarrior/cleanr.git
brew install jdfwarrior/cleanr/cleanr
```

For updates, run `brew update && brew upgrade jdfwarrior/cleanr/cleanr`. You can also extract the release archive and put the single `cleanr` executable on your PATH. To build before the first release, see [Build from source](#build-from-source).

## Preview and customize

Put options before the movie path. Previewing runs speech recognition and prints the mute intervals without writing a movie.

```sh
cleanr --dry-run "/Movies/Example (2025).mkv"
cleanr --thorough "/Movies/Example (2025).mkv"
cleanr --padding 300 --audio 1 "/Movies/Example (2025).mkv"
```

| Option | Behavior |
| --- | --- |
| `--dry-run` | Print each interval as start and end times. |
| `--thorough` | Combine the full mix, an isolated front-center channel when present, and a second full mix with shifted transcription windows. |
| `--padding MS` | Add time before and after each match. Default 200 ms, range 0–5000. |
| `--audio N` | Choose the zero-based audio track. The first audio track is 0. |
| `--words FILE` | Replace the defaults with a UTF-8 text file, one word or phrase per line. |
| `--version` | Print the installed version. |
| `--licenses` | Print the bundled third-party notices. |

The [default list](words.txt) includes common English profanity, including “damn” and “hell.” To use a smaller list, for example, run

```sh
printf '%s\\n' 'damn' 'hell' 'son of a bitch' > my-words.txt
cleanr --words my-words.txt "/Movies/Example (2025).mp4"
```

Matching uses whole words, ignores case, and treats hyphens as separators. Most apostrophes are ignored, with “he’ll” kept distinct from “hell.” Include spelling variants explicitly. A phrase can span gaps of up to one second between words. Lines can include comments beginning with `#`.

If the model hits its token limit, repeats itself until decoding stops, or returns text without word timings, Cleanr retries the affected audio in shorter overlapping sections. If it still can't get a complete transcript, it stops with the timestamp and leaves the source untouched.

### Thorough mode

By default, Cleanr scans the full mix once. With `--thorough`, it also listens to the front-center channel on tracks such as 5.1 and 7.1, where dialogue may be clearer. It skips that pass on stereo, mono, and tracks without a known front-center channel. The final pass scans the full mix with a shorter first window and two seconds of overlap between windows so dialogue near a cut gets different context.

Cleanr matches each transcript independently and mutes anything flagged by any pass. Overlapping intervals merge before a single render. The extra passes take longer and can introduce false positives. Preview the combined intervals with `cleanr --thorough --dry-run "Movie.mp4"`.

## What changes in the movie?

- Cleanr prefers an English track, then an untagged track. The default disposition breaks ties. Use `--audio` to override the choice. Recognition always uses English.
- Each matching interval silences **all channels of the selected track**, including background music and sound effects. Overlapping intervals merge. Cleanr encodes that track as AAC and copies the video, other audio, embedded subtitles, chapters, and metadata where the container allows. Alternate tracks and captions can still contain profanity.
- With zero matches, the output is a byte-for-byte copy. Cleanr refuses to replace an existing output or process a file already tagged `{edition-Clean}`.
- Use an AAC-compatible container such as MP4, MOV, or MKV. Leave space for another movie and roughly 650 MB of temporary storage for the unpacked tools and model. The destination filesystem must support hard links so the finished file can appear without overwriting an existing path.

**Review the result before relying on it.** Recognition can miss words, mistake names for profanity, or place boundaries incorrectly. Dialogue under loud effects is particularly difficult. Increase padding if a syllable slips through.

## Build from source

On an Apple Silicon Mac, install Xcode Command Line Tools, Go 1.24 or newer, and CMake. The first build downloads native sources and the model. Later builds reuse them locally.

```sh
brew install go cmake
make build
./dist/cleanr --help
./dist/cleanr --dry-run "/Movies/Example (2025).mp4"
```

Use `make build` to populate the embedded assets. A bare `go build` from a fresh checkout omits them.

Cleanr streams 16 kHz mono PCM in overlapping batches to a small C++ adapter for [transcribe.cpp v0.6.0](https://github.com/handy-computer/transcribe.cpp/tree/v0.6.0). The adapter requests verbatim English word timings using the [Q8_0 Nano conversion](https://github.com/handy-computer/transcribe.cpp/blob/v0.6.0/docs/models/cohere-transcribe-2.0-nano.md). Go matches the words and builds the audio filter. [The build script](scripts/bundle.sh) checks the model against its Git LFS SHA-256, builds the native helpers, and includes third-party notices. FFmpeg is built from [upstream source](https://ffmpeg.org/download.html) with networking disabled.

### Tests

Install FFmpeg 8 or newer on the development machine (`brew install ffmpeg`) for the movie tests and fixture generation.

```sh
make check
make smoke
```

`make check` runs the Go tests, vet, formatting and script checks. The movie test uses controlled word times and a generated MP4 with two audio tracks and subtitles. It skips if FFmpeg or FFprobe is missing. `make smoke` builds the full binary and checks real speech recognition and muting against the speech sample included with transcribe.cpp.

## Publish and update Homebrew

Maintainers need an authenticated GitHub CLI (`gh auth login`), permission to push workflows, and a clean, committed `main` branch.

```sh
make publish                 # create the public GitHub repo if needed and push main
make release VERSION=0.1.0   # push main and start the release workflow
```

The [release workflow](.github/workflows/release.yml) runs checks and the real-model smoke test on Apple Silicon. It publishes a versioned archive, SHA-256 checksum, and matching FFmpeg source archive to GitHub Releases. It then commits the generated `Formula/cleanr.rb` to the same repository. The workflow needs permission to push that commit to `main`. No separate tap repository or personal access token is needed for the workflow.

Follow the link printed by the release script. After the workflow finishes, run `git pull --ff-only` to bring the formula commit into your checkout. For subsequent releases, commit your changes and run `make release VERSION=0.1.1` with the next version number.

## Automatic Apple Silicon builds

Every branch or tag push runs checks, builds the standalone executable on macOS 15 ARM64, and tests it with real speech. In [Actions](https://github.com/jdfwarrior/cleanr/actions/workflows/test.yml), open a successful run and download **cleanr-darwin-arm64** within seven days. You can also start a build with **Run workflow**. Pull requests run checks only.

Unzip the artifact, then run these commands from its `dist` directory.

```sh
shasum -a 256 -c SHA256SUMS
tar -xzf cleanr-darwin-arm64.tar.gz
./cleanr --version
```

The version is `dev-` followed by the first 12 characters of the commit SHA. Use `make release VERSION=0.1.0` with the next version for a permanent GitHub release and Homebrew update.
