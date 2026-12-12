package automod

import (
	"testing"
	"time"
)

func TestImageJobsBoundAndDrain(t *testing.T) {
	var j imageJobs
	if !j.admit() || !j.admit() || j.admit() {
		t.Fatal("bad concurrency bound")
	}
	done := make(chan struct{})
	go func() { j.stop(); close(done) }()
	select {
	case <-done:
		t.Fatal("stop did not wait")
	case <-time.After(20 * time.Millisecond):
	}
	j.done()
	j.done()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not drain")
	}
	if j.admit() {
		t.Fatal("admitted after stop")
	}
}
