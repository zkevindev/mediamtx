//go:build gb35114

package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/smx509"
	"github.com/mickeyzzc/gb28181-go/security35114"
)

type registrationChallenge struct {
	peer    string
	expires time.Time
}

// A separate platform handshake per pinned device lets us release all
// negotiated state on logout without disturbing other registrations.
type securitySession struct {
	server    *security35114.Platform
	challenge registrationChallenge
	peer      string
	expires   time.Time
	seen      map[[32]byte]time.Time
}

type gbSecurity struct {
	mu       sync.Mutex
	config   security35114.PlatformConfig
	until    map[string]time.Time
	sessions map[string]*securitySession
}

func validCertificate(c *smx509.Certificate) bool {
	now := time.Now()
	return c != nil && !c.IsCA && sm2.IsSM2PublicKey(c.PublicKey) && !now.Before(c.NotBefore) && now.Before(c.NotAfter) &&
		(c.KeyUsage == 0 || c.KeyUsage&smx509.KeyUsageDigitalSignature != 0)
}

// Trust only explicitly pinned device keys. A certificate announced by the
// device in a Capability header is not a trust anchor.
func loadSecurity(id, dir, trustDir string) (signalingSecurity, error) {
	identity, err := security35114.LoadIdentityFromFiles(filepath.Join(dir, "platform.pem"), filepath.Join(dir, "platform.key"))
	if err != nil {
		return nil, err
	}
	if !validCertificate(identity.Certificate) || !identity.PrivateKey.PublicKey.Equal(identity.Certificate.PublicKey) {
		return nil, errors.New("invalid SM2 platform certificate or mismatched private key")
	}
	// Some issuers use descriptive names. When the CN is a GB ID, do not
	// silently accept a pin for a different platform or device.
	if cn := identity.Certificate.Subject.CommonName; validID.MatchString(cn) && cn != id {
		return nil, errors.New("platform certificate CN does not match platform ID")
	}
	trust, err := loadTrust(trustDir)
	if err != nil {
		return nil, err
	}
	platformExpiry, err := trust.check(identity.Certificate)
	if err != nil {
		return nil, fmt.Errorf("platform certificate: %w", err)
	}
	until := make(map[string]time.Time)
	devices := make(map[string]*smx509.Certificate)
	keys := map[string]bool{string(identity.Certificate.RawSubjectPublicKeyInfo): true}
	files, err := os.ReadDir(filepath.Join(dir, "devices"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		name := file.Name()
		if !strings.HasSuffix(name, ".pem") {
			continue
		}
		deviceID := strings.TrimSuffix(name, ".pem")
		if !validID.MatchString(deviceID) || file.IsDir() {
			return nil, fmt.Errorf("invalid device certificate name %q", name)
		}
		cert, err := security35114.LoadCertificate(filepath.Join(dir, "devices", name))
		if err != nil {
			return nil, err
		}
		if !validCertificate(cert) {
			return nil, fmt.Errorf("invalid SM2 device certificate %q", name)
		}
		if cn := cert.Subject.CommonName; validID.MatchString(cn) && cn != deviceID {
			return nil, fmt.Errorf("device certificate CN does not match pin %q", name)
		}
		key := string(cert.RawSubjectPublicKeyInfo)
		if keys[key] || deviceID == id {
			return nil, fmt.Errorf("duplicate signing key or identity in %q", name)
		}
		keys[key] = true
		deadline, err := trust.check(cert)
		if err != nil {
			return nil, fmt.Errorf("device certificate %q: %w", name, err)
		}
		if platformExpiry.Before(deadline) {
			deadline = platformExpiry
		}
		until[deviceID] = deadline
		devices[deviceID] = cert
	}
	if len(devices) == 0 {
		return nil, errors.New("GB 35114 requires pinned devices/<deviceID>.pem certificates")
	}
	return &gbSecurity{
		config: security35114.PlatformConfig{
			ServerID: id, Identity: identity, DeviceCerts: devices, Mode: security35114.ModeBidirection, Level: security35114.LevelA,
		},
		until: until, sessions: make(map[string]*securitySession),
	}, nil
}

func (s *gbSecurity) validUntil(id string) time.Time { return s.until[id] }

func (s *gbSecurity) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
}

func supportsSignaling(algorithm string) bool {
	var sm2, sm3 bool
	for part := range strings.SplitSeq(algorithm, ";") {
		switch strings.TrimSpace(part) {
		case "A:SM2":
			sm2 = true
		case "H:SM3":
			sm3 = true
		}
	}
	return sm2 && sm3
}

func (s *gbSecurity) register(id, peer, auth string, expires time.Time) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !now.Before(s.validUntil(id)) {
		return 403, ""
	}
	session := s.sessions[id]
	if auth == "" || strings.HasPrefix(auth, "Capability ") {
		if auth != "" {
			capability, err := security35114.ParseCapabilityAuthorization(auth)
			if err != nil || !supportsSignaling(capability.Algorithm) {
				return 403, ""
			}
		}
		if session == nil {
			server, err := security35114.NewPlatform(s.config)
			if err != nil {
				return 500, ""
			}
			session = &securitySession{server: server}
			s.sessions[id] = session
		}
		// Never pass an announced cnonce certificate to the trust store.
		ch, err := session.server.Challenge(id, "")
		if err != nil {
			return 500, ""
		}
		session.challenge = registrationChallenge{peer: peer, expires: now.Add(time.Minute)}
		return 401, ch
	}
	if session == nil || peer != session.challenge.peer || !now.Before(session.challenge.expires) {
		return 403, ""
	}
	session.challenge = registrationChallenge{}
	credentials, err := security35114.ParseAuthAuthorization(auth)
	if err != nil || !supportsSignaling(credentials.Algorithm) {
		return 403, ""
	}
	info, err := session.server.VerifyRegister(id, auth)
	if err != nil {
		return 403, ""
	}
	session.peer, session.expires = peer, expires
	session.seen = make(map[[32]byte]time.Time)
	return 200, info
}

// For responses the method comes from the corresponding CSeq.
func signalingMethod(m sip.Message) string {
	if m.From() == nil || m.To() == nil || m.CallID() == nil || m.CSeq() == nil ||
		len(m.GetHeaders("From")) != 1 || len(m.GetHeaders("To")) != 1 ||
		len(m.GetHeaders("Call-ID")) != 1 || len(m.GetHeaders("CSeq")) != 1 {
		return ""
	}
	method := m.CSeq().MethodName
	if req, ok := m.(*sip.Request); ok && req.Method != method {
		return ""
	}
	return string(method)
}

const noteWindow = time.Minute

func (s *gbSecurity) verify(id string, m sip.Message) bool {
	method := signalingMethod(m)
	dates, notes := m.GetHeaders("Date"), m.GetHeaders("Note")
	if method == "" || len(dates) != 1 || len(notes) != 1 {
		return false
	}
	date, note := dates[0].Value(), notes[0].Value()
	stamp, err := time.Parse("2006-01-02T15:04:05", date)
	if err != nil || (len(date) != 19 && len(date) != 23) {
		return false
	}
	nonce, _, err := security35114.ParseNoteHeader(note)
	if err != nil {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(nonce)
	if err != nil || len(raw) != 32 {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	session := s.sessions[id]
	if session == nil || !now.Before(session.expires) || session.peer != m.Transport()+"/"+m.Source() ||
		!now.Before(s.validUntil(id)) || now.Sub(stamp).Abs() > noteWindow {
		return false
	}
	if err = session.server.VerifyNote(id, note, method, m.From().Value(), m.To().Value(),
		m.CallID().Value(), date, string(m.Body())); err != nil {
		return false
	}
	// Transaction retransmissions are handled by sipgo. A new branch or
	// CSeq must not replay a previously authenticated Note within its window.
	key := [32]byte(raw)
	if _, ok := session.seen[key]; ok {
		return false
	}
	const maxNotes = 4096
	if len(session.seen) >= maxNotes {
		for k, expiry := range session.seen {
			if now.After(expiry) {
				delete(session.seen, k)
			}
		}
		if len(session.seen) >= maxNotes {
			return false
		}
	}
	session.seen[key] = stamp.Add(noteWindow)
	return true
}

func (s *gbSecurity) sign(id string, m sip.Message) error {
	method := signalingMethod(m)
	if method == "" || len(m.GetHeaders("Date")) != 0 || len(m.GetHeaders("Note")) != 0 {
		return errors.New("invalid SIP headers for GB 35114")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[id]
	now := time.Now()
	if session == nil || !now.Before(session.expires) || session.peer != m.Transport()+"/"+m.Destination() || !now.Before(s.validUntil(id)) {
		return errors.New("no active GB 35114 session for this endpoint")
	}
	date, note := session.server.DecorateDownstream(id, method, m.From().Value(), m.To().Value(), m.CallID().Value(), string(m.Body()))
	if date == "" || note == "" {
		return errors.New("no GB 35114 security session")
	}
	m.AppendHeader(sip.NewHeader("Date", date))
	m.AppendHeader(sip.NewHeader("Note", note))
	return nil
}
