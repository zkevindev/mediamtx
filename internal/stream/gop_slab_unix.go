//go:build unix

package stream

import "golang.org/x/sys/unix"

func allocSlab(n int) ([]byte, bool) {
	if n <= 0 {
		return nil, false
	}
	b, err := unix.Mmap(-1, 0, n, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return make([]byte, n), false
	}
	return b, true
}

func freeSlab(b []byte) {
	if len(b) > 0 {
		_ = unix.Munmap(b)
	}
}
