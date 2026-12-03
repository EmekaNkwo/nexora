package device

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

type recorder struct {
	mu       sync.Mutex
	events   []string
	payloads []any
}

func (r *recorder) Publish(name string, p any) {
	r.mu.Lock()
	r.events = append(r.events, name)
	r.payloads = append(r.payloads, p)
	r.mu.Unlock()
}
func (r *recorder) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

type nopWriter struct{}

func (nopWriter) UpdateStatus(context.Context, string, string, time.Time) error { return nil }
func (nopWriter) Upsert(context.Context, store.Device) error                    { return nil }
func (nopWriter) Insert(context.Context, store.Device) error                    { return nil }

// spyWriter records persisted calls.
type spyWriter struct {
	mu        sync.Mutex
	inserts   []store.Device
	insertErr error
	upserts   []store.Device
	statuses  []string
}

func (w *spyWriter) UpdateStatus(_ context.Context, id, status string, _ time.Time) error {
	w.mu.Lock()
	w.statuses = append(w.statuses, id+":"+status)
	w.mu.Unlock()
	return errors.New("db down") // errors must be logged, not propagated
}
func (w *spyWriter) Insert(_ context.Context, d store.Device) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.insertErr != nil {
		return w.insertErr
	}
	w.inserts = append(w.inserts, d)
	return nil
}
func (w *spyWriter) Upsert(_ context.Context, d store.Device) error {
	w.mu.Lock()
	w.upserts = append(w.upserts, d)
	w.mu.Unlock()
	return nil
}

var hello = protocol.Hello{Type: "cold-storage-sensor", Model: "NX-CS40", Firmware: "2.4.1",
	Location: protocol.Location{Lat: 6.5, Lng: 3.4, City: "Lagos"}}

func newReg(now time.Time) (*Registry, *recorder) {
	rec := &recorder{}
	return NewRegistry(rec, nopWriter{}, func() time.Time { return now }), rec
}

func TestHelloProvisionsOnceThenPatches(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	if err := r.Hello(ctx, "LAG-1000", hello); err != nil {
		t.Fatal(err)
	}
	if err := r.Hello(ctx, "LAG-1000", hello); err != nil {
		t.Fatal(err)
	}
	got := rec.names()
	if len(got) != 2 || got[0] != "device.provisioned" || got[1] != "device.patch" {
		t.Fatalf("events %v", got)
	}
}

func TestHelloRejectsInvalidID(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	if err := r.Hello(context.Background(), "bad id", hello); err == nil {
		t.Fatal("invalid id accepted")
	}
	if len(rec.names()) != 0 {
		t.Fatalf("events %v", rec.names())
	}
}

func TestHelloNameAndPersistence(t *testing.T) {
	rec := &recorder{}
	w := &spyWriter{}
	r := NewRegistry(rec, w, func() time.Time { return time.UnixMilli(1000) })
	h := hello
	h.Location.Site = "Lagos Cold Storage"
	if err := r.Hello(context.Background(), "LAG-1", h); err != nil {
		t.Fatal(err)
	}
	_ = r.Hello(context.Background(), "LAG-2", hello)
	mustWait(t, r)
	v, _ := r.Get("LAG-1")
	if v.Name != "Lagos Cold Storage LAG-1" {
		t.Fatalf("name %q", v.Name)
	}
	if v2, _ := r.Get("LAG-2"); v2.Name != "LAG-2" || v2.Status != "offline" {
		t.Fatalf("view %+v", v2)
	}
	if len(w.upserts) != 2 {
		t.Fatalf("upserts %d", len(w.upserts))
	}
}

func TestHelloResetsSeq(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	reading := []protocol.Reading{{Metric: protocol.MetricTemperature, Value: 4}}
	_ = r.Hello(ctx, "LAG-1000", hello)
	if err := r.Observe("LAG-1000", 50, time.UnixMilli(1000), reading); err != nil {
		t.Fatal(err)
	}
	_ = r.Hello(ctx, "LAG-1000", hello) // device restarted
	if err := r.Observe("LAG-1000", 1, time.UnixMilli(1001), reading); err != nil {
		t.Fatalf("seq 1 after hello rejected: %v", err)
	}
}

func TestObserveUnknownAndStale(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	var ve *protocol.ValidationError
	if err := r.Observe("NOPE", 1, time.UnixMilli(1000), nil); !errors.As(err, &ve) || ve.Reason != protocol.ReasonUnknownDevice {
		t.Fatalf("err %v", err)
	}
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	reading := []protocol.Reading{{Metric: protocol.MetricTemperature, Value: 4.2}}
	if err := r.Observe("LAG-1000", 5, time.UnixMilli(1000), reading); err != nil {
		t.Fatal(err)
	}
	if err := r.Observe("LAG-1000", 5, time.UnixMilli(1001), reading); !errors.As(err, &ve) || ve.Reason != protocol.ReasonStaleSeq {
		t.Fatalf("dup seq err %v", err)
	}
	v, _ := r.Get("LAG-1000")
	if v.Latest["temperature"] != 4.2 || v.LastSeen != 1000 {
		t.Fatalf("view %+v", v)
	}
}

func TestObserveBringsOfflineDeviceOnline(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	_ = r.Observe("LAG-1000", 1, time.UnixMilli(1000), []protocol.Reading{{Metric: 1, Value: 1}})
	_ = r.Observe("LAG-1000", 2, time.UnixMilli(1001), []protocol.Reading{{Metric: 1, Value: 1}})
	want := []string{"device.provisioned", "device.online", "device.status.changed"}
	got := rec.names()
	if len(got) != len(want) {
		t.Fatalf("events %v", got)
	}
	ev := rec.payloads[2].(StatusChangedEvent)
	if ev.From != "offline" || ev.To != "online" || ev.Reason != "telemetry" || ev.DeviceID != "LAG-1000" {
		t.Fatalf("payload %+v", ev)
	}
}

func TestStatusTransitionsEmitOnlyOnChange(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	_ = r.Hello(ctx, "LAG-1000", hello)
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1000})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1001})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", Reason: "signal-loss", TS: 1002})
	want := []string{"device.provisioned", "device.online", "device.status.changed", "device.offline", "device.status.changed"}
	got := rec.names()
	if len(got) != len(want) {
		t.Fatalf("events %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events %v", got)
		}
	}
}

func TestStatusReasonMappingAndUnknownDevice(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	r.Status(ctx, "NOPE", protocol.Status{State: "online", TS: 1})
	if len(rec.names()) != 0 {
		t.Fatalf("events for unknown device %v", rec.names())
	}
	_ = r.Hello(ctx, "LAG-1000", hello)
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1000})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", Reason: "cosmic-rays", TS: 1002})
	off := rec.payloads[len(rec.payloads)-2].(OfflineEvent)
	if off.Reason != "signal-loss" || off.At != 1000 {
		t.Fatalf("offline %+v", off)
	}
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1003})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", Reason: "power", TS: 1004})
	off = rec.payloads[len(rec.payloads)-2].(OfflineEvent)
	if off.Reason != "power" {
		t.Fatalf("offline %+v", off)
	}
}

func TestStatusPersistsAsync(t *testing.T) {
	w := &spyWriter{}
	r := NewRegistry(&recorder{}, w, func() time.Time { return time.UnixMilli(1000) })
	ctx := context.Background()
	_ = r.Hello(ctx, "LAG-1000", hello)
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1000})
	mustWait(t, r)
	if len(w.statuses) != 1 || w.statuses[0] != "LAG-1000:online" {
		t.Fatalf("statuses %v", w.statuses)
	}
}

func TestMarkStale(t *testing.T) {
	now := time.UnixMilli(100_000)
	r, rec := newReg(now)
	ctx := context.Background()
	for _, id := range []string{"A-1", "B-1"} {
		_ = r.Hello(ctx, id, hello)
		r.Status(ctx, id, protocol.Status{State: "online"})
	}
	// lastSeen is server receive time, so make B-1 genuinely old by advancing the clock.
	clock := time.UnixMilli(50_000)
	r.now = func() time.Time { return clock }
	_ = r.Observe("B-1", 1, time.UnixMilli(99_000), []protocol.Reading{{Metric: 1, Value: 1}})
	clock = time.UnixMilli(99_000)
	_ = r.Observe("A-1", 1, time.UnixMilli(1), []protocol.Reading{{Metric: 1, Value: 1}})
	clock = now
	before := len(rec.names())
	ids := r.MarkStale(time.UnixMilli(94_000))
	if len(ids) != 1 || ids[0] != "B-1" {
		t.Fatalf("stale %v", ids)
	}
	if v, _ := r.Get("B-1"); v.Status != "offline" {
		t.Fatalf("B-1 status %s", v.Status)
	}
	got := rec.names()[before:]
	if len(got) != 2 || got[0] != "device.offline" || got[1] != "device.status.changed" {
		t.Fatalf("events %v", got)
	}
	if ids := r.MarkStale(time.UnixMilli(94_000)); len(ids) != 0 {
		t.Fatalf("second sweep %v", ids)
	}
}

func TestObserveUsesServerTimeForLastSeen(t *testing.T) {
	now := time.UnixMilli(200_000)
	r, rec := newReg(now)
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	// A frame stamped hours ago (within the accepted skew window) must not make the device stale.
	oldTS := now.Add(-3 * time.Hour)
	if err := r.Observe("LAG-1000", 1, oldTS, []protocol.Reading{{Metric: 1, Value: 1}}); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.Get("LAG-1000"); v.LastSeen != now.UnixMilli() {
		t.Fatalf("lastSeen %d, want server time %d", v.LastSeen, now.UnixMilli())
	}
	before := len(rec.names())
	if ids := r.MarkStale(now.Add(-6 * time.Second)); len(ids) != 0 {
		t.Fatalf("freshly received device marked stale: %v", ids)
	}
	if len(rec.names()) != before {
		t.Fatalf("flap events %v", rec.names()[before:])
	}
}

func TestLoadIsSilentAndListSorted(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	seen := time.UnixMilli(500)
	r.Load([]store.Device{
		{ID: "B", Status: "online", LastSeenAt: &seen, Type: "gps-tracker"},
		{ID: "A", Status: "offline"},
	})
	l := r.List()
	if len(l) != 2 || l[0].ID != "A" || l[1].ID != "B" || l[1].LastSeen != 500 || l[1].Status != "online" {
		t.Fatalf("list %+v", l)
	}
	if len(rec.names()) != 0 {
		t.Fatalf("events %v", rec.names())
	}
}

func TestListReturnsCopies(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	_ = r.Observe("LAG-1000", 1, time.UnixMilli(1000), []protocol.Reading{{Metric: 1, Value: 4}})
	l := r.List()
	l[0].Latest["temperature"] = 99
	if v, _ := r.Get("LAG-1000"); v.Latest["temperature"] != 4 {
		t.Fatal("List leaked internal map")
	}
}

func mustWait(t *testing.T, r *Registry) {
	t.Helper()
	if err := r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStatusChangedReasons(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	ctx := context.Background()
	_ = r.Hello(ctx, "LAG-1000", hello)
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", TS: 1000})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", TS: 1001})
	on := rec.payloads[2].(StatusChangedEvent)
	off := rec.payloads[4].(StatusChangedEvent)
	if on.To != "online" || on.Reason != "status" {
		t.Fatalf("online %+v", on)
	}
	if off.To != "offline" || off.Reason != "signal-loss" {
		t.Fatalf("offline %+v", off)
	}
}

type blockWriter struct{ release chan struct{} }

func (w blockWriter) UpdateStatus(context.Context, string, string, time.Time) error {
	<-w.release
	return nil
}
func (blockWriter) Upsert(context.Context, store.Device) error { return nil }
func (blockWriter) Insert(context.Context, store.Device) error { return nil }

func TestWaitHonoursContext(t *testing.T) {
	w := blockWriter{release: make(chan struct{})}
	r := NewRegistry(&recorder{}, w, func() time.Time { return time.UnixMilli(1000) })
	_ = r.Hello(context.Background(), "LAG-1000", hello)
	r.Status(context.Background(), "LAG-1000", protocol.Status{State: "online", TS: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := r.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
	close(w.release)
	mustWait(t, r)
}

func TestStatusEventsUseServerTimeAndWhitelistReason(t *testing.T) {
	r, rec := newReg(time.UnixMilli(5000))
	ctx := context.Background()
	_ = r.Hello(ctx, "LAG-1000", hello)
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online", Reason: "<script>alert(1)</script>", TS: 42})
	on := rec.payloads[1].(OnlineEvent)
	onChanged := rec.payloads[2].(StatusChangedEvent)
	if on.At != 5000 || onChanged.At != 5000 {
		t.Fatalf("online at %d / %d, want server time 5000", on.At, onChanged.At)
	}
	if onChanged.Reason != "status" {
		t.Fatalf("unlisted online reason leaked: %q", onChanged.Reason)
	}
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", Reason: "cosmic-rays", TS: 43})
	offChanged := rec.payloads[len(rec.payloads)-1].(StatusChangedEvent)
	if offChanged.Reason != "signal-loss" || offChanged.At != 5000 {
		t.Fatalf("offline changed %+v", offChanged)
	}
	r.Status(ctx, "LAG-1000", protocol.Status{State: "online"})
	r.Status(ctx, "LAG-1000", protocol.Status{State: "offline", Reason: "power"})
	if got := rec.payloads[len(rec.payloads)-1].(StatusChangedEvent).Reason; got != "power" {
		t.Fatalf("whitelisted reason dropped: %q", got)
	}
}

var registration = Registration{ID: "API-1", Name: "Front Door", Type: "motion-sensor", Model: "NX-M1", Firmware: "1.0.0",
	Location: protocol.Location{Lat: 6.5, Lng: 3.4, Site: "Lagos Cold Storage", City: "Lagos", Region: "West Africa"}}

func TestRegisterStoresSynchronouslyAndEmits(t *testing.T) {
	rec := &recorder{}
	w := &spyWriter{}
	r := NewRegistry(rec, w, func() time.Time { return time.UnixMilli(1000) })
	v, err := r.Register(context.Background(), registration)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.inserts) != 1 || w.inserts[0].Origin != store.OriginAPI || w.inserts[0].Name != "Front Door" || w.inserts[0].Status != "offline" {
		t.Fatalf("inserts %+v", w.inserts) // inserted before Register returned, no Wait needed
	}
	if v.Origin != "api" || v.Status != "offline" || v.Name != "Front Door" || len(v.Latest) != 0 || v.Location.Site != "Lagos Cold Storage" {
		t.Fatalf("view %+v", v)
	}
	if got, ok := r.Get("API-1"); !ok || got.Origin != "api" {
		t.Fatalf("get %+v %v", got, ok)
	}
	if got := rec.names(); len(got) != 1 || got[0] != "device.provisioned" {
		t.Fatalf("events %v", got)
	}
	if pe, ok := rec.payloads[0].(ProvisionedEvent); !ok || pe.Device.ID != "API-1" || pe.Device.Origin != "api" {
		t.Fatalf("payload %+v", rec.payloads[0])
	}
}

func TestRegisterDuplicateInMemory(t *testing.T) {
	r, rec := newReg(time.UnixMilli(1000))
	_ = r.Hello(context.Background(), "API-1", hello)
	before := len(rec.names())
	if _, err := r.Register(context.Background(), registration); !errors.Is(err, ErrExists) {
		t.Fatalf("err %v", err)
	}
	if len(rec.names()) != before {
		t.Fatalf("events %v", rec.names())
	}
}

func TestRegisterStoreErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"unique violation maps to ErrExists": {store.ErrDeviceExists, ErrExists},
		"other errors are wrapped":           {errors.New("db down"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			r := NewRegistry(rec, &spyWriter{insertErr: tc.err}, func() time.Time { return time.UnixMilli(1000) })
			_, err := r.Register(context.Background(), registration)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || (tc.want == nil && errors.Is(err, ErrExists)) {
				t.Fatalf("err %v", err)
			}
			if _, ok := r.Get("API-1"); ok || len(rec.names()) != 0 {
				t.Fatalf("device kept or event emitted after failure: %v", rec.names())
			}
		})
	}
}

func TestHelloKeepsNameOfKnownDevice(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	if _, err := r.Register(context.Background(), registration); err != nil {
		t.Fatal(err)
	}
	h := hello
	h.Location.Site = "Elsewhere"
	if err := r.Hello(context.Background(), "API-1", h); err != nil {
		t.Fatal(err)
	}
	v, _ := r.Get("API-1")
	if v.Name != "Front Door" || v.Origin != "api" || v.Location.Site != "Elsewhere" {
		t.Fatalf("view %+v", v)
	}
}

func TestHelloNewDeviceOriginSelfAndLoadCarriesOrigin(t *testing.T) {
	r, _ := newReg(time.UnixMilli(1000))
	_ = r.Hello(context.Background(), "LAG-1", hello)
	if v, _ := r.Get("LAG-1"); v.Origin != "self" {
		t.Fatalf("origin %q", v.Origin)
	}
	r.Load([]store.Device{{ID: "API-2", Origin: store.OriginAPI}, {ID: "OLD-1"}})
	if v, _ := r.Get("API-2"); v.Origin != "api" {
		t.Fatalf("origin %q", v.Origin)
	}
	if v, _ := r.Get("OLD-1"); v.Origin != "self" {
		t.Fatalf("empty origin should default to self, got %q", v.Origin)
	}
}

// racingWriter runs fn inside Insert, simulating traffic that lands while the INSERT is in flight.
type racingWriter struct {
	nopWriter
	fn func()
}

func (w racingWriter) Insert(context.Context, store.Device) error {
	w.fn()
	return nil
}

func TestRegisterMergesHelloThatRacedInsert(t *testing.T) {
	rec := &recorder{}
	var r *Registry
	w := racingWriter{fn: func() {
		_ = r.Hello(context.Background(), "API-1", hello)
		r.Status(context.Background(), "API-1", protocol.Status{State: "online"})
	}}
	r = NewRegistry(rec, w, func() time.Time { return time.UnixMilli(1000) })
	v, err := r.Register(context.Background(), registration)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "online" || v.Origin != "api" || v.Name != "Front Door" {
		t.Fatalf("returned view %+v", v)
	}
	got, _ := r.Get("API-1")
	if got.Status != "online" || got.Origin != "api" || got.Name != "Front Door" || got.LastSeen == 0 {
		t.Fatalf("stored view %+v", got)
	}
	n := 0
	for _, e := range rec.names() {
		if e == "device.provisioned" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("provisioned events = %d in %v", n, rec.names())
	}
}

// ctxWriter fails like pgx would when handed a cancelled context.
type ctxWriter struct{ nopWriter }

func (ctxWriter) Insert(ctx context.Context, _ store.Device) error { return ctx.Err() }

func TestRegisterSurvivesCancelledRequestContext(t *testing.T) {
	r := NewRegistry(&recorder{}, ctxWriter{}, func() time.Time { return time.UnixMilli(1000) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Register(ctx, registration); err != nil {
		t.Fatalf("register with cancelled ctx: %v", err)
	}
	if _, ok := r.Get("API-1"); !ok {
		t.Fatal("device missing from registry")
	}
}
