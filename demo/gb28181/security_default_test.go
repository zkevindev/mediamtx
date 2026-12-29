//go:build !gb35114

package main

import "testing"

func TestGB35114RequiresBuildTag(t *testing.T) {
	if _, err := loadSecurity("34020000002000000001", t.TempDir(), ""); err == nil {
		t.Fatal("an untagged demo must reject experimental security configuration")
	}
}
