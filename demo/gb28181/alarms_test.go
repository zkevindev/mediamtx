package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestAlarmPersistence(t *testing.T) {
	c := config{alarmFile: filepath.Join(t.TempDir(), "alarms.json")}
	p := platform{config: c}
	if err := p.loadAlarms(); err != nil {
		t.Fatal(err)
	}
	for i := range 101 {
		p.addAlarm(alarm{Serial: strconv.Itoa(i), AlarmDescription: "移动侦测"})
	}
	if err := p.saveAlarms(); err != nil {
		t.Fatal(err)
	}
	next := platform{config: c}
	if err := next.loadAlarms(); err != nil {
		t.Fatal(err)
	}
	if len(next.alarms) != 100 || next.alarms[0].Serial != "1" || next.addAlarm(p.alarms[99]) || next.stats.Alarms != 0 {
		t.Fatal("lost bounded history or duplicate detection")
	}
	if err := os.WriteFile(c.alarmFile, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if next.loadAlarms() == nil {
		t.Fatal("accepted corrupt history")
	}
}
