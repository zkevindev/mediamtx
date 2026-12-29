//go:build gb35114

package main

import (
	"context"
	"crypto/rand"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emmansun/gmsm/smx509"
	"github.com/mickeyzzc/gb28181-go/security35114"
)

func issueCRL(t *testing.T, path string, issuer *security35114.Identity, next time.Time, revoked ...*security35114.Identity) {
	t.Helper()
	now := time.Now()
	list := &smx509.RevocationList{
		Number: big.NewInt(1), ThisUpdate: now.Add(-time.Hour), NextUpdate: next,
	}
	for _, id := range revoked {
		list.RevokedCertificateEntries = append(list.RevokedCertificateEntries, smx509.RevocationListEntry{
			SerialNumber: id.Certificate.SerialNumber, RevocationTime: now.Add(-2 * time.Hour),
		})
	}
	der, err := smx509.CreateRevocationList(rand.Reader, list, issuer.Certificate, issuer.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGB35114Trust(t *testing.T) {
	const platformID, id = "34020000002000000001", "34020000001320000001"
	dir, trust := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "devices"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), config{securityTrust: trust}); err == nil {
		t.Fatal("allowed trust configuration with security disabled")
	}
	root := issueCertificate(t, filepath.Join(trust, "root"), nil, true)
	issuer := issueCertificate(t, filepath.Join(trust, "issuer"), root, true)
	server := issueCertificate(t, filepath.Join(dir, "platform"), root, false)
	device := issueCertificate(t, filepath.Join(dir, "devices", id), issuer, false)
	rootCRL := filepath.Join(trust, "root.crl.pem")
	issuerCRL := filepath.Join(trust, "issuer.crl.pem")
	next := time.Now().Truncate(time.Second).Add(20 * time.Minute)
	rejected := func(reason string) {
		t.Helper()
		if _, err := loadSecurity(platformID, dir, trust); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected failure containing %q, got %v", reason, err)
		}
	}

	rejected("root.crl.pem")
	issueCRL(t, rootCRL, root, next.Add(time.Minute))
	rejected("issuer.crl.pem")
	issueCRL(t, issuerCRL, issuer, next)
	if err := run(t.Context(), config{id: platformID, securityDir: dir, securityTrust: trust, securityCheck: true}); err != nil {
		t.Fatalf("offline certificate check: %v", err)
	}
	s, err := loadSecurity(platformID, dir, trust)
	if err != nil || !s.validUntil(id).Equal(next) {
		t.Fatalf("expected registration capped by earliest CRL, got %v", err)
	}
	if code, _ := s.register(id, "peer", "", next); code != 401 {
		t.Fatal("trusted pin did not get a challenge")
	}
	// Runtime validation must continue after startup.
	s.(*gbSecurity).until[id] = time.Now().Add(-time.Second)
	if code, _ := s.register(id, "peer", "", next); code != 403 {
		t.Fatal("expired trust accepted")
	}

	issueCRL(t, rootCRL, root, next, server)
	rejected("revoked certificate")
	issueCRL(t, rootCRL, root, next, issuer)
	rejected("intermediate CA: revoked certificate")
	issueCRL(t, rootCRL, root, next)
	issueCRL(t, issuerCRL, issuer, next, device)
	rejected("revoked certificate")
	issueCRL(t, issuerCRL, issuer, time.Now().Add(-time.Minute))
	rejected("outside its validity")
	issueCRL(t, issuerCRL, root, next)
	rejected("issuer or signature mismatch")
	other := issueCertificate(t, filepath.Join(t.TempDir(), "issuer"), root, true)
	issueCRL(t, issuerCRL, other, next)
	rejected("issuer or signature mismatch")
	issueCRL(t, issuerCRL, issuer, next)
	testIdentity(t, filepath.Join(dir, "devices", id))
	rejected("device certificate")
	if _, err := loadSecurity(platformID, dir, ""); err != nil {
		t.Fatalf("pinned-only profile: %v", err)
	}
}
