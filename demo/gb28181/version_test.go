package main

import (
	"strings"
	"testing"

	"github.com/emiago/sipgo/sip"
)

func TestRegistrationVersion(t *testing.T) {
	for _, tc := range []struct{ header, fallback, edition, charset string }{
		{"1.0", "2022", "2011", "GB2312"},
		{"1.1", "auto", "2011", "GB2312"},
		{"2.0", "auto", "2016", "GB2312"},
		{"3.0", "2016", "2022", "GB18030"},
		{"", "2016", "2016", "GB2312"},
		{"", "auto", "auto", "UTF-8"},
		{"4.0", "2011", "auto", "UTF-8"},
	} {
		req := sip.NewRequest(sip.REGISTER, sip.Uri{})
		if tc.header != "" {
			req.AppendHeader(sip.NewHeader("X-GB-Ver", tc.header))
		}
		version, edition := registrationVersion(req, tc.fallback)
		if edition != tc.edition || (tc.header == "" && version != "") {
			t.Fatal(tc, version, edition)
		}
		p := platform{devices: map[string]*device{"camera": {Edition: edition}}}
		msg, err := p.xmlBody("camera", "<Name>中文通道</Name>")
		if err != nil || !strings.Contains(msg, tc.charset) {
			t.Fatal(tc, err)
		}
		var name string
		if err = mansDecoder([]byte(msg)).Decode(&name); err != nil || name != "中文通道" {
			t.Fatal(tc, err, name)
		}
	}
}

func TestLegacyVideoAnswer(t *testing.T) {
	const body = "m=video 39000 RTP/AVP/TCP 96\r\na=setup:passive\r\na=y:42\r\n"
	ssrc, addr, err := videoAnswer(body, "127.0.0.1:5060", true)
	if err != nil || ssrc != "0000000042" || addr != "127.0.0.1:39000" {
		t.Fatal(ssrc, addr, err)
	}
	if _, _, err = videoAnswer(body+"y=43\r\n", "127.0.0.1:5060", true); err == nil {
		t.Fatal("conflicting SSRCs")
	}
}
