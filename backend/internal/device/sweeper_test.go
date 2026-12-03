package device

import (
	"context"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

func TestRunSweeperMarksGapDevicesOffline(t *testing.T) {
	t0 := time.UnixMilli(1_000_000)
	r, _ := newReg(t0)
	ctx := context.Background()
	_ = r.Hello(ctx, "LAG-1", hello)
	_ = r.Observe("LAG-1", 1, t0, []protocol.Reading{{Metric: 1, Value: 1}})

	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		RunSweeper(sctx, r, 5*time.Millisecond, 10*time.Millisecond, func() time.Time { return t0.Add(100 * time.Millisecond) })
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		if v, _ := r.Get("LAG-1"); v.Status == "offline" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("device never went offline")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("sweeper did not stop")
	}
}
