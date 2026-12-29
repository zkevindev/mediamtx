//go:build !gb35114

package main

import "errors"

func loadSecurity(_, _, _ string) (signalingSecurity, error) {
	return nil, errors.New("experimental GB 35114 requires building the SIP demo with -tags gb35114")
}
