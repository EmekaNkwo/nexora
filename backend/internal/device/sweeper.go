package device

import (
	"context"
	"time"
)

// gapMultiplier is how many report intervals of silence mark a device offline.
const gapMultiplier = 3

// RunSweeper marks devices offline when silent for 3 report intervals, checking every interval until ctx ends.
func RunSweeper(ctx context.Context, r *Registry, interval, reportInterval time.Duration, now func() time.Time) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			//nolint:contextcheck // deliberate: MarkStale persists detached with its own timeout so writes outlive the sweeper ctx
			r.MarkStale(now().Add(-gapMultiplier * reportInterval))
		}
	}
}
