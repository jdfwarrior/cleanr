package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const suffix = " {edition-Clean}"
const modelName = "cohere-transcribe-2.0-nano-Q8_0.gguf"

var version = "dev"

//go:embed bundle
var assets embed.FS

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "cleanr:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("cleanr", flag.ContinueOnError)
	dry := flags.Bool("dry-run", false, "show mute intervals without writing a movie")
	thorough := flags.Bool("thorough", false, "rescan with shifted boundaries and the front-center channel when available")
	path := flags.String("words", "", "replace the built-in list with a text file")
	pad := flags.Int64("padding", 200, "milliseconds to mute on either side of each match (0–5000)")
	audio := flags.Int("audio", -1, "zero-based audio track index (default prefers English)")
	show := flags.Bool("version", false, "print the version")
	licenses := flags.Bool("licenses", false, "show bundled third-party notices")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: cleanr [options] MOVIE\n\nMute English profanity locally and save a separate {edition-Clean} copy.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *show {
		fmt.Println(version)
		return nil
	}
	if *licenses {
		data, err := assets.ReadFile("bundle/NOTICES.txt")
		if err != nil {
			return errors.New("no bundled dependencies in this build")
		}
		_, err = os.Stdout.Write(data)
		return err
	}
	if flags.NArg() != 1 {
		flags.Usage()
		return errors.New("provide one movie path after the options")
	}
	if *pad < 0 || *pad > 5000 || *audio < -1 {
		return errors.New("invalid padding or audio index")
	}
	src, err := filepath.Abs(flags.Arg(0))
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular movie file")
	}
	dst, err := destination(src)
	if err != nil {
		return err
	}
	if !*dry {
		if _, err = os.Lstat(dst); err == nil {
			return fmt.Errorf("output already exists: %s", dst)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	list, err := loadWords(*path)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "cleanr-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err = unpack(tmp); err != nil {
		return err
	}
	app := pipeline{filepath.Join(tmp, "ffmpeg"), filepath.Join(tmp, "ffprobe"), filepath.Join(tmp, "recognize"), filepath.Join(tmp, modelName)}
	movie, err := app.probe(ctx, src, *audio)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Scanning audio track %d with Cohere Transcribe 2 Nano…\n", movie.index)
	windows, err := app.analyze(ctx, src, movie.selectedTrack, list, *pad, *thorough)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d mute intervals\n", len(windows))
	if *dry {
		for _, w := range windows {
			fmt.Printf("%s – %s\n", timestamp(w.start), timestamp(w.end))
		}
		return nil
	}
	fmt.Fprintln(os.Stderr, "Writing clean copy…")
	if err = app.render(ctx, src, dst, movie, windows); err != nil {
		return err
	}
	fmt.Println(dst)
	return nil
}

func timestamp(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

func destination(src string) (string, error) {
	ext := filepath.Ext(src)
	stem := strings.TrimSuffix(src, ext)
	if len(ext) < 2 || filepath.Base(src) == ext {
		return "", errors.New("movie needs a filename and extension")
	}
	if strings.HasSuffix(strings.ToLower(stem), strings.ToLower(suffix)) {
		return "", errors.New("input is already a clean edition")
	}
	return stem + suffix + ext, nil
}

// Use a fresh private directory so concurrent invocations never share writable executables.
func unpack(dir string) error {
	for _, name := range []string{"ffmpeg", "ffprobe", "recognize", modelName} {
		src, err := assets.Open("bundle/" + name)
		if err != nil {
			return fmt.Errorf("%s missing from executable, run make build", name)
		}
		mode := os.FileMode(0700)
		if name == modelName {
			mode = 0600
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err == nil {
			_, err = io.Copy(f, src)
			err = errors.Join(err, f.Close())
		}
		src.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
