package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"time"
)

func (p *platform) media(ctx context.Context, method, path string, body any, result any) (int, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, p.api+"/v3/"+path, &buf)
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

func (p *platform) openMedia(ctx context.Context, c *call) (int, error) {
	bind, err := netip.ParseAddrPort(p.mediaAddr)
	if err != nil {
		return 0, err
	}
	body := map[string]any{"stream": c.Path, "ip": bind.Addr().String(), "port": bind.Port(),
		"timeout": p.mediaTimeout, "ssrc": c.SSRC, "multiplex": true, "transport": c.Transport}
	if c.DownloadSpeed != 0 {
		body["record"] = true
	}
	var result struct {
		Data struct {
			ID, SSRC, Stream             string
			Port                         int
			Listening, Multiplex, Record bool
		}
	}
	if _, err = p.media(ctx, http.MethodPost, "gb28181/open", body, &result); err != nil {
		return 0, err
	}
	item := result.Data
	if item.ID == "" || item.Stream != c.Path {
		return 0, fmt.Errorf("unexpected MediaMTX session")
	}
	c.sessionID = item.ID
	if c.DownloadSpeed != 0 && !item.Record {
		return 0, fmt.Errorf("receiver recording is disabled")
	}
	if !item.Listening || !item.Multiplex || item.Port == 0 || item.SSRC != c.SSRC {
		return 0, fmt.Errorf("unexpected MediaMTX listener")
	}
	return item.Port, nil
}

func (p *platform) closeMedia(ctx context.Context, c *call) error {
	body := map[string]string{"stream": c.Path, "id": c.sessionID}
	status, err := p.media(ctx, http.MethodPost, "gb28181/close", body, nil)
	// A stale BYE must never tear down a replacement session.
	if status == http.StatusNotFound || status == http.StatusConflict {
		return nil
	}
	return err
}

func (p *platform) keepAliveMedia(ctx context.Context, c *call) error {
	body := map[string]string{"stream": c.Path, "id": c.sessionID}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err := p.media(ctx, http.MethodPost, "gb28181/keepalive", body, nil)
	return err
}

type mediaState struct {
	ID                string
	Stream            string
	InboundRTPPackets uint64
	Online            bool
	WaitingKeyFrame   bool
}

func (p *platform) mediaStatus(ctx context.Context) (map[string]mediaState, error) {
	var res struct {
		Data []mediaState
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := p.media(ctx, http.MethodGet, "gb28181/list", nil, &res); err != nil {
		return nil, err
	}
	status := make(map[string]mediaState, len(res.Data))
	for _, item := range res.Data {
		status[item.ID] = item
	}
	return status, nil
}

// Snapshot calls before fetching the list. A concurrent INVITE or a
// replacement receiver for the same path must never be stopped by this poll.
func (p *platform) reconcileMedia(ctx context.Context) {
	p.mu.Lock()
	active := make(map[string]*call)
	var retry []*call
	for _, c := range p.calls {
		if c.dialog != nil {
			active[c.sessionID] = c
		} else if c.retryClose {
			retry = append(retry, c)
		}
	}
	p.mu.Unlock()
	for _, c := range retry {
		if err := p.stop(c, false); err != nil {
			log.Print(err)
		}
	}
	if len(active) == 0 {
		return
	}
	status, err := p.mediaStatus(ctx)
	if err != nil {
		log.Print(err)
		return
	}
	for id, c := range active {
		state, ok := status[id]
		if !ok {
			if p.replacePlayback(ctx, c, status) {
				continue
			}
			if err := p.stop(c, true); err != nil {
				log.Print(err)
			}
			continue
		}
		p.mu.Lock()
		if c.recovery != nil && c.cancelKeepAlive == nil && state.Online {
			c.recovery.observe(time.Now(), state.InboundRTPPackets)
		}
		if !state.WaitingKeyFrame {
			c.keyFrameRequested = false
		}
		request := c.playback == nil && state.WaitingKeyFrame && p.calls[c.Path] == c && c.dialog != nil &&
			!c.keyFrameRequested && c.reserveKeyFrame(time.Now())
		p.mu.Unlock()
		if request {
			// A device that ignores MESSAGE must not delay other channels.
			go func() {
				if err := p.requestKeyFrame(ctx, c); err != nil {
					log.Printf("%s: keyframe request failed: %v", c.Path, err)
				}
			}()
		}
	}
}
