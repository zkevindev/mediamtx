//go:build gb35114

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/sm3"
	"github.com/emmansun/gmsm/smx509"
)

func TestEmbeddedSignatures(t *testing.T) {
	key, err := sm2.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := smx509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(t.TempDir(), "key.pem")
	if err = os.WriteFile(pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	opt := options{format: "es", layout: "nangbd", keyPath: pub, embedded: true}
	join := func(units ...[]byte) []byte { return bytes.Join(units, nil) }
	// Authentication only, 15 bits of parameters, two opaque camera
	// identifiers (39 bytes of ones) and the RBSP stop bit.
	params := append([]byte{0, 0, 1, 0xe4, 0x40, 1}, bytes.Repeat([]byte{0xff}, 39)...)
	slice := []byte{0, 0, 1, 0x85, 0x42, 0x80}
	sign := func(frame byte, b []byte) []byte {
		sum := sm3.Sum(b[3:])
		sig, signErr := key.Sign(rand.Reader, sum[:], sm2.DefaultSM2SignerOpts)
		if signErr != nil {
			t.Fatal(signErr)
		}
		data := base64.StdEncoding.EncodeToString(sig)
		return append([]byte{0, 0, 1, 0xa8, frame, byte(len(data) - 1)}, data...)
	}
	auth := sign(255, slice)
	group := join(params, slice, auth)
	second := []byte{0, 0, 1, 0x89, 0x77, 0x80}
	both := join(group, params, second, sign(0, second))
	for _, format := range []string{"ps", "es"} {
		sample := both
		if format == "ps" {
			sample = samplePS("svac", both)
		}
		opts := opt
		opts.format = format
		r, e := probe(bytes.NewReader(sample), opts)
		if e != nil || r.EmbeddedSignaturesMatched != 2 || r.DetachedSignatureMatched || r.MediaVerified {
			t.Fatalf("%s: report %+v, error %v", format, r, e)
		}
	}
	plain, err := probe(bytes.NewReader(group), options{format: "es", layout: "nangbd"})
	if err != nil || plain.EmbeddedSignaturesMatched != 0 || plain.MediaVerified {
		t.Fatalf("inspection enabled verification: %+v, %v", plain, err)
	}
	change := func(b []byte, i int, mask byte) []byte {
		c := bytes.Clone(b)
		c[i] ^= mask
		return c
	}
	for name, data := range map[string][]byte{
		"no parameters":          join(slice, auth),
		"no signature":           join(params, slice),
		"missing last signature": join(group, params, slice),
		"second group changed":   join(group, params, second, auth),
		"extra signature":        join(group, auth),
		"delayed signature":      join(params, slice, params, slice, auth, auth),
		"multi-slice":            join(params, slice, slice, auth),
		"extra slice":            join(group, slice),
		"unmarked extension":     join(params, []byte{0, 0, 1, 0x94, 0x80}, slice, auth),
		"marked signature":       join(params, slice, change(auth, 3, 1)),
		"unknown hash":           change(group, 4, 0x10),
		"unknown signature":      change(group, 4, 0x02),
		"discard P":              change(group, 4, 0x08),
		"multi-picture":          change(group, 5, 2),
		"invalid length":         group[:len(group)-1],
		"too many groups":        bytes.Repeat(group, 129),
	} {
		if r, e := probe(bytes.NewReader(data), opt); e == nil || r != (report{}) {
			t.Errorf("accepted %s or reported partial success: %+v, %v", name, r, e)
		}
	}
	for _, invalid := range []options{
		{format: "es", embedded: true, keyPath: pub},
		{format: "es", embedded: true, layout: "nangbd"},
		{format: "es", embedded: true, layout: "nangbd", keyPath: pub, sigPath: pub},
		{format: "es", keyPath: pub},
	} {
		if _, err = probe(bytes.NewReader(group), invalid); err == nil {
			t.Fatalf("accepted invalid options %+v", invalid)
		}
	}
}
