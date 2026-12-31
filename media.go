package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

type pipeline struct{ ffmpeg, ffprobe, recognize, model string }

type audioTrack struct {
	Channels    int
	Layout      string `json:"channel_layout"`
	Tags        struct{ Language string }
	Disposition struct{ Default int }
}

func chooseTrack(tracks []audioTrack, index int) (int, error) {
	if len(tracks) == 0 {
		return 0, errors.New("no audio tracks found")
	}
	if index >= len(tracks) {
		return 0, fmt.Errorf("audio track %d unavailable (%d tracks)", index, len(tracks))
	}
	if index >= 0 {
		return index, nil
	}
	best, score := -1, -1
	for i, t := range tracks {
		rank := t.Disposition.Default
		switch strings.ToLower(t.Tags.Language) {
		case "eng", "en", "english":
			rank += 2
		case "", "und":
		default:
			continue
		}
		if rank > score {
			best, score = i, rank
		}
	}
	if best < 0 {
		return 0, errors.New("no English or untagged audio, use --audio to select a track explicitly")
	}
	return best, nil
}

type selectedTrack struct {
	index int
	audioTrack
}

type mediaStream struct {
	audioTrack
	Index int
	Type  string `json:"codec_type"`
	Codec string `json:"codec_name"`
	Tag   string `json:"codec_tag_string"`
}

type movieInfo struct {
	selectedTrack
	Streams  []mediaStream
	Chapters []struct{}
}

func (p pipeline) probe(ctx context.Context, src string, index int) (movieInfo, error) {
	const entries = "stream=index,codec_type,codec_name,codec_tag_string,channels,channel_layout:" +
		"stream_tags=language:stream_disposition=default:chapter=id"
	cmd := exec.CommandContext(ctx, p.ffprobe, "-v", "error", "-show_entries", entries, "-of", "json", src)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return movieInfo{}, fmt.Errorf("probe movie: %w", err)
	}
	var probe movieInfo
	if err = json.Unmarshal(data, &probe); err != nil {
		return movieInfo{}, err
	}
	var tracks []audioTrack
	for _, stream := range probe.Streams {
		if stream.Type == "audio" {
			tracks = append(tracks, stream.audioTrack)
		}
	}
	idx, err := chooseTrack(tracks, index)
	if err != nil {
		return movieInfo{}, err
	}
	probe.selectedTrack = selectedTrack{idx, tracks[idx]}
	return probe, nil
}

// Channel count alone is ambiguous (e.g. 3.0 vs 2.1). Use the layout
// definitions from the same FFmpeg build that will extract the audio.
func (p pipeline) hasCenter(ctx context.Context, track selectedTrack) (bool, error) {
	if track.Channels < 3 || track.Layout == "" {
		return false, nil
	}
	layouts, err := exec.CommandContext(ctx, p.ffmpeg, "-hide_banner", "-layouts").Output()
	if err != nil {
		return false, fmt.Errorf("read audio layouts: %w", err)
	}
	channels := track.Layout
	for line := range strings.SplitSeq(string(layouts), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == track.Layout {
			channels = fields[1]
			break
		}
	}
	// Custom layouts can appear as "N channels (FL+FR+FC+...)".
	if _, names, ok := strings.Cut(channels, " channels ("); ok {
		channels = strings.TrimSuffix(names, ")")
	}
	return slices.Contains(strings.Split(channels, "+"), "FC"), nil
}

type scanPass string

const (
	downmix scanPass = "full mix"
	center  scanPass = "front center"
	shifted scanPass = "shifted full mix"
)

func (p pipeline) analyze(ctx context.Context, src string, track selectedTrack, list lexicon, pad int64, thorough bool) ([]span, error) {
	passes := []scanPass{downmix}
	if thorough {
		hasCenter, err := p.hasCenter(ctx, track)
		if err != nil {
			return nil, err
		}
		if hasCenter {
			passes = append(passes, center)
		}
		passes = append(passes, shifted)
	}
	var windows []span
	for i, pass := range passes {
		fmt.Fprintf(os.Stderr, "Pass %d/%d (%s)\n", i+1, len(passes), pass)
		words, err := p.scan(ctx, src, track.index, pass)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pass, err)
		}
		fmt.Fprintf(os.Stderr, "%d timed words\n", len(words))
		// Match phrases within one transcript, then union intervals across passes.
		windows = append(windows, list.matches(words, pad)...)
	}
	return merge(windows), nil
}

// Stream mono float PCM. Fill initial delay and timestamp gaps so word times
// use the same zero point as the FFmpeg render, even with late-starting audio.
func (p pipeline) scan(ctx context.Context, src string, track int, pass scanPass) ([]word, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	filter := "aresample=16000:async=1:first_pts=0"
	if pass == center {
		filter = "pan=mono|c0=FC," + filter
	}
	cmd := exec.CommandContext(ctx, p.ffmpeg, "-nostdin", "-v", "error", "-xerror", "-i", src, "-map", fmt.Sprintf("0:a:%d", track),
		"-af", filter, "-ac", "1", "-f", "f32le", "pipe:1")
	cmd.Stderr = os.Stderr
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	step := 240000
	if pass == shifted {
		// Stay below the engine's 35-second internal split threshold.
		step = 30000
	}
	words, scanErr := chunks(stream, step, 2000, pass == shifted, 0, func(audio []byte) ([]word, error) {
		return p.infer(ctx, audio)
	})
	if scanErr != nil {
		cancel()
	}
	err = cmd.Wait()
	if scanErr != nil {
		return nil, scanErr
	}
	if err != nil {
		return nil, fmt.Errorf("decode audio: %w", err)
	}
	return words, nil
}

const bytesPerMS = 16000 * 4 / 1000

var errIncomplete = errors.New("incomplete transcript (token limit, repetition or missing word times)")

// The engine splits long input internally. Bound memory for full-length movies
// and give adjacent windows context around each cut. Split ownership at the midpoint.
// base is for diagnostics only. Returned times are relative to r.
func chunks(r io.Reader, step, overlap int, shift bool, base int64, infer func([]byte) ([]word, error)) ([]word, error) {
	reader := bufio.NewReader(r)
	buf := make([]byte, (step+overlap)*bytesPerMS)
	var words []word
	var offset int64
	carry := 0
	for {
		n, err := io.ReadFull(reader, buf[carry:])
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return nil, err
		}

		size := carry + n
		if size < 20*bytesPerMS || size%4 != 0 {
			return nil, errors.New("empty, truncated or too short audio")
		}
		// Check for EOF even with a full buffer so the final second is kept.
		_, peekErr := reader.Peek(1)
		if peekErr != nil && peekErr != io.EOF {
			return nil, peekErr
		}
		final := peekErr == io.EOF
		// Start the shifted pass with a half-step. Keep the rest of the
		// first buffer for the next call, including both sides of the cut.
		advance, limit := step, size
		if shift && offset == 0 && size > 2*overlap*bytesPerMS {
			advance = (size/bytesPerMS - overlap) / 2
			limit = (advance + overlap) * bytesPerMS
			final = false
		}
		batch, err := infer(buf[:limit])
		if errors.Is(err, errIncomplete) && limit > 4000*bytesPerMS {
			// Discard partial results. Retry just this buffer in <=15s
			// windows, then halve stubborn sections down to about 4s.
			const retryOverlap = 1000
			ms := (limit + bytesPerMS - 1) / bytesPerMS
			retryStep := min(14000, (ms-retryOverlap+1)/2)
			fmt.Fprintf(os.Stderr, "Incomplete transcript at %s. Retrying in shorter sections…\n", timestamp(base+offset))
			batch, err = chunks(bytes.NewReader(buf[:limit]), retryStep, retryOverlap, false, base+offset, infer)
			if err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, fmt.Errorf("transcribe at %s: %w", timestamp(base+offset), err)
		} else {
			fmt.Fprintf(os.Stderr, "Analyzed through %s\n", timestamp(base+offset+int64(limit/bytesPerMS)))
		}
		for _, w := range batch {
			midpoint := (w.start + w.end) / 2
			if (offset > 0 && midpoint < int64(overlap/2)) || (!final && midpoint >= int64(advance+overlap/2)) {
				continue
			}
			w.start += offset
			w.end += offset
			words = append(words, w)
		}
		if final {
			break
		}
		carry = copy(buf, buf[advance*bytesPerMS:size])
		offset += int64(advance)
	}
	return words, nil
}

func (p pipeline) runRecognizer(ctx context.Context, audio []byte, cpu bool) ([]byte, error) {
	args := []string{p.model}
	if cpu {
		args = append(args, "--cpu")
	}
	cmd := exec.CommandContext(ctx, p.recognize, args...)
	cmd.Stdin = bytes.NewReader(audio)
	data, err := cmd.Output()
	if err == nil {
		return data, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return nil, err
	}
	if exit.ExitCode() == 3 { // native/recognize.cpp
		return nil, errIncomplete
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && !cpu && status.Signal() == syscall.SIGABRT {
		fmt.Fprintln(os.Stderr, "Recognizer aborted. Retrying this section on CPU…")
		return p.runRecognizer(ctx, audio, true)
	}
	// Omit Metal initialization logs and backtraces from the CLI error.
	var detail string
	for line := range strings.SplitSeq(strings.TrimSpace(string(exit.Stderr)), "\n") {
		detail = line
		if strings.HasPrefix(line, "transcribe.cpp:") || strings.Contains(line, "GGML_ASSERT") {
			break
		}
	}
	if detail != "" {
		return nil, fmt.Errorf("%w: %.300s", err, detail)
	}
	return nil, err
}

func (p pipeline) infer(ctx context.Context, audio []byte) ([]word, error) {
	data, err := p.runRecognizer(ctx, audio, false)
	if err != nil {
		return nil, err
	}
	var words []word
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		cols := strings.SplitN(line, "\t", 3)
		if len(cols) != 3 {
			return nil, errors.New("invalid recognition output")
		}
		start, e1 := strconv.ParseInt(cols[0], 10, 64)
		end, e2 := strconv.ParseInt(cols[1], 10, 64)
		if e1 != nil || e2 != nil || start < 0 || end < start || end > int64(len(audio)/bytesPerMS)+100 || end == 0 {
			return nil, errors.New("invalid word timing")
		}
		words = append(words, word{span{start, max(start+1, end)}, cols[2]})
	}
	return words, nil
}

// Keep individual expressions shallow for movies with many matches. Feeding
// the filter via a file also avoids the operating system's argument size limit.
func muteFilter(windows []span) string {
	var filter strings.Builder
	filter.WriteString("asetnsamples=n=256:p=0")
	for i, w := range windows {
		if i%50 == 0 {
			filter.WriteString(",volume=0:enable='")
		} else {
			filter.WriteByte('+')
		}
		fmt.Fprintf(&filter, "between(t,%.3f,%.3f)", float64(w.start)/1000, float64(w.end)/1000)
		if i%50 == 49 || i == len(windows)-1 {
			filter.WriteByte('\'')
		}
	}
	return filter.String()
}

func (movie movieInfo) muxOptions(dst string) []string {
	switch strings.ToLower(filepath.Ext(dst)) {
	case ".mp4", ".m4v", ".mov", ".3gp", ".3g2", ".m4a", ".m4b":
	default:
		return nil
	}

	var args []string
	if len(movie.Chapters) > 0 {
		// FFmpeg's automatic movie clock can overflow a signed 32-bit
		// chapter duration. This clock does not change audio or video rates.
		args = append(args, "-movie_timescale", "1000")
	}
	subtitle := 0
	for _, stream := range movie.Streams {
		switch stream.Type {
		case "data":
			// -map_chapters regenerates QuickTime chapter tracks. Mapping
			// the raw text stream too creates a bogus extra data track.
			if len(movie.Chapters) > 0 && stream.Codec == "bin_data" && stream.Tag == "text" {
				args = append(args, "-map", "-0:"+strconv.Itoa(stream.Index))
			}
		case "subtitle":
			if stream.Codec == "mov_text" {
				// A two-byte tx3g sample is just a zero-length text field.
				// Let the MOV muxer regenerate these gap markers from cue
				// durations, avoiding duplicate DTS without relaxing -xerror.
				args = append(args, "-bsf:s:"+strconv.Itoa(subtitle), "noise=drop='eq(size,2)'")
			}
			subtitle++
		}
	}
	return args
}

func (p pipeline) render(ctx context.Context, src, dst string, movie movieInfo, windows []span) error {
	dir, err := os.MkdirTemp(filepath.Dir(dst), ".cleanr-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, "movie"+filepath.Ext(dst))
	if len(windows) == 0 {
		// Copy bytes directly to preserve even streams that cannot be remuxed.
		if err = copyMovie(ctx, src, tmp); err != nil {
			return err
		}
	} else {
		script := filepath.Join(dir, "mute.txt")
		if err = os.WriteFile(script, []byte(muteFilter(windows)), 0600); err != nil {
			return err
		}
		spec := ":a:" + strconv.Itoa(movie.index)
		args := []string{"-nostdin", "-v", "error", "-xerror", "-i", src, "-map", "0"}
		args = append(args, movie.muxOptions(dst)...)
		args = append(args, "-map_metadata", "0", "-map_chapters", "0", "-c", "copy", "-/filter"+spec, script,
			"-c"+spec, "aac", "-b"+spec, "320k", tmp)
		cmd := exec.CommandContext(ctx, p.ffmpeg, args...)
		cmd.Stderr = os.Stderr
		if err = cmd.Run(); err != nil {
			return fmt.Errorf("render: %w", err)
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// Publish only a complete file. Link fails atomically if another run won.
	if err = os.Link(tmp, dst); err != nil {
		return fmt.Errorf("publish clean copy: %w", err)
	}
	return nil
}

func copyMovie(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	for err == nil && ctx.Err() == nil {
		_, err = io.CopyN(out, in, 8<<20)
	}
	if err == io.EOF {
		err = nil
	}
	return errors.Join(err, ctx.Err(), out.Close())
}
