package mpegts_test

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	mpegtslib "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	tscodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/staticsources/mpegts"
	"github.com/bluenviron/mediamtx/internal/test"
)

func TestSourceUDP(t *testing.T) {
	for _, ca := range []string{
		"unicast",
		"multicast",
		"multicast with interface",
		"multicast with all interfaces",
		"unicast with source",
	} {
		t.Run(ca, func(t *testing.T) {
			conn, dest := test.DialUDPSource(t, ca, "9001")
			p := &test.StaticSourceParent{}
			p.Initialize()
			defer p.Close()

			so := &mpegts.Source{
				ReadTimeout: conf.Duration(10 * time.Second),
				Parent:      p,
			}

			done := make(chan struct{})
			defer func() { <-done }()

			ctx, ctxCancel := context.WithCancel(context.Background())
			defer ctxCancel()

			reloadConf := make(chan *conf.Path)

			go func() {
				so.Run(defs.StaticSourceRunParams{ //nolint:errcheck
					Context:        ctx,
					ResolvedSource: "udp+mpegts://" + dest,
					Conf:           &conf.Path{},
					ReloadConf:     reloadConf,
				})
				close(done)
			}()

			// ReloadConf is serviced only after the socket is bound.
			select {
			case reloadConf <- nil:
			case <-done:
				t.Fatal("MPEG-TS source exited before binding the socket")
			case <-time.After(2 * time.Second):
				t.Fatal("MPEG-TS source did not start")
			}

			track := &mpegtslib.Track{
				Codec: &tscodecs.H264{},
			}

			bw := bufio.NewWriter(conn)
			w := &mpegtslib.Writer{W: bw, Tracks: []*mpegtslib.Track{track}}
			err := w.Initialize()
			require.NoError(t, err)

			err = w.WriteH264(track, 0, 0, [][]byte{{ // IDR
				5, 1,
			}})
			require.NoError(t, err)

			err = bw.Flush()
			require.NoError(t, err)

			err = w.WriteH264(track, 0, 0, [][]byte{{ // non-IDR
				5, 2,
			}})
			require.NoError(t, err)

			err = bw.Flush()
			require.NoError(t, err)

			select {
			case <-p.Unit:
			case <-time.After(2 * time.Second):
				t.Fatal("no MPEG-TS access unit")
			}

			require.Equal(t, defs.StaticSourceInfo{}, so.Info())
		})
	}
}

func TestSourceUnixSocket(t *testing.T) {
	for _, ca := range []string{
		"relative",
		"absolute",
	} {
		t.Run(ca, func(t *testing.T) {
			var pa string
			if ca == "relative" {
				pa = "test_mpegts.sock"
			} else {
				pa = filepath.Join(t.TempDir(), "ts")
			}

			func() {
				p := &test.StaticSourceParent{}
				p.Initialize()
				defer p.Close()

				so := &mpegts.Source{
					ReadTimeout: conf.Duration(10 * time.Second),
					Parent:      p,
				}

				done := make(chan struct{})
				defer func() { <-done }()

				ctx, ctxCancel := context.WithCancel(context.Background())
				defer ctxCancel()

				go func() {
					so.Run(defs.StaticSourceRunParams{ //nolint:errcheck
						Context:        ctx,
						ResolvedSource: "unix+mpegts://" + pa,
						Conf:           &conf.Path{},
					})
					close(done)
				}()

				time.Sleep(50 * time.Millisecond)

				_, err := os.Stat(pa)
				require.NoError(t, err)

				conn, err := net.Dial("unix", pa)
				require.NoError(t, err)

				track := &mpegtslib.Track{
					Codec: &tscodecs.H264{},
				}

				bw := bufio.NewWriter(conn)
				w := &mpegtslib.Writer{W: bw, Tracks: []*mpegtslib.Track{track}}
				err = w.Initialize()
				require.NoError(t, err)

				err = w.WriteH264(track, 0, 0, [][]byte{{ // IDR
					5, 1,
				}})
				require.NoError(t, err)

				err = bw.Flush()
				require.NoError(t, err)

				conn.Close() // trigger a flush

				<-p.Unit
			}()

			_, err := os.Stat(pa)
			require.Error(t, err)
		})
	}
}
