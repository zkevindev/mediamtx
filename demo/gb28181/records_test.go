package main

import "testing"

func TestRecordInfo(t *testing.T) {
	q := &recordQuery{target: target{channel: "cam"}, total: -1, seen: make(map[recording]bool), done: make(chan struct{})}
	two := 2
	a := recording{DeviceID: "cam", StartTime: "a", EndTime: "b"}
	b := recording{DeviceID: "cam", StartTime: "b", EndTime: "c"}
	q.add(&two, []recording{b, b}, "")
	select {
	case <-q.done:
		t.Fatal("duplicate fragment completed the query")
	default:
	}
	q.add(&two, []recording{a}, "")
	q.add(nil, nil, "ERROR")
	select {
	case <-q.done:
	default:
		t.Fatal("incomplete query")
	}
	if len(q.seen) != 2 || q.err != "" {
		t.Fatal(q.err)
	}
	for _, n := range []int{-1, 0, 4097} {
		v := &recordQuery{total: -1, done: make(chan struct{})}
		v.add(&n, nil, "")
		select {
		case <-v.done:
		default:
			t.Fatal("query should finish")
		}
		if (v.err == "") != (n == 0) {
			t.Fatalf("wrong result for count %d", n)
		}
	}
}
