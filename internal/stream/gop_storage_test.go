package stream

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/unit"
)

func TestCacheFinalFragment(t *testing.T) {
	for _, prefix := range [][]byte{{0x7c, 0x45}, {0x62, 0x01, 0x53}} {
		nalu := bytes.Repeat([]byte{0x21}, 3000)
		pkt := &rtp.Packet{
			Version: 2, Marker: true, SSRC: 5, SequenceNumber: 65535,
			Payload: append(bytes.Clone(prefix), nalu[2000:]...),
		}
		u := &unit.Unit{Payload: unit.PayloadH264{nalu}, RTPPackets: []*rtp.Packet{pkt}}
		if len(prefix) == 3 {
			u.Payload = unit.PayloadH265{nalu}
		}
		tail := compactTail(u)
		require.NotNil(t, tail)
		require.Same(t, &nalu[2000], &tail.packet.Payload[0])
		entry := gopEntry{unit: &unit.Unit{Payload: u.Payload}, fragments: &videoFragments{tail: tail}}
		first, err := entry.restore(&Reader{})
		require.NoError(t, err)
		require.Equal(t, u, first)
		require.NotSame(t, &pkt.Payload[0], &first.RTPPackets[0].Payload[0])
		// Vendor-specific splits and RTP extensions must keep the original.
		pkt.Extension = true
		require.Nil(t, compactTail(u))
		pkt.Extension = false
		pkt.Payload[len(prefix)]++
		require.Nil(t, compactTail(u))
	}
}

func TestOriginalVideoPacketsRequireExactMatch(t *testing.T) {
	start := &rtp.Packet{SequenceNumber: 65535, Payload: []byte{0x5c, 0x81, 1, 2}}
	end := &rtp.Packet{SequenceNumber: 0, Marker: true, Payload: []byte{0x5c, 0x41, 3}}
	pkts := []*rtp.Packet{start, end}
	nalu := unit.PayloadH264{{0x41, 1, 2, 3}}
	require.True(t, matchesVideoPackets(pkts, nalu))
	require.False(t, matchesVideoPackets(pkts, unit.PayloadH264{{0x41, 1, 2, 4}}))
	require.False(t, matchesVideoPackets(pkts, unit.PayloadH264{{7}, nalu[0]}))
	end.SequenceNumber++
	require.False(t, matchesVideoPackets(pkts, nalu))
	end.SequenceNumber--
	start.Payload[1] = 1
	require.False(t, matchesVideoPackets(pkts, nalu))
}

func TestGOPCacheReplayPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &gopCache{}
		c.avccReplays.Store(95)
		f := &streamFormat{}
		entry := gopEntry{format: f, unit: &unit.Unit{}, size: 64 * 1024}
		groups := []cachedGOP{{entries: []gopEntry{entry}}, {entries: []gopEntry{entry}}}
		r := &Reader{AVCCVideo: true, SkipOutboundBytes: true, done: make(chan struct{})}
		var sent []time.Duration
		start := time.Now()
		callbacks := map[*streamFormat]OnDataFunc{f: func(*unit.Unit) error {
			sent = append(sent, time.Since(start))
			return nil
		}}
		require.NoError(t, r.replay(c, groups[:1], callbacks))
		require.Zero(t, time.Since(start))
		sent = nil
		require.NoError(t, r.replay(c, groups, callbacks))
		require.Len(t, sent, 2)
		require.Zero(t, sent[0])
		require.Equal(t, 64*time.Millisecond, sent[1])
		require.EqualValues(t, 95, c.avccReplays.Load())

		sent = nil
		stop := time.Now()
		time.AfterFunc(time.Millisecond, func() { close(r.done) })
		require.NoError(t, r.replay(c, groups, callbacks))
		require.Len(t, sent, 1)
		require.Equal(t, time.Millisecond, time.Since(stop))
		require.EqualValues(t, 95, c.avccReplays.Load())

		c.avccReplays.Store(0)
		r.done = make(chan struct{})
		start = time.Now()
		require.NoError(t, r.replay(c, groups, callbacks))
		require.Zero(t, time.Since(start))
		require.Zero(t, c.avccReplays.Load())
	})
}

func TestGOPCacheReplayBurstThreshold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &gopCache{}
		done := make(chan struct{})
		c.avccReplays.Store(96)
		start := time.Now()
		p := replayPacer{active: &c.avccReplays, start: start}
		for range 6 {
			require.True(t, p.wait(32<<10, done))
		}
		require.Equal(t, 384*time.Millisecond, time.Since(start))
		require.True(t, p.wait(32<<10, done))
		require.InDelta(t, 395.71875, float64(time.Since(start))/float64(time.Millisecond), 0.001)

		for _, tc := range []struct {
			active               int32
			firstWait, totalWait time.Duration
		}{
			{7, 0, 0},
			{8, 0, 976560 * time.Nanosecond},
			{31, 0, 3784170 * time.Nanosecond},
			{32, 3906240 * time.Nanosecond, 7812480 * time.Nanosecond},
			{512, 32 * time.Millisecond, 64 * time.Millisecond},
		} {
			c.avccReplays.Store(tc.active)
			began := time.Now()
			pacer := replayPacer{active: &c.avccReplays, start: began, sent: 192 << 10}
			require.True(t, pacer.wait(32<<10, done))
			require.InDelta(t, int64(tc.firstWait), int64(time.Since(began)), 1000)
			require.True(t, pacer.wait(32<<10, done))
			require.InDelta(t, int64(tc.totalWait), int64(time.Since(began)), 1000)
		}
	})
}

func TestSealGOPRoundTrip(t *testing.T) {
	now := time.Unix(1700000000, 123456)
	nalu := bytes.Repeat([]byte{0x41}, 3000)
	tailPrefix := []byte{0x7c, 0x45}
	tailPkt := &rtp.Packet{
		Version: 2, Marker: true, PayloadType: 96, SSRC: 7, Timestamp: 90000, SequenceNumber: 12,
		Payload: append(bytes.Clone(tailPrefix), nalu[2000:]...),
	}
	uTail := &unit.Unit{PTS: 90000, NTP: now, Payload: unit.PayloadH264{nalu}, RTPPackets: []*rtp.Packet{tailPkt}}
	tail := compactTail(uTail)
	require.NotNil(t, tail)
	uTailCompact := *uTail
	uTailCompact.RTPPackets = nil

	idrSPS := []byte{0x67, 1, 2, 3}
	idrPPS := []byte{0x68, 4, 5}
	idrSlice := bytes.Repeat([]byte{0x65}, 200)
	uIDR := &unit.Unit{PTS: 0, NTP: now, Payload: unit.PayloadH264{idrSPS, idrPPS, idrSlice}}

	uDeferred := &unit.Unit{
		PTS:     3600,
		NTP:     now.Add(40 * time.Millisecond),
		Payload: unit.PayloadH264{nalu},
		VideoFragments: &unit.VideoFragments{
			NALU: nalu, PayloadMaxSize: 1200, Count: 3, Size: 3042,
			SSRC: 9, Timestamp: 93600, Sequence: 15,
		},
	}

	uAAC := &unit.Unit{
		PTS:     1024,
		NTP:     now.Add(20 * time.Millisecond),
		Payload: unit.PayloadMPEG4Audio{{0xaa, 0xbb}, {0xcc, 0xdd, 0xee}},
		RTPPackets: []*rtp.Packet{{
			Version: 2, Marker: true, PayloadType: 97, SSRC: 8, Timestamp: 1024, SequenceNumber: 20,
			Payload: []byte{0x00, 0x10, 0x00, 0x10, 0xaa, 0xbb, 0xcc, 0xdd, 0xee},
		}},
	}

	uG711 := &unit.Unit{
		PTS:     160,
		NTP:     now.Add(20 * time.Millisecond),
		Payload: unit.PayloadG711{0xd5, 0x34, 0x55},
		RTPPackets: []*rtp.Packet{{
			Version: 2, PayloadType: 8, SSRC: 11, Timestamp: 160, SequenceNumber: 3,
			Payload: []byte{0xd5, 0x34, 0x55},
		}},
	}

	uExt := &unit.Unit{
		PTS:     7200,
		NTP:     now,
		Payload: unit.PayloadH264{{0x41, 9, 9}},
		RTPPackets: []*rtp.Packet{{
			Version: 2, Extension: true, PayloadType: 96, SSRC: 7, SequenceNumber: 99,
			Payload: []byte{0x41, 9, 9},
		}},
	}

	entries := []gopEntry{
		{unit: uIDR, size: uint64(len(idrSPS) + len(idrPPS) + len(idrSlice))},
		{
			unit: &uTailCompact, size: uint64(len(nalu)),
			fragments: &videoFragments{ssrc: 7, timestamp: 90000, seq: 10, tail: tail},
		},
		{unit: uDeferred, size: 3042},
		{unit: uAAC, size: 9},
		{unit: uG711, size: 3},
		{unit: uExt, size: 3},
	}

	sealed := sealGOP(entries)
	require.Len(t, sealed.entries, len(entries))
	require.Len(t, sealed.fallback, 1)

	// IDR multi-NALU
	gotIDR, err := sealed.restore(0, &Reader{AVCCVideo: true})
	require.NoError(t, err)
	require.Equal(t, uIDR.Payload, gotIDR.Payload)
	require.Equal(t, uIDR.PTS, gotIDR.PTS)

	// Single NALU with compact tail -> AVCC zero-copy & non-shared tail restore
	gotTailAVCC, err := sealed.restore(1, &Reader{AVCCVideo: true})
	require.NoError(t, err)
	require.True(t, gotTailAVCC.HasSingleAVCC())
	avcc, err := gotTailAVCC.AVCC(0)
	require.NoError(t, err)
	require.Equal(t, nalu, avcc[4:])

	gotTailRaw, err := sealed.restore(1, &Reader{})
	require.NoError(t, err)
	require.Equal(t, uTail.RTPPackets, gotTailRaw.RTPPackets)

	// Deferred fragments on FragmentedVideo bound reader
	gotDef, err := sealed.restore(2, &Reader{FragmentedVideo: true, enqueue: func(int, any) bool { return true }})
	require.NoError(t, err)
	require.NotNil(t, gotDef.VideoFragments)
	require.Equal(t, uDeferred.VideoFragments, gotDef.VideoFragments)

	// AAC multi-AU + RTP
	gotAAC, err := sealed.restore(3, &Reader{})
	require.NoError(t, err)
	require.Equal(t, uAAC, gotAAC)

	// G711 + matching RTP
	gotG711, err := sealed.restore(4, &Reader{})
	require.NoError(t, err)
	require.Equal(t, uG711, gotG711)

	// Fallback with RTP extension
	gotExt, err := sealed.restore(5, &Reader{})
	require.NoError(t, err)
	require.Equal(t, uExt, gotExt)

	// Releasing (unmapping) the sealed slab must not affect already-restored units.
	sealed.release()
	require.Equal(t, uIDR.Payload, gotIDR.Payload)
	require.Equal(t, nalu, avcc[4:])
	require.Equal(t, uTail.RTPPackets, gotTailRaw.RTPPackets)
	require.Equal(t, uAAC, gotAAC)
	require.Equal(t, uG711, gotG711)
}
