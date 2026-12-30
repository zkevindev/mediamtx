package base

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFusionHeaderWire(t *testing.T) {
	value := strings.Repeat("x", headerMaxValueLength-1)
	h := Header{"X-Long": {value}, "CSeq": {"11"}, "Accept": {"a", "b"}, "Empty": {""}, "Ignored": nil}
	want := "Accept: a\r\nAccept: b\r\nCSeq: 11\r\nEmpty: \r\nX-Long: " + value + "\r\n\r\n"
	require.Equal(t, len(want), h.marshalSize())
	buf := make([]byte, h.marshalSize())
	require.Equal(t, len(want), h.marshalTo(buf))
	require.Equal(t, want, string(buf))

	url := "rtsp://example.org/"
	url += strings.Repeat("a", requestMaxURLLength-1-len(url))
	reader := bufio.NewReaderSize(strings.NewReader("DESCRIBE "+url+" RTSP/1.0\r\n"+want), 2048)
	var req Request
	require.NoError(t, req.Unmarshal(reader))
	require.Equal(t, url, req.URL.String())
	require.Equal(t, HeaderValue{value}, req.Header["X-Long"])

	reader.Reset(bytes.NewBufferString("X-Long: " + value + "x\r\n\r\n"))
	var invalid Header
	require.ErrorContains(t, invalid.unmarshal(reader), "buffer length exceeds")
}

func BenchmarkFusionHeaderMarshal(b *testing.B) {
	h := Header{"CSeq": {"1"}, "Server": {"gortsplib"}, "Session": {"213424322"},
		"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1;ssrc=01020304"},
		"RTP-Info":  {"url=rtsp://127.0.0.1:8554/live/trackID=0;seq=420;rtptime=123456"}}
	out := make([]byte, h.marshalSize())
	b.ReportAllocs()
	for b.Loop() {
		if h.marshalSize() != h.marshalTo(out) {
			b.Fatal("header size mismatch")
		}
	}
}
