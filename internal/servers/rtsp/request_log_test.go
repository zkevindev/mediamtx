package rtsp

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/stretchr/testify/require"
)

func TestRequestLogRedaction(t *testing.T) {
	u, err := base.ParseURL("rtsp://localhost:8554/camera")
	require.NoError(t, err)
	r := &base.Request{Method: base.Describe, URL: u, Header: base.Header{"Authorization": {"Basic test-secret"}}}
	got := requestLog{r}.String()
	require.Contains(t, got, "<redacted>")
	require.NotContains(t, got, "test-secret")
	require.Equal(t, "Basic test-secret", r.Header["Authorization"][0])
}
