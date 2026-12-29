package test

import (
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func multicastInterface(t *testing.T, local net.IP) string {
	t.Helper()

	intfs, err := net.Interfaces()
	require.NoError(t, err)

	for _, intf := range intfs {
		addrs, addrErr := intf.Addrs()
		require.NoError(t, addrErr)
		for _, addr := range addrs {
			if n, ok := addr.(*net.IPNet); ok && n.IP.Equal(local) {
				return intf.Name
			}
		}
	}

	t.Fatalf("unable to find the outgoing multicast interface for %v", local)
	return ""
}

// DialUDPSource returns a test publisher and the matching source address.
// Use the sender's actual route since the first multicast-capable interface
// may be a loopback or tunnel, and loopback aliases vary by platform.
func DialUDPSource(t *testing.T, scenario string, port string) (net.Conn, string) {
	t.Helper()

	dest := "127.0.0.1:" + port
	if strings.HasPrefix(scenario, "multicast") {
		dest = "238.0.0.1:" + port
	}
	conn, err := net.Dial("udp4", dest)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	local := conn.LocalAddr().(*net.UDPAddr).IP
	switch scenario {
	case "multicast with interface":
		dest += "?interface=" + multicastInterface(t, local)
	case "multicast with all interfaces":
		dest += "?interface=all"
	case "unicast with source":
		dest += "?source=" + local.String()
	}
	return conn, dest
}
