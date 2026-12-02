//go:build !windows

package telemetry

import (
	"net/http"
	"syscall"
	"testing"
	"time"
)

// A FIFO left where the queue goes would block an open forever.
func TestQueueThatIsNotARegularFileIsEmpty(t *testing.T) {
	setup(t, true, http.StatusAccepted)
	path := mustFile(t, queueFile)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	done := make(chan []Event, 1)
	go func() { q, _ := readQueue(); done <- q.Events }()
	select {
	case ev := <-done:
		if len(ev) != 0 {
			t.Errorf("read %d events from a FIFO", len(ev))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readQueue hung on a FIFO")
	}
	if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", Props: map[string]any{}}}); err != nil {
		t.Fatal(err)
	}
	if len(queued(t)) != 1 {
		t.Error("the FIFO was not replaced by a queue")
	}
}
