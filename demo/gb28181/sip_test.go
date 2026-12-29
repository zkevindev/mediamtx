package main

import (
	"testing"
	"time"
)

func TestCatalogFragments(t *testing.T) {
	a := channel{ID: "34020000001310000001"}
	b := channel{ID: "34020000001310000002"}
	old := channel{ID: "34020000001310000003"}
	d := device{catalogSN: "4", pending: map[string]channel{}, Channels: map[string]channel{old.ID: old}}
	total := 2
	d.addCatalog("3", &total, []channel{old})
	d.addCatalog("4", &total, []channel{b, b})
	if d.CatalogComplete || len(d.Channels) != 1 || d.Channels[old.ID] != old {
		t.Fatal("partial catalog replaced live snapshot")
	}
	d.addCatalog("4", &total, []channel{a})
	if !d.CatalogComplete || len(d.Channels) != 2 || d.Channels[a.ID] != a || d.Channels[b.ID] != b {
		t.Fatal("incorrect final snapshot")
	}
	d.catalogSN = "5"
	d.pending = make(map[string]channel)
	total = 0
	d.addCatalog("5", &total, nil)
	if len(d.Channels) != 0 {
		t.Fatal("stale channels after empty catalog")
	}
}

func TestHeartbeatExpiry(t *testing.T) {
	now := time.Now()
	p := platform{config: config{heartbeatTimeout: time.Minute}, devices: map[string]*device{
		"alive":  {LastSeen: now, Expires: now.Add(time.Hour)},
		"silent": {LastSeen: now.Add(-2 * time.Minute), Expires: now.Add(time.Hour)},
	}}
	p.expire(now)
	if p.devices["alive"] == nil || p.devices["silent"] != nil || p.stats.Expirations != 1 {
		t.Fatal("incorrect heartbeat expiry")
	}
}

func TestKeyFrameRateLimit(t *testing.T) {
	now := time.Now()
	var a, b call
	if !a.reserveKeyFrame(now) || !b.reserveKeyFrame(now) ||
		a.reserveKeyFrame(now.Add(time.Second)) || !a.reserveKeyFrame(now.Add(2*time.Second)) {
		t.Fatal("expected a separate two-second cooldown for each channel")
	}
}
