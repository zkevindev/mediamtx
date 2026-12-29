package main

import (
	"encoding/hex"
	"net/http"
)

// Time is the terminal's Beijing wall clock in YYMMDDhhmmss, or empty
// when a terminal without a fix has not yet set its clock.
type location struct {
	Time       string  `json:"time"`
	Positioned bool    `json:"positioned"`
	Latitude   float64 `json:"latitude"`
	Longitude  float64 `json:"longitude"`
	Altitude   uint16  `json:"altitude"`
	Speed      float64 `json:"speed"`
	Direction  uint16  `json:"direction"`
	Alarm      uint32  `json:"alarm"`
	Status     uint32  `json:"status"`
}

func parseLocation(b []byte) (location, error) {
	if len(b) < 28 {
		return location{}, errFrame
	}
	status := be.Uint32(b[4:])
	l := location{
		Alarm: be.Uint32(b), Status: status, Positioned: status&2 != 0,
		Latitude: float64(be.Uint32(b[8:])) / 1e6, Longitude: float64(be.Uint32(b[12:])) / 1e6,
		Altitude: be.Uint16(b[16:]), Speed: float64(be.Uint16(b[18:])) / 10,
		Direction: be.Uint16(b[20:]), Time: hex.EncodeToString(b[22:28]),
	}
	if l.Latitude > 90 || l.Longitude > 180 {
		return location{}, errFrame
	}
	if status&4 != 0 {
		l.Latitude = -l.Latitude
	}
	if status&8 != 0 {
		l.Longitude = -l.Longitude
	}
	if l.Time == "000000000000" {
		l.Time = ""
	} else if _, err := parseTime(l.Time); err != nil {
		return location{}, errFrame
	}
	return l, nil
}

// Validate every length-delimited 0x0704 report before updating counters.
// Replayed blind-area positions must not roll back the last live fix.
func (t *terminal) report(m message) error {
	b := m.body
	count, backfill := 1, false
	if m.id == 0x0704 {
		if len(b) < 3 || b[2] > 1 {
			return errFrame
		}
		count, backfill, b = int(be.Uint16(b)), b[2] == 1, b[3:]
		if count == 0 || count > len(b)/30 {
			return errFrame
		}
	}
	var latest location
	for range count {
		size := len(b)
		if m.id == 0x0704 {
			if len(b) < 2 {
				return errFrame
			}
			size, b = int(be.Uint16(b)), b[2:]
			if size > len(b) {
				return errFrame
			}
		}
		l, err := parseLocation(b[:size])
		if err != nil {
			return err
		}
		if l.Time >= latest.Time {
			latest = l
		}
		b = b[size:]
	}
	if len(b) != 0 {
		return errFrame
	}
	t.p.mu.Lock()
	defer t.p.mu.Unlock()
	t.info.Reports += uint64(count)
	if backfill {
		t.info.Backfilled += uint64(count)
	}
	if m.id == 0x0200 || latest.Time > t.info.Time || t.info.Reports == uint64(count) {
		t.info.location = latest
	}
	return nil
}

func (t *terminal) queryLocation(w http.ResponseWriter, r *http.Request) {
	b, err := t.command(r.Context(), 0x8201, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	l, err := parseLocation(b[2:])
	if err != nil {
		http.Error(w, "invalid location reply", http.StatusBadGateway)
		return
	}
	writeJSON(w, l)
}
