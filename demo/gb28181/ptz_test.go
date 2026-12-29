package main

import "testing"

func TestPTZ(t *testing.T) {
	for cmd, want := range map[ptzCommand]string{
		{Action: "lensStop"}:                              "A50F0140000000F5",
		{Action: "focusNear", Speed: 64, DurationMS: 250}: "A50F014240000037",
		{Action: "irisClose", Speed: 64, DurationMS: 250}: "A50F01480040003D",
		{Action: "presetSet", Preset: 1}:                  "A50F018100010037",
		{Action: "presetDelete", Preset: 255}:             "A50F018300FF0037",
		{Action: "stop"}:                                  "A50F0100000000B5",
		{Action: "upLeft", Speed: 128, DurationMS: 250}:   "A50F010A808000BF",
		{Action: "zoomIn", Speed: 15, DurationMS: 250}:    "A50F01100000F0B5",
		{Action: "preset", Preset: 5}:                     "A50F01820005003C",
	} {
		if got, err := cmd.encode(); err != nil || got != "<PTZCmd>"+want+"</PTZCmd>" {
			t.Fatalf("%v: %s %v", cmd, got, err)
		}
	}
	for _, cmd := range []ptzCommand{{Action: "stop", Speed: 1}, {Action: "preset"}, {Action: "zoomOut", Speed: 16, DurationMS: 500}, {Action: "up", Speed: 300, DurationMS: 500}, {Action: "down", Speed: 1}, {Action: "unsupported"}} {
		if _, err := cmd.encode(); err == nil {
			t.Fatalf("accepted %v", cmd)
		}
	}
}
