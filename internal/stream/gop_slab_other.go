//go:build !unix

package stream

func allocSlab(n int) ([]byte, bool) {
	if n <= 0 {
		return nil, false
	}
	return make([]byte, n), false
}

func freeSlab([]byte) {}
