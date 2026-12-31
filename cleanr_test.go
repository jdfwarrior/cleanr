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
	got, err := chunks(bytes.NewReader(make([]byte, 220*bytesPerMS)), 100, 20, false, 0, func(audio []byte) ([]word, error) {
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
	_, err = chunks(bytes.NewReader(make([]byte, 150*bytesPerMS)), 100, 20, false, 0, func([]byte) ([]word, error) { return nil, failure })
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestRetryIncompleteChunk(t *testing.T) {
	input := make([]byte, 57000*bytesPerMS)
	for ms := 0; ms < 57000; ms++ {
		binary.LittleEndian.PutUint32(input[ms*bytesPerMS:], uint32(ms))
	}
	var starts []int64
	got, err := chunks(bytes.NewReader(input), 28000, 1000, false, 0, func(audio []byte) ([]word, error) {
		start := int64(binary.LittleEndian.Uint32(audio))
		starts = append(starts, start)
		length := int64(len(audio) / bytesPerMS)
		if start == 28000 && length > 15000 {
			return []word{{span{800, 900}, "partial"}}, errIncomplete
		}
		var result []word
		for _, pos := range []int64{100, 28500, 42500, 56900} {
			if local := pos - start; local >= 0 && local < length {
				result = append(result, word{span{local - 1, local + 1}, "test"})
			}
		}
		return result, nil
	})
	want := []word{{span{99, 101}, "test"}, {span{28499, 28501}, "test"},
		{span{42499, 42501}, "test"}, {span{56899, 56901}, "test"}}
	if err != nil || !reflect.DeepEqual(starts, []int64{0, 28000, 28000, 42000}) || !reflect.DeepEqual(got, want) {
		t.Fatal(got, starts, err)
	}
}

func TestRetryLimit(t *testing.T) {
	var lengths []int
	input := make([]byte, 29000*bytesPerMS)
	got, err := chunks(bytes.NewReader(input), 28000, 1000, false, 1440000, func(audio []byte) ([]word, error) {
		lengths = append(lengths, len(audio)/bytesPerMS)
		if len(lengths) == 2 {
			return []word{{span{100, 200}, "earlier"}}, nil
		}
		return nil, errIncomplete
	})
	if got != nil || !errors.Is(err, errIncomplete) || !strings.Contains(err.Error(), "00:24:14.000") ||
		!reflect.DeepEqual(lengths, []int{29000, 15000, 15000, 8000, 4500, 2750}) {
		t.Fatal(got, lengths, err)
	}
}

func TestRecognizerErrors(t *testing.T) {
	p := pipeline{recognize: filepath.Join(t.TempDir(), "recognize")}
	script := `#!/bin/sh
cat >/dev/null
echo "initialization noise" >&2
echo "transcribe.cpp: recognition failed" >&2
printf '1\\t2\\tpartial\\n'
exit "$1"
`
	if err := os.WriteFile(p.recognize, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p.model = "3"
	if got, err := p.infer(t.Context(), make([]byte, bytesPerMS*100)); got != nil || !errors.Is(err, errIncomplete) {
		t.Fatal(got, err)
	}
	p.model = "1"
	_, err := p.infer(t.Context(), make([]byte, bytesPerMS*100))
	if err == nil || err.Error() != "exit status 1: transcribe.cpp: recognition failed" {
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

func TestMP4SubtitleAndChapterTiming(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "timing.mp4")
	dst, _ := destination(src)
	sub := filepath.Join(dir, "test.srt")
	meta := filepath.Join(dir, "chapters.txt")
	if err := os.WriteFile(sub, []byte("1\n00:00:00,300 --> 00:00:01,400\nFirst\n\n2\n00:00:02,100 --> 00:00:02,700\nSecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Use a long chapter clock without generating 97 minutes of video.
	if err := os.WriteFile(meta, []byte(`;FFMETADATA1
[CHAPTER]
TIMEBASE=1/1000
START=0
END=5513091
title=Scene 01
[CHAPTER]
TIMEBASE=1/1000
START=5513091
END=5852388
title=Scene 02
`), 0600); err != nil {
		t.Fatal(err)
	}
	ff(t, "-f", "lavfi", "-i", "color=s=96x64:d=3", "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=3",
		"-i", sub, "-f", "ffmetadata", "-i", meta, "-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-map_chapters", "3", "-movie_timescale", "1000", "-video_track_timescale", "90000",
		"-c:v", "mpeg4", "-c:a", "aac", "-c:s", "mov_text", src)

	// Set the first empty subtitle's duration to zero in the MP4 sample
	// table. Both it and the first real caption now have DTS zero.
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	marker := binary.BigEndian.AppendUint32([]byte{0, 0, 0, 1}, 300000)
	pos := bytes.Index(data, marker)
	if pos < 12 || string(data[pos-12:pos-8]) != "stts" {
		t.Fatal("missing initial 300 ms subtitle gap")
	}
	binary.BigEndian.PutUint32(data[pos+4:], 0)
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	p := pipeline{ffmpeg: "ffmpeg", ffprobe: "ffprobe"}
	movie, err := p.probe(ctx, src, -1)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.render(ctx, src, dst, movie, []span{{500, 750}}); err != nil {
		t.Fatal(err)
	}
	cues := func(path string) []byte { return ff(t, "-i", path, "-map", "0:s", "-f", "srt", "-") }
	if got := cues(dst); !bytes.Equal(got, cues(src)) || !bytes.Contains(got, []byte("Second")) {
		t.Fatalf("subtitle cues changed: %s", got)
	}
	metadata := func(path string) string {
		out, err := exec.Command("ffprobe", "-v", "error", "-of", "compact", "-show_entries",
			"stream=codec_tag_string:chapter=start_time,end_time:chapter_tags=title", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := metadata(dst); got != metadata(src) || !strings.Contains(got, "end_time=5513.091000") {
		t.Fatalf("chapter times or tracks changed: %s", got)
	}
}

func TestMuxOptionsScope(t *testing.T) {
	movie := movieInfo{Streams: []mediaStream{
		{Type: "subtitle", Codec: "dvd_subtitle"},
		{Type: "subtitle", Codec: "mov_text"},
		{Index: 2, Type: "data", Codec: "bin_data", Tag: "text"},
		{Index: 3, Type: "data", Codec: "bin_data", Tag: "gpmd"},
	}}
	if got := movie.muxOptions("test.mkv"); len(got) != 0 {
		t.Fatal(got)
	}
	if got := movie.muxOptions("test.MP4"); len(got) != 2 || got[0] != "-bsf:s:1" {
		t.Fatal(got)
	}
	movie.Chapters = []struct{}{{}}
	if got := strings.Join(movie.muxOptions("test.mov"), " "); !strings.Contains(got, "-map -0:2") || strings.Contains(got, "-0:3") {
		t.Fatal(got)
	}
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
	movie, err := p.probe(ctx, src, -1)
	idx := movie.index
	if err != nil || idx != 1 {
		t.Fatal(idx, err)
	}
	words, err := p.scan(ctx, src, idx, downmix)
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
	if err = p.render(ctx, src, dst, movie, windows); err != nil {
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
	if err = p.render(ctx, src, dst, movie, nil); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote existing movie", err)
	}
	untouched := filepath.Join(dir, "unmodified.mp4")
	if err = p.render(ctx, src, untouched, movie, nil); err != nil {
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

func TestShiftedChunks(t *testing.T) {
	// Each millisecond has a unique marker. Verify both audio alignment and
	// ownership of a word exactly at the midpoint of each overlap.
	input := make([]byte, 230*bytesPerMS)
	for i := range input {
		input[i] = byte(i / bytesPerMS)
	}
	var starts, lengths []int
	got, err := chunks(bytes.NewReader(input), 100, 20, true, 0, func(audio []byte) ([]word, error) {
		start := int(audio[0])
		starts = append(starts, start)
		lengths = append(lengths, len(audio)/bytesPerMS)
		if !bytes.Equal(audio, input[start*bytesPerMS:start*bytesPerMS+len(audio)]) {
			t.Fatal("audio changed")
		}
		var result []word
		for _, pos := range []int{5, 60, 160, 225} {
			if local := pos - start; local >= 1 && local < len(audio)/bytesPerMS {
				result = append(result, word{span{int64(local - 1), int64(local + 1)}, "test"})
			}
		}
		return result, nil
	})
	if err != nil || !reflect.DeepEqual(starts, []int{0, 50, 150}) || !reflect.DeepEqual(lengths, []int{70, 120, 80}) {
		t.Fatal(starts, lengths, err)
	}
	want := []word{{span{4, 6}, "test"}, {span{59, 61}, "test"}, {span{159, 161}, "test"}, {span{224, 226}, "test"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestThorough(t *testing.T) {
	for _, tool := range []string{"ffprobe", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	src := filepath.Join(dir, "surround.wav")
	// Only the left speaker has audio. Isolating the center must yield silence.
	ff(t, "-f", "lavfi", "-i", "sine=sample_rate=16000:duration=6", "-af", "pan=5.1|FL=c0", src)
	helper := filepath.Join(dir, "recognize")
	if err := os.WriteFile(helper, []byte(`#!/bin/sh
n=1
while test -f "$1.$n"; do n=$((n+1)); done
cat > "$1.$n"
case "$n" in
  1) printf '100\t250\tHell\n400\t500\tstay\n' ;;
  2) printf '550\t620\tcalm\n1200\t1500\tDamn!\n' ;;
  3) printf '90\t240\thell\n' ;;
  4) printf '2000\t2200\tdamn\n' ;;
  *) exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	p := pipeline{"ffmpeg", "ffprobe", helper, filepath.Join(dir, "pcm")}
	movie, err := p.probe(ctx, src, -1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		layout   string
		channels int
		want     bool
	}{
		{"mono", 1, false}, {"stereo", 2, false}, {"2.1", 3, false},
		{"3.0(back)", 3, false}, {"quad", 4, false}, {"5.1(side)", 6, true},
		{"7.1", 8, true}, {"", 6, false}, {"3.0", 3, true},
	} {
		testTrack := selectedTrack{audioTrack: audioTrack{Layout: tc.layout, Channels: tc.channels}}
		if got, err := p.hasCenter(ctx, testTrack); err != nil || got != tc.want {
			t.Error(tc.layout, got, err)
		}
	}
	list, err := loadWords("")
	if err != nil {
		t.Fatal(err)
	}
	list["stay"] = [][]string{{"stay", "calm"}}
	got, err := p.analyze(ctx, src, movie.selectedTrack, list, 50, true)
	want := []span{{40, 300}, {1150, 1550}, {3950, 4250}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	for i, part := range []string{".1", ".2", ".3", ".4"} {
		pcm, err := os.ReadFile(p.model + part)
		if err != nil {
			t.Fatal(err)
		}
		length := 6000
		if i >= 2 {
			length = 4000
		}
		if len(pcm) != length*bytesPerMS {
			t.Fatalf("window %d has %d bytes", i, len(pcm))
		}
		checkSound(t, pcm, 100, i != 1)
	}
	p.model = filepath.Join(dir, "single")
	got, err = p.analyze(ctx, src, movie.selectedTrack, list, 50, false)
	if err != nil || !reflect.DeepEqual(got, []span{{50, 300}}) {
		t.Fatal(got, err)
	}
	if _, err := os.Stat(p.model + ".2"); !os.IsNotExist(err) {
		t.Fatal("default ran additional pass")
	}
}
