//go:build gb35114

// Command svacprobe inspects one bounded offline SVAC sample. It never
// connects to a device, requests keys, decodes pictures or writes video.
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
	if opt.format == "ps" {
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
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "svacprobe: read the sample from stdin")
		os.Exit(2)
	}
	r, err := probe(os.Stdin, opt)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(r)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "svacprobe:", err)
		os.Exit(1)
	}
}
