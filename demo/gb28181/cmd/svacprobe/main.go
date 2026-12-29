//go:build gb35114

// Command svacprobe inspects one bounded offline SVAC sample. It never
// connects to a device, requests keys, decodes pictures or writes video.
package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"hash"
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

// This checks a detached lab vector against an explicit public key. The
// key is never taken from the stream and no trust in a device is implied.
func checkSignature(keyPath, sigPath string, digest []byte) error {
	b, err := readFile(keyPath, 4096)
	if err != nil {
		return err
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "PUBLIC KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("expected a single PEM public key")
	}
	key, err := smx509.ParsePKIXPublicKey(block.Bytes)
	pub, ok := key.(*ecdsa.PublicKey)
	if err != nil || !ok || !sm2.IsSM2PublicKey(pub) {
		return errors.New("expected an SM2 public key")
	}
	b, err = readFile(sigPath, 256)
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(string(bytes.TrimSpace(b)))
	if err != nil || !sm2.VerifyASN1WithSM2(pub, nil, digest, sig) {
		return errors.New("detached SM2 signature mismatch or invalid Base64 DER")
	}
	return nil
}

func probe(in io.Reader, format, keyPath, sigPath, layout string) (report, error) {
	var digest hash.Hash
	if keyPath != "" || sigPath != "" {
		if keyPath == "" || sigPath == "" {
			return report{}, errors.New("provide both -pubkey and -signature")
		}
		digest = sm3.New()
	}
	if format != "ps" && format != "es" {
		return report{}, errors.New("expected -format ps or es")
	}
	es, err := readLimited(in, maxSample)
	if err != nil {
		return report{}, err
	}
	if format == "ps" {
		es, err = extractPS(es)
		if err != nil {
			return report{}, err
		}
	}
	r, err := inspect(es, digest, layout)
	if err != nil {
		return report{}, err
	}
	if digest != nil {
		if err = checkSignature(keyPath, sigPath, digest.Sum(nil)); err != nil {
			return report{}, err
		}
		r.DetachedSignatureMatched = true
	}
	return r, nil
}

func main() {
	format := flag.String("format", "ps", "stdin format: MPEG-2 PS (ps) or SVAC 2.0 byte stream (es), max 32 MiB")
	key := flag.String("pubkey", "", "SM2 public key PEM for a detached lab vector")
	sig := flag.String("signature", "", "file containing a Base64 DER signature for the selected group")
	layout := flag.String("security-layout", "", "optional experimental field layout: nangbd (non-spatial)")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "svacprobe: read the sample from stdin")
		os.Exit(2)
	}
	r, err := probe(os.Stdin, *format, *key, *sig, *layout)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(r)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "svacprobe:", err)
		os.Exit(1)
	}
}
