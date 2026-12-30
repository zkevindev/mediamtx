//go:build gb35114

package main

import (
	"crypto/cipher"
	"crypto/subtle"
	"errors"

	"github.com/emmansun/gmsm/sm3"
	"github.com/emmansun/gmsm/sm4"
)

// Only the OpenSSL lab fixture uses this byte layout. The caller supplies
// a test key, IV and independent plaintext digest. Never infer device keys
// or publish the plaintext. Check the embedded signature before calling.
func compareLabVector(slice []byte, path string) error {
	const size = 2*sm4.BlockSize + sm3.Size
	vector, err := readFile(path, size)
	defer clear(vector)
	if err != nil {
		return err
	}
	if len(vector) != size || len(slice) < 2 || slice[len(slice)-1] != 0x80 {
		return errors.New("expected a 64-byte reference vector and a byte-aligned test slice")
	}
	block, err := sm4.NewCipher(vector[:sm4.BlockSize])
	if err != nil {
		return err
	}
	// The synthetic sample ends with a clear RBSP stop byte.
	data := slice[:len(slice)-1]
	defer clear(data)
	cipher.NewOFB(block, vector[sm4.BlockSize:2*sm4.BlockSize]).XORKeyStream(data, data)
	sum := sm3.Sum(data)
	if subtle.ConstantTimeCompare(sum[:], vector[2*sm4.BlockSize:]) != 1 {
		return errors.New("test plaintext digest mismatch")
	}
	return nil
}
