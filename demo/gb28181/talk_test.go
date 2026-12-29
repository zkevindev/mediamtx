package main

import (
	"strings"
	"testing"
)

func TestTalkOffer(t *testing.T) {
	const offer = "v=0\r\no=cam 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
		"m=audio 30000 RTP/AVP 8\r\na=recvonly\r\na=rtpmap:8 PCMA/8000\r\ny=0100000001\r\nf=v/////a/1/8/1\r\n"
	session := talkSession{pt: 8, codec: "PCMA"}
	audio, err := session.talkOffer([]byte(offer), "127.0.0.1:5060")
	if err != nil || audio.remote.String() != "127.0.0.1:30000" || audio.ssrc != 100000001 {
		t.Fatalf("invalid offer: %v %v %v", audio.remote, audio.ssrc, err)
	}
	// Some devices include both encodings of the same SSRC.
	if _, err := session.talkOffer([]byte(offer+"a=y:0100000001\r\n"), "127.0.0.1:5060"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.talkOffer([]byte(offer+"a=y:0100000002\r\n"), "127.0.0.1:5060"); err == nil {
		t.Fatal("accepted conflicting SSRCs")
	}
	for from, to := range map[string]string{
		"c=IN IP4 127.0.0.1": "c=IN IP4 127.0.0.2",
		"recvonly":           "sendonly", "30000": "0", "RTP/AVP 8": "TCP/RTP/AVP 8", "PCMA": "PCMU", "audio": "video", "0100000001": "bad",
	} {
		if _, err := session.talkOffer([]byte(strings.Replace(offer, from, to, 1)), "127.0.0.1:5060"); err == nil {
			t.Fatalf("accepted %s", to)
		}
	}
}

func TestTalkTransport(t *testing.T) {
	const base = "v=0\r\no=cam 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n"
	for _, tt := range []struct{ proto, setup, want, mode string }{
		{"RTP/AVP", "", "", talkUDP},
		{"TCP/RTP/AVP", "active", "", talkPassive},
		{"TCP/RTP/AVP", "passive", "", talkActive},
		{"RTP/AVP/TCP", "passive", "auto", talkActive},
		{"TCP/RTP/AVP", "actpass", "auto", talkPassive},
		{"TCP/RTP/AVP", "actpass", talkActive, talkActive},
		{"TCP/RTP/AVP", "passive", talkPassive, ""},
		{"TCP/RTP/AVP", "active", talkUDP, ""},
		{"TCP/RTP/AVP", "holdconn", "", ""},
		{"TCP/RTP/AVP", "passive\r\na=setup:active", "", ""},
		{"TCP/RTP/AVP", "passive\r\na=connection:existing", "", ""},
		{"RTP/AVP", "passive", "", ""},
	} {
		t.Run(tt.proto+"/"+tt.setup+"/"+tt.want, func(t *testing.T) {
			s := talkSession{pt: 8, codec: "PCMA", want: tt.want}
			offer := base
			if tt.setup != "" {
				offer += "a=setup:" + tt.setup + "\r\n"
			}
			offer += "m=audio 30000 " + tt.proto + " 8\r\na=recvonly\r\na=rtpmap:8 PCMA/8000\r\ny=0000000033\r\nf=v/////a/1/8/1\r\n"
			o, err := s.talkOffer([]byte(offer), "127.0.0.1:5060")
			if (err == nil) != (tt.mode != "") || o.mode != tt.mode {
				t.Fatalf("got %v, %v, expected %q", o, err, tt.mode)
			}
			if err == nil && (o.ssrc != 33 || o.remote.String() != "127.0.0.1:30000") {
				t.Fatalf("incorrect media destination: %v", o)
			}
		})
	}
}
