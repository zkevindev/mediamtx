//go:build gb35114

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/emmansun/gmsm/sm3"

	"github.com/bluenviron/mediamtx/demo/gb28181/internal/pscapture"
)

// A marker is a capture boundary, not proof of a complete picture or GOP.
// Accept only the same self-contained lab groups as the offline inspector.
func probeLive(opt options, api, stream string, samples, markers int, timeout time.Duration, out io.Writer) error {
	if opt.format != "ps" || !opt.embedded || opt.layout != "nangbd" || opt.sigPath != "" || opt.keyPath == "" {
		return errors.New("-stream requires -format ps -embedded -security-layout nangbd -pubkey and excludes -signature")
	}
	pub, err := readPublicKey(opt.keyPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	enc := json.NewEncoder(out)
	return pscapture.WithStream(ctx, strings.TrimRight(api, "/"), stream, func(r *pscapture.Reader) error {
		var buf bytes.Buffer
		for i := range samples {
			buf.Reset()
			if _, e := r.Capture(&buf, markers, maxSample); e != nil {
				return fmt.Errorf("sample %d: %w", i+1, e)
			}
			result, e := checkSample(buf.Bytes(), opt, &verifier{key: pub, digest: sm3.New(), embedded: true})
			if e != nil {
				return fmt.Errorf("sample %d: %w", i+1, e)
			}
			if e = enc.Encode(struct {
				Sample int `json:"sample"`
				report
			}{i + 1, result}); e != nil {
				return e
			}
		}
		return nil
	})
}
