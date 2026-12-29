package main

import (
	"strings"
	"testing"
)

func TestTalkOffer(t *testing.T) {
	const offer = "v=0\r\no=cam 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n" +
		"m=audio 30000 RTP/AVP 8\r\na=recvonly\r\na=rtpmap:8 PCMA/8000\r\ny=0100000001\r\nf=v/////a/1/8/1\r\n"
	addr, ssrc, err := talkOffer([]byte(offer), "127.0.0.1:5060")
	if err != nil || addr.String() != "127.0.0.1:30000" || ssrc != 100000001 {
		t.Fatalf("invalid offer: %v %v %v", addr, ssrc, err)
	}
	for from, to := range map[string]string{
		"c=IN IP4 127.0.0.1": "c=IN IP4 127.0.0.2",
		"recvonly":           "sendonly", "30000": "0", "RTP/AVP 8": "TCP/RTP/AVP 8", "PCMA": "PCMU", "audio": "video", "0100000001": "bad",
	} {
		if _, _, err := talkOffer([]byte(strings.Replace(offer, from, to, 1)), "127.0.0.1:5060"); err == nil {
			t.Fatalf("accepted %s", to)
		}
	}
}
