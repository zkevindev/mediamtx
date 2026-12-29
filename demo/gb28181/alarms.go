package main

import (
	"encoding/json"
	"net/http"
)

// Caller holds p.mu. Retransmissions still require a MANSCDP response.
func (p *platform) addAlarm(a alarm) {
	if a.Serial != "" {
		for _, old := range p.alarms {
			if old == a {
				return
			}
		}
	}
	p.stats.Alarms++
	if len(p.alarms) == 100 {
		p.alarms = p.alarms[1:]
	}
	p.alarms = append(p.alarms, a)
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
