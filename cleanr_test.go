package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDestination(t *testing.T) {
	got, err := destination("/Movies/One.Two (2025).MP4")
	if err != nil || got != "/Movies/One.Two (2025) {edition-Clean}.MP4" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{got, "Movie {edition-clean}.mkv", "film", ".mp4", "film."} {
		if _, err := destination(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestMatch(t *testing.T) {
	list, err := loadWords("")
	if err != nil {
		t.Fatal(err)
	}
	got := list.matches([]word{
		{span{20, 100}, "Hell!"}, {span{340, 450}, "DAMN"},
		{span{1000, 1300}, "class"}, {span{1500, 1700}, "shell"},
		{span{1710, 1800}, "He’ll"},
		{span{2000, 2200}, "son-of"}, {span{2230, 2300}, "a"}, {span{2360, 2700}, "Bitch."},
		{span{4000, 4100}, "FUCKIN’"},
	}, 200)
	want := []span{{0, 650}, {1800, 2900}, {3800, 4300}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	path := filepath.Join(t.TempDir(), "words")
	if err := os.WriteFile(path, []byte("# test\ncan't wait # phrase\n"), 0600); err != nil {
		t.Fatal(err)
	}
	list, err = loadWords(path)
	if err != nil {
		t.Fatal(err)
	}
	got = list.matches([]word{{span{0, 50}, "hell"}, {span{100, 200}, "can’t"}, {span{1300, 1400}, "wait"}, {span{2000, 2100}, "can't"}, {span{2200, 2300}, "wait"}}, 0)
	if !reflect.DeepEqual(got, []span{{2000, 2300}}) {
		t.Fatal(got)
	}
}

func TestChunks(t *testing.T) {
	calls := 0
	got, err := chunks(bytes.NewReader(make([]byte, 220*bytesPerMS)), 100, 20, func(audio []byte) ([]word, error) {
		calls++
		if len(audio) != 120*bytesPerMS {
			t.Fatal(len(audio))
		}
		return []word{{span{1, 5}, "one"}, {span{13, 18}, "two"}, {span{101, 105}, "one"}, {span{113, 118}, "two"}}, nil
	})
	if err != nil || calls != 2 || len(got) != 6 || got[3].start != 113 || got[5].end != 218 {
		t.Fatal(got, calls, err)
	}
	failure := errors.New("failed")
	_, err = chunks(bytes.NewReader(make([]byte, 150*bytesPerMS)), 100, 20, func([]byte) ([]word, error) { return nil, failure })
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestTrack(t *testing.T) {
	tracks := make([]audioTrack, 3)
	tracks[0].Tags.Language = "fra"
	tracks[0].Disposition.Default = 1
	tracks[2].Tags.Language = "eng"
	for _, tc := range []struct{ n, index, want int }{{3, -1, 2}, {2, -1, 1}, {3, 0, 0}, {1, -1, -1}, {0, -1, -1}, {3, 3, -1}} {
		track, err := chooseTrack(tracks[:tc.n], tc.index)
		if tc.want < 0 && err == nil || tc.want >= 0 && (err != nil || track != tc.want) {
			t.Fatal(tc, track, err)
		}
	}
}

func ff(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("ffmpeg", append([]string{"-nostdin", "-v", "error"}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(args, err)
	}
	return out
}

func TestMovie(t *testing.T) {
	for _, tool := range []string{"ffprobe", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	src := filepath.Join(dir, "A movie's test.mp4")
	dst, _ := destination(src)
	sub := filepath.Join(dir, "caption.srt")
	if err := os.WriteFile(sub, []byte("1\n00:00:00,000 --> 00:00:01,500\nTest\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ff(t, "-f", "lavfi", "-i", "color=s=96x64:d=3", "-f", "lavfi", "-i", "sine=duration=3",
		"-itsoffset", "0.5", "-f", "lavfi", "-i", "sine=frequency=900:duration=2.5", "-i", sub,
		"-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s", "-c:v", "mpeg4", "-c:a", "aac", "-c:s", "mov_text",
		"-metadata:s:a:0", "language=fra", "-metadata:s:a:1", "language=eng", src)
	orig, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	// Test only the model boundary with a controlled timed response.
	helper := filepath.Join(dir, "recognize")
	if err := os.WriteFile(helper, []byte(`#!/bin/sh
cat > "$1"
printf '1050\t1450\tHell!\n'
`), 0700); err != nil {
		t.Fatal(err)
	}
	p := pipeline{"ffmpeg", "ffprobe", helper, filepath.Join(dir, "pcm")}
	idx, err := p.probe(ctx, src, -1)
	if err != nil || idx != 1 {
		t.Fatal(idx, err)
	}
	words, err := p.scan(ctx, src, idx)
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := os.ReadFile(p.model)
	if err != nil || len(pcm) < 2900*bytesPerMS || len(pcm) > 3100*bytesPerMS {
		t.Fatal("wrong audio duration", len(pcm), err)
	}
	checkSound(t, pcm, 100, false)
	checkSound(t, pcm, 800, true)
	list, _ := loadWords("")
	windows := list.matches(words, 100)
	for i := 0; i < 130; i++ {
		windows = append(windows, span{int64(5000 + 100*i), int64(5050 + 100*i)})
	}
	if err = p.render(ctx, src, dst, idx, windows); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []string{"0:v", "0:a:0", "0:s"} {
		packets := func(path string) []byte { return ff(t, "-i", path, "-map", stream, "-c", "copy", "-f", "data", "-") }
		if !bytes.Equal(packets(src), packets(dst)) {
			t.Errorf("changed %s", stream)
		}
	}
	cleaned := ff(t, "-i", dst, "-map", "0:a:1", "-af", "aresample=16000:async=1:first_pts=0", "-ac", "1", "-f", "f32le", "-")
	checkSound(t, cleaned, 100, false)
	checkSound(t, cleaned, 700, true)
	checkSound(t, cleaned, 1150, false)
	checkSound(t, cleaned, 1800, true)
	if err = p.render(ctx, src, dst, 1, nil); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote existing movie", err)
	}
	untouched := filepath.Join(dir, "unmodified.mp4")
	if err = p.render(ctx, src, untouched, 1, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{src, untouched} {
		if data, err := os.ReadFile(name); err != nil || !bytes.Equal(orig, data) {
			t.Fatal(name, err)
		}
	}
	if err := run(ctx, []string{src}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, ".cleanr-*")); len(files) > 0 {
		t.Fatal(files)
	}
}

func checkSound(t *testing.T, pcm []byte, ms int, want bool) {
	t.Helper()
	peak := 0.0
	for off := ms * bytesPerMS; off < (ms+100)*bytesPerMS; off += 4 {
		v := math.Float32frombits(binary.LittleEndian.Uint32(pcm[off:]))
		peak = max(peak, math.Abs(float64(v)))
	}
	if want && peak < 0.01 || !want && peak > 0.0001 {
		t.Errorf("at %d ms, peak %g, want audible = %v", ms, peak, want)
	}
}
