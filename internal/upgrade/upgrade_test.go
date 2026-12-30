package upgrade

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLatestVersionAt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		refs   []string
		status int
		want   string
	}{
		{"versions", []string{
			"refs/heads/v1.90.0",
			"refs/tags/v1.2.11",
			"refs/tags/v1.10.3",
			"refs/tags/v1.10.3^{}",
			"refs/tags/v1.11.0-rc1",
			"refs/tags/v2.0.0",
			"refs/tags/v1.9.99",
		}, http.StatusOK, "1.10.3"},
		{"no official release", []string{"refs/tags/v2.0.0", "refs/tags/v1.0.0-rc1"}, http.StatusOK, ""},
		{"transport failure", nil, http.StatusServiceUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repo/info/refs" ||
					r.URL.Query().Get("service") != "git-upload-pack" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
				w.WriteHeader(tc.status)
				if tc.status != http.StatusOK {
					return
				}
				packet := func(line string) { _, _ = fmt.Fprintf(w, "%04x%s", len(line)+4, line) }
				packet("# service=git-upload-pack\n")
				_, _ = fmt.Fprint(w, "0000")
				hash := strings.Repeat("a", 40)
				packet(hash + " HEAD\x00multi_ack\n")
				for _, name := range tc.refs {
					packet(hash + " " + name + "\n")
				}
				_, _ = fmt.Fprint(w, "0000")
			}))
			defer srv.Close()
			v, err := latestVersionAt(srv.URL + "/repo")
			if tc.want == "" {
				require.Error(t, err)
				require.Nil(t, v)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, v.String())
		})
	}
}
