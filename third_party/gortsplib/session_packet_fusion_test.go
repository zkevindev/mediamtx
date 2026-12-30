package gortsplib

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/internal/asyncprocessor"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/gortsplib/v5/pkg/rtpsender"
)

func TestFusionSessionPacketOwnership(t *testing.T) {
	ss := &ServerSession{s: &Server{MaxPacketSize: 64}}
	sender := &rtpsender.Sender{}
	sender.Initialize()
	defer sender.Close()
	out := make(chan []byte, 3)
	writes := 0
	failed := make(chan error, 1)
	f := &serverSessionFormat{
		ssm: &serverSessionMedia{ss: ss}, format: &format.H264{PayloadTyp: 96},
		localSSRC: 99, rtpSender: sender,
		writePacketRTPInQueue: func(b []byte) error {
			out <- bytes.Clone(b)
			writes++
			if writes == 3 {
				return io.ErrClosedPipe
			}
			return nil
		},
	}
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96}, Payload: make([]byte, 53)}
	require.Error(t, f.writePacketRTP(pkt, time.Time{})) // custom limit
	pkt.Payload = pkt.Payload[:52]
	require.NoError(t, f.writePacketRTP(pkt, time.Time{})) // no writer

	ss.writer = &asyncprocessor.Processor{
		BufferSize: 2,
		OnError:    func(_ context.Context, err error) { failed <- err },
	}
	ss.writer.Initialize()
	defer ss.writer.Close()
	var want [][]byte
	for i := range 3 {
		pkt.SequenceNumber = uint16(i)
		pkt.Payload[1] = byte(i)
		wantPacket, err := pkt.Marshal()
		require.NoError(t, err)
		want = append(want, wantPacket)
		err = f.writePacketRTP(pkt, time.Time{})
		if i == 2 {
			require.ErrorIs(t, err, liberrors.ErrServerWriteQueueFull{})
		} else {
			require.NoError(t, err)
		}
	}
	// The source is reused before the async writer has even started.
	pkt.Payload[1] = 42
	ss.writer.Start()
	select {
	case first := <-out:
		require.Equal(t, want[0], first)
	case <-time.After(time.Second):
		t.Fatal("missing queued packet")
	}
	// A shared stream can queue the same bytes for other readers.
	require.NoError(t, f.writePacketRTPEncoded(pkt, time.Time{}, false, want[2]))
	for _, expected := range want[1:] {
		select {
		case got := <-out:
			require.Equal(t, expected, got)
		case <-time.After(time.Second):
			t.Fatal("missing queued packet")
		}
	}
	select {
	case err := <-failed:
		require.ErrorIs(t, err, io.ErrClosedPipe)
	case <-time.After(time.Second):
		t.Fatal("missing async write error")
	}
}
