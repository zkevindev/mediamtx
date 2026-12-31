package main

import "testing"

func TestVideoAnswer(t *testing.T) {
	const body = "m=video 30000 TCP/RTP/AVP 96\r\na=setup:passive\r\ny=123\r\n"
	ssrc, addr, err := videoAnswer(body, "127.0.0.1:5060", true)
	if err != nil || ssrc != "0000000123" || addr != "127.0.0.1:30000" {
		t.Fatal(ssrc, addr, err)
	}
	for _, extra := range []string{"y=54", "c=IN IP4 10.1.1.1", "a=setup:active", "y=0"} {
		if _, _, err := videoAnswer(body+extra, "127.0.0.1:5060", true); err == nil {
			t.Fatal(extra)
		}
	}
}
