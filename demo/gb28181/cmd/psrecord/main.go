//go:build gb35114

// Command psrecord captures a bounded sample of an existing PS passthrough
// path via a temporary loopback cascade. It never requests device credentials.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bluenviron/mediamtx/demo/gb28181/internal/pscapture"
)

const maxBytes = 32 << 20

func record(ctx context.Context, api, stream, out string, markers int) (int, error) {
	if _, err := os.Lstat(out); err == nil {
		return 0, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".psrecord-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	var n int
	err = pscapture.WithStream(ctx, api, stream, func(r *pscapture.Reader) error {
		var captureErr error
		n, captureErr = r.Capture(tmp, markers, maxBytes)
		return captureErr
	})
	if err != nil {
		return 0, err
	}
	if err = tmp.Close(); err != nil {
		return 0, err
	}
	// Publish only a complete capture, without overwriting an existing file.
	return n, os.Link(tmp.Name(), out)
}

func main() {
	api := flag.String("mtx", "http://127.0.0.1:9997", "local MediaMTX Control API")
	stream := flag.String("stream", "", "online PS passthrough path")
	out := flag.String("out", "", "new .ps output file, max 32 MiB")
	markers := flag.Int("markers", 1, "stop after this many RTP markers")
	timeout := flag.Duration("timeout", 15*time.Second, "overall deadline")
	flag.Parse()
	if flag.NArg() != 0 || *stream == "" || *out == "" || *markers < 1 || *timeout <= 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	n, err := record(ctx, strings.TrimRight(*api, "/"), *stream, *out, *markers)
	if err != nil {
		fmt.Fprintln(os.Stderr, "psrecord:", err)
		os.Exit(1)
	}
	fmt.Printf("recorded %d PS bytes\n", n)
}
