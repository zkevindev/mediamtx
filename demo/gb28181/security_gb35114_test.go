//go:build gb35114

package main

import (
	"context"
	"crypto/rand"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/smx509"
	"github.com/mickeyzzc/gb28181-go/security35114"
)

func testIdentity(t *testing.T, base string) *security35114.Identity {
	t.Helper()
	return issueCertificate(t, base, nil, false)
}

func issueCertificate(t *testing.T, base string, parent *security35114.Identity, ca bool) *security35114.Identity {
	t.Helper()
	key, err := sm2.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &smx509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: filepath.Base(base)},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		SignatureAlgorithm: smx509.SM2WithSM3, KeyUsage: smx509.KeyUsageDigitalSignature,
		IsCA: ca, BasicConstraintsValid: true,
	}
	if ca {
		cert.KeyUsage = smx509.KeyUsageCertSign | smx509.KeyUsageCRLSign
	}
	issuer, signer := cert, key
	if parent != nil {
		issuer, signer = parent.Certificate, parent.PrivateKey
	}
	der, err := smx509.CreateCertificate(rand.Reader, cert, issuer, key.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := smx509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for ext, b := range map[string]*pem.Block{
		".pem": {Type: "CERTIFICATE", Bytes: der}, ".key": {Type: "PRIVATE KEY", Bytes: priv},
	} {
		if err = os.WriteFile(base+ext, pem.EncodeToMemory(b), 0600); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := security35114.LoadIdentityFromFiles(base+".pem", base+".key")
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func TestExperimentalGB35114(t *testing.T) {
	const id = "34020000001320000001"
	const serverID = "34020000002000000001"
	dir := t.TempDir()
	server := testIdentity(t, filepath.Join(dir, "platform"))
	if err := os.Mkdir(filepath.Join(dir, "devices"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSecurity(serverID, dir, ""); err == nil {
		t.Fatal("accepted empty device pins")
	}
	deviceIdentity := testIdentity(t, filepath.Join(dir, "devices", id))
	agent, err := security35114.New(security35114.Options{
		Device: deviceIdentity, PlatformCert: server.Certificate, DeviceID: id, ServerID: serverID, IncludeDeviceCert: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := loadSecurity(serverID, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Minute)
	if code, _ := s.register("34020000001320000002", "UDP/127.0.0.1:5062", agent.InitialAuthorization(), expires); code != 403 {
		t.Fatal("accepted unpinned device")
	}
	if code, _ := s.register(id, "UDP/127.0.0.1:5062", "Digest username=other", expires); code != 403 {
		t.Fatal("allowed Digest fallback")
	}
	code, ch := s.register(id, "UDP/127.0.0.1:5062", agent.InitialAuthorization(), expires)
	if code != 401 {
		t.Fatalf("challenge: %d", code)
	}
	auth, err := agent.AuthorizeWithChallenge(ch)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ = s.register(id, "another", auth, expires); code != 403 {
		t.Fatal("accepted response from another peer")
	}
	code, info := s.register(id, "UDP/127.0.0.1:5062", auth, expires)
	if code != 200 {
		t.Fatalf("verification: %d", code)
	}
	if err = agent.VerifyOK(info); err != nil {
		t.Fatal(err)
	}
	if code, _ = s.register(id, "UDP/127.0.0.1:5062", auth, expires); code != 403 {
		t.Fatal("reused challenge")
	}

	newRequest := func(from, to string) *sip.Request {
		req := sip.NewRequest(sip.MESSAGE, sip.Uri{User: to, Host: "example.com"})
		req.AppendHeader(&sip.FromHeader{Address: sip.Uri{User: from, Host: "example.com"}})
		req.AppendHeader(&sip.ToHeader{Address: req.Recipient})
		call := sip.CallIDHeader("test-call")
		req.AppendHeader(&call)
		req.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.MESSAGE})
		req.SetSource("127.0.0.1:5062")
		req.SetTransport("UDP")
		req.SetBody([]byte("<Notify/>"))
		return req
	}
	req := newRequest(id, serverID)
	if s.verify(id, req) {
		t.Fatal("accepted unsigned MESSAGE")
	}
	date, note := agent.DecorateOutgoing("MESSAGE", req.From().Value(), req.To().Value(), req.CallID().Value(), string(req.Body()))
	req.AppendHeader(sip.NewHeader("Date", date))
	req.AppendHeader(sip.NewHeader("Note", note))
	altered := req.Clone()
	altered.SetBody([]byte("<Modified/>"))
	if s.verify(id, altered) {
		t.Fatal("accepted modified message")
	}
	duplicate := req.Clone()
	duplicate.AppendHeader(sip.NewHeader("Note", note))
	if s.verify(id, duplicate) {
		t.Fatal("accepted duplicate Note")
	}
	if !s.verify(id, req) || s.verify(id, req) {
		t.Fatal("a valid Note must be accepted exactly once")
	}
	// Some devices stamp time down to seconds. The exact incoming wire
	// representation must be used when validating the digest.
	seconds := newRequest(id, serverID)
	date = time.Now().UTC().Format("2006-01-02T15:04:05")
	note = security35114.BuildNoteHeader("MESSAGE", seconds.From().Value(), seconds.To().Value(),
		seconds.CallID().Value(), date, agent.VKEK(), string(seconds.Body()), security35114.VKEKRaw)
	seconds.AppendHeader(sip.NewHeader("Date", date))
	seconds.AppendHeader(sip.NewHeader("Note", note))
	if !s.verify(id, seconds) {
		t.Fatal("whole-second Date rejected")
	}

	// Exercise the same request builder as the demo, then verify the headers
	// after a SIP wire round trip. INVITE can address a child channel.
	const realm = "3402000000"
	ua, err := sipgo.NewUA(sipgo.WithUserAgent(serverID), sipgo.WithUserAgentHostname(realm))
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	client, err := sipgo.NewClient(ua, sipgo.WithClientAddr("127.0.0.1:5060"))
	if err != nil {
		t.Fatal(err)
	}
	p := &platform{security: s, ua: &sipgo.DialogUA{Client: client}, config: config{id: serverID, realm: realm}}
	for _, tc := range []struct {
		method            sip.RequestMethod
		target, typ, body string
	}{
		{sip.MESSAGE, id, "Application/MANSCDP+xml", "<Query/>\r\n"},
		{sip.INVITE, "34020000001320000002", "application/sdp", "v=0\r\n"},
	} {
		req = p.request(tc.method, tc.target, "127.0.0.1:5062", "UDP", tc.typ, tc.body)
		if err = sipgo.ClientRequestBuild(client, req); err != nil {
			t.Fatal(err)
		}
		if err = s.sign(id, req); err != nil {
			t.Fatal(err)
		}
		msg, parseErr := sip.ParseMessage([]byte(req.String()))
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		wire := msg.(*sip.Request)
		if wire.From().Address.User != serverID || wire.To().Address.User != tc.target {
			t.Fatal("unexpected SIP identities")
		}
		err = agent.VerifyIncomingNote(string(wire.Method), wire.From().Value(), wire.To().Value(), wire.CallID().Value(),
			wire.GetHeader("Date").Value(), wire.GetHeader("Note").Value(), string(wire.Body()))
		if err != nil {
			t.Fatal(err)
		}
	}
	// A pending re-registration may not survive the expiry of its device.
	if code, _ = s.register(id, "UDP/127.0.0.1:5062", agent.InitialAuthorization(), expires); code != 401 {
		t.Fatal("expected renewal challenge")
	}
	p.devices = map[string]*device{id: {Expires: expires}}
	p.expire(expires.Add(time.Second))
	if s.(*gbSecurity).sessions[id] != nil {
		t.Fatal("security state survived registration expiry")
	}
}

func TestGB35114ChildChannel(t *testing.T) {
	const id, other, ch = "34020000001110000001", "34020000001110000002", "34020000001320000001"
	p := &platform{devices: make(map[string]*device)}
	request := sip.NewRequest(sip.BYE, sip.Uri{User: "34020000002000000001", Host: "3402000000"})
	request.AppendHeader(&sip.FromHeader{Address: sip.Uri{User: ch, Host: "3402000000"}})
	request.SetTransport("UDP")
	request.SetSource("127.0.0.1:5062")
	for _, name := range []string{id, other} {
		p.devices[name] = &device{Addr: request.Source(), Transport: "UDP", Expires: time.Now().Add(time.Hour)}
	}
	p.calls = map[string]*call{"live": {callInfo: callInfo{Device: id, Channel: ch}}}
	if p.signalingDevice(request) != id {
		t.Fatal("dialog did not resolve the child to its device")
	}
	request.SetTransport("TCP")
	if p.signalingDevice(request) != "" {
		t.Fatal("wrong transport accepted")
	}
	request.SetTransport("UDP")
	p.calls = nil
	p.devices[id].controls = map[string]*securityControl{ch: {}}
	if p.signalingDevice(request) != id {
		t.Fatal("pending command did not resolve the channel before catalog")
	}
	p.devices[other].Channels = map[string]channel{ch: {ID: ch}}
	if p.signalingDevice(request) != "" {
		t.Fatal("ambiguous child accepted")
	}
	tx := &signedServerTx{device: id}
	if authenticatedFor(tx, other) || !authenticatedFor(tx, id) {
		t.Fatal("payload target must belong to the verified device")
	}
}

func TestGB35114SecurityControlOptIn(t *testing.T) {
	if err := run(context.Background(), config{securityControls: true}); err == nil {
		t.Fatal("security controls require authenticated signaling")
	}
	for _, p := range []*platform{{}, {security: &gbSecurity{}}, {config: config{securityControls: true}}} {
		w := httptest.NewRecorder()
		p.routes().ServeHTTP(w, httptest.NewRequest("POST", "/devices/34020000001110000001/security/34020000001320000001", nil))
		if w.Code != 404 {
			t.Fatalf("security command route was enabled, status %d", w.Code)
		}
	}
}

func TestGB35114CertificateID(t *testing.T) {
	const server, camera, other = "34020000002000000001", "34020000001320000001", "34020000001320000002"
	dir := t.TempDir()
	pins := filepath.Join(dir, "devices")
	if err := os.Mkdir(pins, 0700); err != nil {
		t.Fatal(err)
	}
	testIdentity(t, filepath.Join(dir, server))
	for _, ext := range []string{".pem", ".key"} {
		if err := os.Rename(filepath.Join(dir, server+ext), filepath.Join(dir, "platform"+ext)); err != nil {
			t.Fatal(err)
		}
	}
	testIdentity(t, filepath.Join(pins, camera))
	if _, err := loadSecurity(server, dir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSecurity(other, dir, ""); err == nil {
		t.Fatal("accepted a different platform ID")
	}
	if err := os.Rename(filepath.Join(pins, camera+".pem"), filepath.Join(pins, other+".pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSecurity(server, dir, ""); err == nil {
		t.Fatal("accepted a device pin under a different GB ID")
	}
}
