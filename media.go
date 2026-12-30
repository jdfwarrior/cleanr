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
	"strconv"
	"strings"
)

type pipeline struct{ ffmpeg, ffprobe, recognize, model string }

type audioTrack struct {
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

func (p pipeline) probe(ctx context.Context, src string, index int) (int, error) {
	cmd := exec.CommandContext(ctx, p.ffprobe, "-v", "error", "-select_streams", "a", "-show_entries", "stream_tags=language:stream_disposition=default", "-of", "json", src)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("probe movie: %w", err)
	}
	var probe struct{ Streams []audioTrack }
	if err = json.Unmarshal(data, &probe); err != nil {
		return 0, err
	}
	return chooseTrack(probe.Streams, index)
}

// Stream mono float PCM. Fill initial delay and timestamp gaps so word times
// use the same zero point as the FFmpeg render, even with late-starting audio.
func (p pipeline) scan(ctx context.Context, src string, track int) ([]word, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.ffmpeg, "-nostdin", "-v", "error", "-xerror", "-i", src, "-map", fmt.Sprintf("0:a:%d", track),
		"-af", "aresample=16000:async=1:first_pts=0", "-ac", "1", "-f", "f32le", "pipe:1")
	cmd.Stderr = os.Stderr
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	words, scanErr := chunks(stream, 240000, 2000, func(audio []byte) ([]word, error) {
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

// The engine splits long input internally. Bound memory for full-length movies
// and give both passes context around each cut. Split ownership at the midpoint.
func chunks(r io.Reader, step, overlap int, infer func([]byte) ([]word, error)) ([]word, error) {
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
		batch, err := infer(buf[:size])
		if err != nil {
			return nil, fmt.Errorf("transcribe at %s: %w", timestamp(offset), err)
		}
		for _, w := range batch {
			midpoint := (w.start + w.end) / 2
			if (offset > 0 && midpoint < int64(overlap/2)) || (!final && midpoint >= int64(step+overlap/2)) {
				continue
			}
			w.start += offset
			w.end += offset
			words = append(words, w)
		}
		fmt.Fprintf(os.Stderr, "Analyzed through %s\n", timestamp(offset+int64(size/bytesPerMS)))
		if final {
			break
		}
		carry = copy(buf, buf[step*bytesPerMS:])
		offset += int64(step)
	}
	return words, nil
}

func (p pipeline) infer(ctx context.Context, audio []byte) ([]word, error) {
	cmd := exec.CommandContext(ctx, p.recognize, p.model)
	cmd.Stdin = bytes.NewReader(audio)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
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

func (p pipeline) render(ctx context.Context, src, dst string, track int, windows []span) error {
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
		spec := ":a:" + strconv.Itoa(track)
		cmd := exec.CommandContext(ctx, p.ffmpeg, "-nostdin", "-v", "error", "-xerror", "-i", src,
			"-map", "0", "-map_metadata", "0", "-map_chapters", "0", "-c", "copy", "-/filter"+spec, script,
			"-c"+spec, "aac", "-b"+spec, "320k", tmp)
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
