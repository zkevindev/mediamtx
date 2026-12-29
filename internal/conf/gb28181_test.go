package conf_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
)

func TestGB28181Passthrough(t *testing.T) {
	const source = "udp+gb28181://127.0.0.1:30000?ssrc=1&passthrough=true"
	for _, option := range []string{"record", "alwaysAvailable"} {
		_, err := conf.LoadBytes([]byte("pathDefaults:\n  "+option+": true\npaths:\n  cam:\n    source: "+source+"\n"), nil)
		require.ErrorContains(t, err, "passthrough")
	}
	c, err := conf.LoadBytes([]byte("pathDefaults:\n  record: true\n"), nil)
	require.NoError(t, err)
	_, err = c.ReceiverPath("cam", source, true, false, nil)
	require.ErrorContains(t, err, "passthrough")
}

func TestGB28181Ports(t *testing.T) {
	c, err := conf.LoadBytes([]byte("gb28181PortRange: 30000-30500"), nil)
	require.NoError(t, err)
	first, last, err := c.GB28181Ports()
	require.NoError(t, err)
	require.Equal(t, 30000, first)
	require.Equal(t, 30500, last)
	for _, v := range []string{"0-1", "10-9", "1-65536", "1", "-1", "1-2-3"} {
		_, err = conf.LoadBytes([]byte("gb28181PortRange: '"+v+"'"), nil)
		require.ErrorContains(t, err, "gb28181PortRange", v)
	}
}
