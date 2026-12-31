package httpp_test

import (
	"bytes"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/logger"
	"github.com/bluenviron/mediamtx/internal/protocols/httpp"
)

func TestServerRedactsResponseHeaders(t *testing.T) {
	l := &testLogger{}

	s := &httpp.Server{
		Address:      "127.0.0.1:4556",
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		Parent:       l,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Set-Cookie", "session=secret")
			w.Header().Set("X-Api-Key", "secret-key")
			w.Header().Set("X-Other", "visible")
			w.WriteHeader(http.StatusOK)
		}),
	}
	require.NoError(t, s.Initialize())
	defer s.Close()

	res, err := http.Get("http://127.0.0.1:4556/")
	require.NoError(t, err)
	res.Body.Close()

	l.mutex.Lock()
	defer l.mutex.Unlock()

	var out string
	for _, line := range l.lines {
		if strings.Contains(line, "[s->c]") {
			out = line
		}
	}
	require.Contains(t, out, "Set-Cookie: <redacted>")
	require.Contains(t, out, "X-Api-Key: <redacted>")
	require.Contains(t, out, "X-Other: visible")
	require.NotContains(t, out, "secret")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServerSkipsDebugLoggingWhenDisabled(t *testing.T) {
	var out syncBuffer
	l := &logger.Logger{
		Level:        logger.Info,
		Destinations: []logger.Destination{logger.DestinationStdout},
		Stdout:       &out,
	}
	require.NoError(t, l.Initialize())
	defer l.Close()

	wrapped := &logger.InlineWriter{Parent: l, Prefix: "[test]"}
	s := &httpp.Server{
		Address:      "127.0.0.1:4557",
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		Parent:       wrapped,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}),
	}
	require.NoError(t, s.Initialize())
	defer s.Close()

	res, err := http.Get("http://127.0.0.1:4557/")
	require.NoError(t, err)
	res.Body.Close()
	require.Empty(t, out.String())

	// Reloading to Debug must immediately re-enable request/response logging.
	l.Level = logger.Debug
	require.NoError(t, l.Reload())

	res, err = http.Get("http://127.0.0.1:4557/")
	require.NoError(t, err)
	res.Body.Close()
	require.Contains(t, out.String(), "[c->s]")
	require.Contains(t, out.String(), "[s->c]")
}
