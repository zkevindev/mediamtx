//go:build gb35114

package main

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/smx509"
	"github.com/mickeyzzc/gb28181-go/security35114"
)

// Offline validation is additive to device pins. Only a local SM2 root,
// one optional intermediate and their full, direct CRLs are supported.
type localTrust struct {
	options smx509.VerifyOptions
	lists   map[string]*smx509.RevocationList
}

func loadTrust(dir string) (*localTrust, error) {
	if dir == "" {
		return nil, nil
	}
	now := time.Now()
	trust := &localTrust{
		options: smx509.VerifyOptions{
			Roots: smx509.NewCertPool(), Intermediates: smx509.NewCertPool(), CurrentTime: now,
			KeyUsages: []smx509.ExtKeyUsage{smx509.ExtKeyUsageAny},
		},
		lists: make(map[string]*smx509.RevocationList),
	}
	for _, name := range []string{"root", "issuer"} {
		base := filepath.Join(dir, name)
		ca, err := security35114.LoadCertificate(base + ".pem")
		if name == "issuer" && errors.Is(err, os.ErrNotExist) {
			if _, crlErr := os.Stat(base + ".crl.pem"); errors.Is(crlErr, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		const required = smx509.KeyUsageCertSign | smx509.KeyUsageCRLSign
		if !ca.IsCA || !ca.BasicConstraintsValid || !sm2.IsSM2PublicKey(ca.PublicKey) ||
			ca.KeyUsage&required != required || now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) {
			return nil, fmt.Errorf("invalid SM2 CA %s.pem", name)
		}
		if name == "root" {
			if !bytes.Equal(ca.RawIssuer, ca.RawSubject) || ca.CheckSignatureFrom(ca) != nil {
				return nil, errors.New("expected a self-signed SM2 root")
			}
			trust.options.Roots.AddCert(ca)
		} else {
			if _, err = trust.check(ca); err != nil {
				return nil, fmt.Errorf("intermediate CA: %w", err)
			}
			trust.options.Intermediates.AddCert(ca)
		}
		list, err := readCRL(base+".crl.pem", ca, now)
		if err != nil {
			return nil, fmt.Errorf("%s CRL: %w", name, err)
		}
		trust.lists[string(ca.Raw)] = list
	}
	return trust, nil
}

func readCRL(path string, ca *smx509.Certificate, now time.Time) (*smx509.RevocationList, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "X509 CRL" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("expected one X509 CRL PEM block")
	}
	list, err := smx509.ParseRevocationList(block.Bytes)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(list.RawIssuer, ca.RawSubject) || list.CheckSignatureFrom(ca) != nil ||
		(len(list.AuthorityKeyId) != 0 && !bytes.Equal(list.AuthorityKeyId, ca.SubjectKeyId)) {
		return nil, errors.New("CRL issuer or signature mismatch")
	}
	if now.Before(list.ThisUpdate) || !now.Before(list.NextUpdate) {
		return nil, errors.New("CRL outside its validity period")
	}
	for _, ext := range list.Extensions {
		// deltaCRLIndicator and issuingDistributionPoint require other
		// processing, even if an issuer marks them non-critical.
		if ext.Critical || ext.Id.Equal([]int{2, 5, 29, 27}) || ext.Id.Equal([]int{2, 5, 29, 28}) {
			return nil, errors.New("unsupported CRL scope or critical extension")
		}
	}
	for _, entry := range list.RevokedCertificateEntries {
		for _, ext := range entry.Extensions {
			if ext.Critical || ext.Id.Equal([]int{2, 5, 29, 29}) {
				return nil, errors.New("unsupported CRL entry extension")
			}
		}
	}
	return list, nil
}

// The loaded chain is immutable. Bound every registration and signed
// exchange by the earliest certificate expiry or CRL replacement deadline.
func (t *localTrust) check(cert *smx509.Certificate) (time.Time, error) {
	until := cert.NotAfter
	if t == nil {
		return until, nil
	}
	chains, err := cert.Verify(t.options)
	if err != nil {
		return time.Time{}, err
	}
	if len(chains) != 1 || len(chains[0]) < 2 {
		return time.Time{}, errors.New("expected one unambiguous path to the local root")
	}
	chain := chains[0]
	for i, parent := range chain[1:] {
		list := t.lists[string(parent.Raw)]
		if list == nil {
			return time.Time{}, errors.New("missing issuer CRL")
		}
		for _, revoked := range list.RevokedCertificateEntries {
			if chain[i].SerialNumber.Cmp(revoked.SerialNumber) == 0 {
				return time.Time{}, errors.New("revoked certificate")
			}
		}
		if parent.NotAfter.Before(until) {
			until = parent.NotAfter
		}
		if list.NextUpdate.Before(until) {
			until = list.NextUpdate
		}
	}
	return until, nil
}
