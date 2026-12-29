package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
)

const alarmLimit = 100

// Caller holds p.mu. Retransmissions still require a MANSCDP response.
func (p *platform) addAlarm(a alarm) bool {
	if a.Serial != "" {
		for _, old := range p.alarms {
			if old == a {
				return false
			}
		}
	}
	p.stats.Alarms++
	if len(p.alarms) == alarmLimit {
		p.alarms = p.alarms[1:]
	}
	p.alarms = append(p.alarms, a)
	return true
}

func (p *platform) alarmRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /alarms", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id, ch := q.Get("device"), q.Get("target")
		out := []alarm{}
		p.mu.Lock()
		for _, a := range p.alarms {
			if (id == "" || a.Device == id) && (ch == "" || a.DeviceID == ch) {
				out = append(out, a)
			}
		}
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /devices/{device}/alarm/{channel}", func(w http.ResponseWriter, r *http.Request) {
		t, ok := p.target(w, r)
		if !ok {
			return
		}
		var c struct {
			Action string `json:"action"`
		}
		if !readCommand(w, r, &c) {
			return
		}
		cmd := map[string]string{
			"arm":    "<GuardCmd>SetGuard</GuardCmd>",
			"disarm": "<GuardCmd>ResetGuard</GuardCmd>",
			"reset":  "<AlarmCmd>ResetAlarm</AlarmCmd>",
		}[c.Action]
		if cmd == "" {
			http.Error(w, "expected arm, disarm or reset", 400)
			return
		}
		if err := p.deviceControl(r.Context(), t, cmd); err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

func (p *platform) loadAlarms() error {
	if p.alarmFile == "" {
		return nil
	}
	data, err := os.ReadFile(p.alarmFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, &p.alarms); err != nil {
		return err
	}
	if len(p.alarms) > alarmLimit {
		p.alarms = append([]alarm(nil), p.alarms[len(p.alarms)-alarmLimit:]...)
	}
	return nil
}

// Serialize snapshots before copying so an older write cannot undo a newer
// one. Network handlers can still use p.mu while the file is being written.
func (p *platform) saveAlarms() error {
	p.alarmFileMu.Lock()
	defer p.alarmFileMu.Unlock()
	p.mu.Lock()
	items := append([]alarm(nil), p.alarms...)
	p.mu.Unlock()
	f, err := os.CreateTemp(filepath.Dir(p.alarmFile), ".gb-alarms-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(items)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), p.alarmFile)
}
