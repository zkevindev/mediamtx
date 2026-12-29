// Package mediaapi calls the local MediaMTX Control API.
package mediaapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
)

// Call sends a v3 request, optionally decoding the JSON response.
func Call(ctx context.Context, base, method, path string, body, result any) (int, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/v3/"+path, &buf)
	if err != nil {
		return 0, err
	}
	if user := os.Getenv("MTX_API_USER"); user != "" {
		req.SetBasicAuth(user, os.Getenv("MTX_API_PASS"))
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return res.StatusCode, fmt.Errorf("MediaMTX %s: %s %s", path, res.Status, msg)
	}
	if result != nil {
		err = json.NewDecoder(res.Body).Decode(result)
	} else {
		// Consume the small acknowledgement so periodic keepalives reuse the connection.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
	}
	return res.StatusCode, err
}
