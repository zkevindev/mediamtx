package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"strconv"
	"time"
)

type photoUpload struct {
	id       uint32
	channel  byte
	serial   uint16
	parts    [][]byte
	received int
}

// The media ID is only in the first fragment. Accept subsequent fragments
// from that group, including retransmissions after the last fragment.
func (u *photoUpload) add(m message) ([]byte, error) {
	index, total := m.index, m.total
	if total == 0 {
		index, total = 1, 1
	}
	if index == 1 {
		if len(m.body) < 8 || be.Uint32(m.body) != u.id || m.body[7] != u.channel {
			return nil, nil
		}
		if m.body[4] != 0 || m.body[5] != 0 {
			return nil, errors.New("expected a JPEG upload")
		}
		if u.parts == nil {
			u.serial = m.serial
			u.parts = make([][]byte, total)
		}
	}
	if len(u.parts) != int(total) || (m.serial != u.serial && m.serial != u.serial+index-1) {
		return nil, nil
	}
	if len(m.body) == 0 {
		return nil, errFrame
	}
	if existing := u.parts[index-1]; existing != nil {
		if !bytes.Equal(existing, m.body) {
			return nil, errors.New("conflicting photo fragments")
		}
		return nil, nil
	}
	u.parts[index-1] = m.body
	u.received++
	if u.received != len(u.parts) {
		return nil, nil
	}
	return bytes.Join(u.parts, nil), nil
}

// 0x8800 carries the media ID, a one-byte count and the missing WORD indices.
// At most 255 indices can be missing once the first fragment is known.
func (u *photoUpload) response() []byte {
	b := append(be.AppendUint32(nil, u.id), 0)
	if u.parts == nil {
		b[4] = 1
		return be.AppendUint16(b, 1)
	}
	for i, part := range u.parts {
		if part == nil {
			b[4]++
			b = be.AppendUint16(b, uint16(i+1))
		}
	}
	return b
}

func decodePhoto(data []byte, version int) ([]byte, error) {
	offset := 8
	if version != 2011 {
		offset += 28 // 2013/2019 include the basic location block.
	}
	if len(data) <= offset {
		return nil, errFrame
	}
	raw := data[offset:]
	// Check dimensions before the decoder allocates pixel buffers.
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > 16_000_000 {
		return nil, errors.New("invalid or oversized JPEG")
	}
	if _, err = jpeg.Decode(bytes.NewReader(raw)); err != nil {
		return nil, errors.New("incomplete JPEG")
	}
	return raw, nil
}

func (t *terminal) snapshot(ctx context.Context, channel byte) (*photoUpload, []byte, error) {
	q := &pending{reply: make(chan message, maxFragments+2)}
	defer t.finish(q)
	// 0x8801: one photo, immediate upload, medium JPEG quality.
	body := []byte{channel, 0, 1, 0, 0, 0, 1, 5, 128, 64, 64, 128}
	if err := t.send(0x8801, body, q); err != nil {
		return nil, nil, err
	}
	var upload *photoUpload
	retry := time.NewTimer(time.Second)
	retry.Stop()
	defer retry.Stop()
	attempts := 0
	for {
		select {
		case m := <-q.reply:
			switch m.id {
			case 0x0001:
				return nil, nil, fmt.Errorf("terminal rejected snapshot (result %d)", m.body[4])
			case 0x0805:
				if m.body[2] != 0 {
					return nil, nil, fmt.Errorf("snapshot failed (result %d)", m.body[2])
				}
				if len(m.body) != 9 || be.Uint16(m.body[3:]) != 1 {
					return nil, nil, errors.New("expected one snapshot ID")
				}
				if upload == nil {
					upload = &photoUpload{id: be.Uint32(m.body[5:]), channel: channel}
				}
			case 0x0800:
				// The 0x0805 reply assigns an ID before the camera has taken
				// the photo. Start the retry clock only on actual upload activity.
				if upload != nil && be.Uint32(m.body) == upload.id && m.body[7] == channel && attempts < 2 {
					retry.Reset(time.Second)
				}
			case 0x0801:
				if upload == nil {
					continue
				}
				previous := upload.received
				data, err := upload.add(m)
				if err != nil {
					return nil, nil, err
				}
				if data == nil {
					// Stale or duplicate fragments do not advance this upload.
					if upload.received > previous && attempts < 2 {
						retry.Reset(500 * time.Millisecond)
					}
					continue
				}
				raw, err := decodePhoto(data, t.info.Version)
				if err != nil {
					return nil, nil, err
				}
				if err = t.send(0x8800, upload.response(), nil); err != nil {
					return nil, nil, err
				}
				return upload, raw, nil
			}
		case <-retry.C:
			if err := t.send(0x8800, upload.response(), nil); err != nil {
				return nil, nil, err
			}
			attempts++
			if attempts < 2 {
				retry.Reset(time.Second)
			}
		case <-t.done:
			return nil, nil, errors.New("terminal disconnected")
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

func (t *terminal) capture(w http.ResponseWriter, r *http.Request) {
	ch, err := parseChannel(r.PathValue("channel"))
	if err != nil {
		http.Error(w, "invalid channel", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	upload, raw, err := t.snapshot(ctx, ch)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-JT808-Media-ID", strconv.FormatUint(uint64(upload.id), 10))
	w.Header().Set("X-JT808-Fragments", strconv.Itoa(upload.received))
	w.Write(raw)
}
