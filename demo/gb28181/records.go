package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"
)

type recordRange struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func readRange(w http.ResponseWriter, r *http.Request) *recordRange {
	var v recordRange
	if !readCommand(w, r, &v) {
		return nil
	}
	if v.Start.Unix() <= 0 || v.End.Unix() <= v.Start.Unix() ||
		v.Start.Nanosecond() != 0 || v.End.Nanosecond() != 0 {
		http.Error(w, "expected increasing RFC3339 start and end at whole seconds", 400)
		return nil
	}
	return &v
}

type recording struct {
	DeviceID  string `json:"channel"`
	Name      string `json:"name"`
	StartTime string `json:"start"`
	EndTime   string `json:"end"`
	Type      string `json:"type"`
	FilePath  string `json:"filePath,omitempty"`
}

type recordQuery struct {
	target
	total int
	seen  map[recording]bool
	done  chan struct{}
	err   string
}

// Fragments can arrive before the MESSAGE transaction completes. Hold p.mu
// until the complete snapshot is published, then ignore retransmissions.
func (q *recordQuery) add(total *int, items []recording, result string) {
	select {
	case <-q.done:
		return
	default:
	}
	if result == "ERROR" || total == nil || *total < 0 || *total > 4096 || (q.total >= 0 && q.total != *total) {
		q.err = "invalid or oversized RecordInfo response"
		close(q.done)
		return
	}
	q.total = *total
	for _, item := range items {
		if item.DeviceID != q.channel || item.StartTime == "" || item.EndTime == "" {
			q.err = "invalid RecordInfo item"
			break
		}
		q.seen[item] = true
		if len(q.seen) > q.total {
			q.err = "inconsistent RecordInfo count"
			break
		}
	}
	if q.err != "" || len(q.seen) == q.total {
		close(q.done)
	}
}

func (p *platform) records(w http.ResponseWriter, r *http.Request) {
	t, ok := p.target(w, r)
	if !ok {
		return
	}
	span := readRange(w, r)
	if span == nil {
		return
	}
	sn := fmt.Sprint(p.serial.Add(1))
	q := &recordQuery{target: t, total: -1, seen: make(map[recording]bool), done: make(chan struct{})}
	p.mu.Lock()
	if p.queries == nil {
		p.queries = make(map[string]*recordQuery)
	}
	p.queries[sn] = q
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.queries, sn); p.mu.Unlock() }()
	const layout = "2006-01-02T15:04:05"
	body := fmt.Sprintf("<Query><CmdType>RecordInfo</CmdType><SN>%s</SN><DeviceID>%s</DeviceID>"+
		"<StartTime>%s</StartTime><EndTime>%s</EndTime><Type>all</Type></Query>",
		sn, t.channel, span.Start.Format(layout), span.End.Format(layout))
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := p.sendXML(ctx, t, body); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	select {
	case <-ctx.Done():
		http.Error(w, "incomplete RecordInfo response", 504)
		return
	case <-q.done:
	}
	if q.err != "" {
		http.Error(w, q.err, 502)
		return
	}
	items := make([]recording, 0, len(q.seen))
	for item := range q.seen {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].StartTime < items[j].StartTime })
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(items)
}

func (p *platform) record(w http.ResponseWriter, r *http.Request) {
	t, ok := p.target(w, r)
	if !ok {
		return
	}
	action := "Record"
	if r.Method == http.MethodDelete {
		action = "StopRecord"
	}
	if err := p.deviceControl(r.Context(), t, "<RecordCmd>"+action+"</RecordCmd>"); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (p *platform) recordRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /devices/{device}/records/{channel}", p.records)
	mux.HandleFunc("POST /devices/{device}/record/{channel}", p.record)
	mux.HandleFunc("DELETE /devices/{device}/record/{channel}", p.record)
	mux.HandleFunc("POST /devices/{device}/playback/{channel}", func(w http.ResponseWriter, r *http.Request) {
		if span := readRange(w, r); span != nil {
			p.openCall(w, r, span, 0)
		}
	})
	mux.HandleFunc("POST /devices/{device}/download/{channel}", func(w http.ResponseWriter, r *http.Request) {
		speed := 1
		if v := r.URL.Query().Get("speed"); v != "" {
			var err error
			speed, err = strconv.Atoi(v)
			if err != nil || (speed != 1 && speed != 2 && speed != 4) {
				http.Error(w, "expected download speed 1, 2 or 4", http.StatusBadRequest)
				return
			}
		}
		if span := readRange(w, r); span != nil {
			p.openCall(w, r, span, speed)
		}
	})
	mux.HandleFunc("DELETE /devices/{device}/download/{channel}", p.closeCall("gb-download/"))
	mux.HandleFunc("POST /devices/{device}/playback/{channel}/control", p.controlPlayback)
	mux.HandleFunc("DELETE /devices/{device}/playback/{channel}", p.closeCall("gb-playback/"))
}
