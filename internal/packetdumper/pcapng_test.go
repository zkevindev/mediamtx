package packetdumper

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/google/gopacket/pcapgo"
	"github.com/stretchr/testify/require"
)

func TestCaptureWireCompatibility(t *testing.T) {
	var out bytes.Buffer
	w, err := newCaptureWriter(&out)
	require.NoError(t, err)
	ts := time.Unix(123456789, 987654321)
	a, b := net.ParseIP("192.0.2.1"), net.ParseIP("2001:db8::2")
	expected := make([][]byte, 0, 8)
	for _, data := range [][]byte{nil, {1, 2, 3}, bytes.Repeat([]byte{0xfa}, 65515), {1, 2}} {
		for _, isTCP := range []bool{true, false} {
			eth := &layers.Ethernet{
				SrcMAC: make(net.HardwareAddr, 6), DstMAC: make(net.HardwareAddr, 6),
				EthernetType: layers.EthernetTypeIPv6,
			}
			ip := &layers.IPv6{Version: 6, HopLimit: 64, SrcIP: a, DstIP: b}
			var segment gopacket.SerializableLayer
			if isTCP {
				ip.NextHeader = layers.IPProtocolTCP
				tcp := &layers.TCP{SrcPort: 1, DstPort: 2, Seq: 123, Ack: 456, Window: 14600, ACK: true, PSH: true}
				require.NoError(t, tcp.SetNetworkLayerForChecksum(ip))
				segment = tcp
				w.packet(ts, a, b, 1, 2, &tcpHeader{Seq: 123, Ack: 456, Window: 14600, ACK: true, PSH: true}, data)
			} else {
				ip.NextHeader = layers.IPProtocolUDP
				udp := &layers.UDP{SrcPort: 1, DstPort: 2}
				require.NoError(t, udp.SetNetworkLayerForChecksum(ip))
				segment = udp
				w.packet(ts, a, b, 1, 2, nil, data)
			}
			buf := gopacket.NewSerializeBuffer()
			require.NoError(t, gopacket.SerializeLayers(buf,
				gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true},
				eth, ip, segment, gopacket.Payload(data)))
			expected = append(expected, buf.Bytes())
		}
	}
	require.NoError(t, w.Flush())
	reader, err := pcapgo.NewNgReader(&out, pcapgo.DefaultNgReaderOptions)
	require.NoError(t, err)
	require.Equal(t, layers.LinkTypeEthernet, reader.LinkType())
	for _, want := range expected {
		p, ci, readErr := reader.ReadPacketData()
		require.NoError(t, readErr)
		require.Equal(t, ts.UnixNano(), ci.Timestamp.UnixNano())
		require.Equal(t, len(want), ci.Length)
		require.Equal(t, want, p)
	}
	_, _, err = reader.ReadPacketData()
	require.ErrorIs(t, err, io.EOF)
}

func TestCaptureLargeWrite(t *testing.T) {
	var out bytes.Buffer
	w, err := newCaptureWriter(&out)
	require.NoError(t, err)
	c := Conn{pw: w}
	addr := &net.TCPAddr{IP: net.IPv6loopback, Port: 123}
	data := bytes.Repeat([]byte("abc"), 47000)
	c.writePacket(time.Now(), addr, addr, tcpHeader{Seq: 100, ACK: true, PSH: true}, data)
	require.NoError(t, w.Flush())
	r, err := pcapgo.NewNgReader(&out, pcapgo.DefaultNgReaderOptions)
	require.NoError(t, err)
	var received []byte
	for len(received) < len(data) {
		b, _, readErr := r.ReadPacketData()
		require.NoError(t, readErr)
		p := gopacket.NewPacket(b, layers.LayerTypeEthernet, gopacket.Default)
		require.Nil(t, p.ErrorLayer())
		tcp := p.Layer(layers.LayerTypeTCP).(*layers.TCP)
		require.Equal(t, uint32(100+len(received)), tcp.Seq)
		received = append(received, tcp.Payload...)
		require.Equal(t, len(received) == len(data), tcp.PSH)
	}
	require.Equal(t, data, received)
}

func TestCaptureSecretBlockOrdering(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "trace-*")
	require.NoError(t, err)
	w, err := newCaptureWriter(f)
	require.NoError(t, err)
	addr := &net.TCPAddr{IP: net.IPv6loopback, Port: 8554}
	c := Conn{pw: w, f: f, local: addr, remote: addr}
	c.expectingSecrets.Store(1)
	c.processEntry(dumpEntry{direction: dirOutbound, ntp: time.Now(), data: []byte("captured")})
	c.processEntry(dumpEntry{direction: dirSecret, data: []byte("dummy")})
	require.NoError(t, w.Flush())
	require.NoError(t, f.Close())
	data, err := os.ReadFile(f.Name())
	require.NoError(t, err)
	var blocks []uint32
	for len(data) > 0 {
		require.GreaterOrEqual(t, len(data), 12)
		id, size := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:])
		require.GreaterOrEqual(t, int(size), 12)
		require.LessOrEqual(t, int(size), len(data))
		require.Equal(t, size, binary.LittleEndian.Uint32(data[size-4:]))
		if id == 10 {
			require.Equal(t, uint32(0x544c534b), binary.LittleEndian.Uint32(data[8:]))
			require.Equal(t, uint32(5), binary.LittleEndian.Uint32(data[12:]))
			require.Equal(t, []byte("dummy"), data[16:21])
		}
		blocks = append(blocks, id)
		data = data[size:]
	}
	require.Equal(t, []uint32{0x0a0d0d0a, 1, 10, 6}, blocks)
}
