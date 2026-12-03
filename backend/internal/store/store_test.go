package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/internal/store/storetest"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

func TestDeviceRepo(t *testing.T) {
	pool := storetest.Start(t)
	ctx := context.Background()
	repo := store.NewDeviceRepo(pool)
	d := store.Device{ID: "LAG-1000", Name: "Lagos Cold Store 1", Type: "cold-storage-sensor", Model: "NX-CS40", Firmware: "2.4.1",
		Location: protocol.Location{Lat: 6.5, Lng: 3.4, Site: "Lagos Cold Storage", City: "Lagos", Region: "West Africa"}, Status: "online"}
	if err := repo.Upsert(ctx, d); err != nil {
		t.Fatal(err)
	}
	d.Firmware = "2.5.0"
	if err := repo.Upsert(ctx, d); err != nil {
		t.Fatal(err)
	}
	seen := time.UnixMilli(1_700_000_000_000).UTC()
	if err := repo.UpdateStatus(ctx, "LAG-1000", "offline", seen); err != nil {
		t.Fatal(err)
	}
	all, err := repo.All(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("all=%v err=%v", all, err)
	}
	got := all[0]
	if got.Firmware != "2.5.0" || got.Status != "offline" || got.LastSeenAt == nil || !got.LastSeenAt.Equal(seen) || got.Location.City != "Lagos" {
		t.Fatalf("got %+v", got)
	}
}

func TestTelemetryCopyAndHistory(t *testing.T) {
	pool := storetest.Start(t)
	ctx := context.Background()
	repo := store.NewTelemetryRepo(pool)
	base := time.Now().UTC().Truncate(5 * time.Minute).Add(-30 * time.Minute) // aligned to the 5m bucket width
	var rows []store.Row
	for i := 0; i < 600; i++ { // 10 minutes at 1 Hz
		v := float32(4)
		if i == 300 {
			v = 48 // the spike a mean-only downsample would hide
		}
		rows = append(rows, store.Row{DeviceID: "LAG-1000", TS: base.Add(time.Duration(i) * time.Second), Metric: protocol.MetricTemperature, Value: v})
	}
	n, err := repo.CopyRows(ctx, rows)
	if err != nil || n != 600 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// Redelivery of the same rows must not fail the batch.
	if _, err := repo.CopyRows(ctx, rows[:10]); err != nil {
		t.Fatalf("duplicate copy: %v", err)
	}
	buckets, err := repo.History(ctx, store.SourceRaw, "LAG-1000", protocol.MetricTemperature, base, base.Add(10*time.Minute), 5*time.Minute)
	if err != nil || len(buckets) != 2 {
		t.Fatalf("buckets=%v err=%v", buckets, err)
	}
	if buckets[1].Max != 48 || buckets[1].Min != 4 || buckets[0].Count != 300 {
		t.Fatalf("envelope lost: %+v", buckets)
	}
	agg, err := repo.History(ctx, store.Source1m, "LAG-1000", protocol.MetricTemperature, base, base.Add(10*time.Minute), 5*time.Minute)
	if err != nil || len(agg) != 2 || agg[1].Max != 48 {
		t.Fatalf("1m source: %v err=%v", agg, err)
	}
}
