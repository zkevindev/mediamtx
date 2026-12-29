package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"time"
)

const (
	resumeTTL      = 10 * time.Minute
	maxResumptions = 1024
)

// Only keep a verifier and registration metadata for disconnected terminals.
// Location, pending commands and media handles belong to the old connection.
type registration struct {
	wire    string
	version int
	plate   string
	digest  [sha256.Size]byte
	expires time.Time
}

func (t *terminal) login(m message, code string) bool {
	body := m.body
	if len(m.sim) == 20 {
		if len(body) < 36 || int(body[0])+36 != len(body) {
			return false
		}
		body = body[1 : 1+int(body[0])]
	}
	if len(body) == 0 {
		return false
	}
	p := t.p
	p.mu.Lock()
	defer p.mu.Unlock()
	sim := t.info.SIM
	if p.devices[sim] != nil {
		return false
	}
	if code != "" {
		t.auth = registration{wire: t.wire, version: t.info.Version, plate: t.info.Plate, digest: sha256.Sum256([]byte(code))}
	} else {
		t.auth = p.resume[sim]
		if t.auth.wire != t.wire || !time.Now().Before(t.auth.expires) {
			return false
		}
	}
	digest := sha256.Sum256(body)
	if subtle.ConstantTimeCompare(digest[:], t.auth.digest[:]) != 1 {
		return false
	}
	t.info.Version, t.info.Plate = t.auth.version, t.auth.plate
	delete(p.resume, sim)
	p.devices[sim] = t
	return true
}

// Caller holds p.mu. Evict the oldest disconnected registration at capacity.
func (p *platform) remember(sim string, reg registration) {
	if p.resume == nil {
		p.resume = make(map[string]registration)
	}
	now := time.Now()
	var oldest string
	for key, prev := range p.resume {
		if !now.Before(prev.expires) {
			delete(p.resume, key)
		} else if oldest == "" || prev.expires.Before(p.resume[oldest].expires) {
			oldest = key
		}
	}
	if len(p.resume) >= maxResumptions {
		delete(p.resume, oldest)
	}
	reg.expires = now.Add(resumeTTL)
	p.resume[sim] = reg
}
