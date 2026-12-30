//go:build gb35114

// Command svacprobe inspects bounded SVAC samples from stdin or a local
// PS passthrough path. It never contacts a device or writes video.
package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/sm3"
	"github.com/emmansun/gmsm/smx509"
)

const maxSample = 32 << 20

func readLimited(in io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("input exceeds %d bytes", limit)
	}
	return b, nil
}

func readFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readLimited(f, limit)
}

// The public key must come from a separate file, never from the stream.
func readPublicKey(keyPath string) (*ecdsa.PublicKey, error) {
	b, err := readFile(keyPath, 4096)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "PUBLIC KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("expected a single PEM public key")
	}
	key, err := smx509.ParsePKIXPublicKey(block.Bytes)
	pub, ok := key.(*ecdsa.PublicKey)
	if err != nil || !ok || !sm2.IsSM2PublicKey(pub) {
		return nil, errors.New("expected an SM2 public key")
	}
	return pub, nil
}

type options struct {
	format, keyPath, sigPath, layout string
	vectorPath                       string
	embedded                         bool
}

func probe(in io.Reader, opt options) (report, error) {
	if opt.format != "ps" && opt.format != "es" {
		return report{}, errors.New("expected -format ps or es")
	}
	if opt.embedded && (opt.layout != "nangbd" || opt.sigPath != "" || opt.keyPath == "") {
		return report{}, errors.New("-embedded requires -security-layout nangbd and -pubkey, and excludes -signature")
	}
	var check *verifier
	if opt.keyPath != "" || opt.sigPath != "" {
		if opt.keyPath == "" || (!opt.embedded && opt.sigPath == "") {
			return report{}, errors.New("provide -pubkey and either -signature or -embedded")
		}
		pub, err := readPublicKey(opt.keyPath)
		if err != nil {
			return report{}, err
		}
		check = &verifier{key: pub, digest: sm3.New(), embedded: opt.embedded}
	}
	es, err := readLimited(in, maxSample)
	if err != nil {
		return report{}, err
	}
	return checkSample(es, opt, check)
}

func checkSample(es []byte, opt options, check *verifier) (report, error) {
	if opt.vectorPath != "" && !opt.embedded {
		return report{}, errors.New("-lab-ofb-vector requires -embedded")
	}
	if opt.format == "ps" {
		var err error
		es, err = extractPS(es)
		if err != nil {
			return report{}, err
		}
	}
	r, err := inspect(es, check, opt.layout)
	if err != nil {
		return report{}, err
	}
	if opt.embedded {
		if check.params != nil || r.AuthenticationData == 0 {
			return report{}, errors.New("missing final embedded signature")
		}
		r.EmbeddedSignaturesMatched = r.AuthenticationData
		if opt.vectorPath != "" {
			if r.VideoSlices != 1 || r.EncryptedSlices != 1 || r.Security.Parameters[0].EncryptionType != 1 {
				return report{}, errors.New("expected one encrypted lab slice")
			}
			if err = compareLabVector(check.encryptedSlice, opt.vectorPath); err != nil {
				return report{}, err
			}
			r.LabPlaintextMatched = true
		}
	} else if check != nil {
		sig, err := readFile(opt.sigPath, 256)
		if err != nil {
			return report{}, err
		}
		if !check.matches(bytes.TrimSpace(sig)) {
			return report{}, errors.New("detached SM2 signature mismatch or invalid Base64 DER")
		}
		r.DetachedSignatureMatched = true
	}
	return r, nil
}

func main() {
	var opt options
	flag.StringVar(&opt.format, "format", "ps", "stdin format: MPEG-2 PS (ps) or SVAC 2.0 byte stream (es), max 32 MiB")
	flag.StringVar(&opt.keyPath, "pubkey", "", "independently supplied SM2 public key PEM for lab vectors")
	flag.StringVar(&opt.sigPath, "signature", "", "file containing a detached Base64 DER signature for one group")
	flag.StringVar(&opt.layout, "security-layout", "", "optional experimental field layout: nangbd (non-spatial)")
	flag.BoolVar(&opt.embedded, "embedded", false, "check embedded signatures in self-contained single-slice lab groups")
	flag.StringVar(&opt.vectorPath, "lab-ofb-vector", "", "compare one signed test slice against a local SM4-OFB reference vector")
	api := flag.String("mtx", "http://127.0.0.1:9997", "local MediaMTX Control API")
	stream := flag.String("stream", "", "check embedded signatures on an online PS passthrough path")
	samples := flag.Int("samples", 1, "number of self-contained PS samples to check on the live path")
	markers := flag.Int("markers", 1, "number of consecutive RTP markers per live sample")
	timeout := flag.Duration("timeout", 15*time.Second, "overall live capture deadline")
	flag.Parse()
	if flag.NArg() != 0 || *samples < 1 || *markers < 1 || *timeout <= 0 ||
		(*stream == "" && (*samples != 1 || *markers != 1)) {
		flag.Usage()
		os.Exit(2)
	}
	var err error
	if *stream != "" {
		err = probeLive(opt, *api, *stream, *samples, *markers, *timeout, os.Stdout)
	} else {
		var r report
		r, err = probe(os.Stdin, opt)
		if err == nil {
			err = json.NewEncoder(os.Stdout).Encode(r)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "svacprobe:", err)
		os.Exit(1)
	}
}
