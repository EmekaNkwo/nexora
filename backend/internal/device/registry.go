// Package device holds the in-memory device registry and derives device status.
package device

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/EmekaNkwo/nexora/backend/internal/bus"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	statusOnline  = "online"
	statusOffline = "offline"

	reasonSignalLoss = "signal-loss"
	reasonTelemetry  = "telemetry"
	reasonStatus     = "status"

	persistTimeout = 5 * time.Second
)

var offlineReasons = map[string]bool{"signal-loss": true, "power": true, "network-outage": true, "injected": true}

// Publisher delivers events to subscribers.
type Publisher interface {
	Publish(name string, payload any)
}

// StatusWriter persists device state.
type StatusWriter interface {
	UpdateStatus(ctx context.Context, id, status string, lastSeen time.Time) error
	Upsert(ctx context.Context, d store.Device) error
	Insert(ctx context.Context, d store.Device) error
}

// ErrExists is returned by Register when the device id is already known.
var ErrExists = errors.New("device already exists")

// Registration is the caller-supplied description of a device registered through the API.
type Registration struct {
	ID, Name, Type, Model, Firmware string
	Location                        protocol.Location
}

var _ StatusWriter = (*store.DeviceRepo)(nil)

// View is the wire view of a device; JSON names match the frontend Device type where they overlap.
type View struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Type     string             `json:"type"`
	Model    string             `json:"model"`
	Firmware string             `json:"firmwareVersion"`
	Location protocol.Location  `json:"location"`
	Status   string             `json:"status"`
	Origin   string             `json:"origin"`
	LastSeen int64              `json:"lastSeen"`
	Latest   map[string]float64 `json:"latest"`
	Seq      uint64             `json:"-"`
}

func (v View) clone() View {
	latest := make(map[string]float64, len(v.Latest))
	for k, val := range v.Latest {
		latest[k] = val
	}
	v.Latest = latest
	return v
}

type event struct {
	name    string
	payload any
}

// Registry tracks every known device and emits lifecycle events.
type Registry struct {
	pub Publisher
	w   StatusWriter
	now func() time.Time

	mu      sync.RWMutex
	devices map[string]*View

	wg sync.WaitGroup // outstanding background persistence
}

// NewRegistry returns an empty registry.
func NewRegistry(pub Publisher, w StatusWriter, now func() time.Time) *Registry {
	return &Registry{pub: pub, w: w, now: now, devices: make(map[string]*View)}
}

// Load warm-starts the registry from persisted devices without emitting events.
func (r *Registry) Load(devs []store.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range devs {
		v := &View{ID: d.ID, Name: d.Name, Type: d.Type, Model: d.Model, Firmware: d.Firmware,
			Location: d.Location, Status: d.Status, Origin: d.Origin, Latest: map[string]float64{}}
		if v.Status == "" {
			v.Status = statusOffline
		}
		if v.Origin == "" {
			v.Origin = store.OriginSelf
		}
		if d.LastSeenAt != nil {
			v.LastSeen = d.LastSeenAt.UnixMilli()
		}
		r.devices[d.ID] = v
	}
}

// Hello registers or refreshes a device. New devices start offline until status or telemetry arrives.
func (r *Registry) Hello(_ context.Context, id string, h protocol.Hello) error {
	if !protocol.ValidDeviceID(id) {
		return fmt.Errorf("hello: invalid device id %q", id)
	}
	name := id
	if h.Location.Site != "" {
		name = h.Location.Site + " " + id
	}
	loc := h.Location

	r.mu.Lock()
	v, known := r.devices[id]
	var ev event
	if known {
		name = v.Name // a hello never renames a known device
		v.Type, v.Model, v.Firmware, v.Location = h.Type, h.Model, h.Firmware, loc
		v.Seq = 0
		ev = event{bus.EventDevicePatch, PatchEvent{Patches: []Patch{{ID: id, FirmwareVersion: h.Firmware, Location: &loc}}}}
	} else {
		v = &View{ID: id, Name: name, Type: h.Type, Model: h.Model, Firmware: h.Firmware,
			Location: loc, Status: statusOffline, Origin: store.OriginSelf, Latest: map[string]float64{}}
		r.devices[id] = v
		ev = event{bus.EventProvisioned, ProvisionedEvent{Device: v.clone()}}
	}
	rec := store.Device{ID: id, Name: name, Type: h.Type, Model: h.Model, Firmware: h.Firmware, Location: loc, Status: v.Status, Origin: v.Origin}
	r.mu.Unlock()

	//nolint:contextcheck // deliberate: persistence runs detached with its own timeout so it outlives the caller
	r.persist("upsert device", id, func(ctx context.Context) error { return r.w.Upsert(ctx, rec) })
	r.emit([]event{ev})
	return nil
}

// Register adds a device described by the caller, storing it before returning so success means durable.
// It returns ErrExists if the id is already known or stored. The device starts offline with origin api.
func (r *Registry) Register(ctx context.Context, reg Registration) (View, error) {
	r.mu.RLock()
	_, known := r.devices[reg.ID]
	r.mu.RUnlock()
	if known {
		return View{}, ErrExists
	}
	rec := store.Device{ID: reg.ID, Name: reg.Name, Type: reg.Type, Model: reg.Model, Firmware: reg.Firmware,
		Location: reg.Location, Status: statusOffline, Origin: store.OriginAPI}
	// Detached from the request: a client disconnect must not leave a committed row without a registry entry.
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer cancel()
	if err := r.w.Insert(ictx, rec); err != nil {
		if errors.Is(err, store.ErrDeviceExists) {
			return View{}, ErrExists
		}
		return View{}, fmt.Errorf("register device %s: %w", reg.ID, err)
	}
	r.mu.Lock()
	if v, raced := r.devices[reg.ID]; raced {
		// A hello (and maybe traffic) landed while the INSERT ran: keep its live state, adopt the registration's identity.
		v.Name, v.Origin = reg.Name, store.OriginAPI
		out := v.clone()
		r.mu.Unlock()
		return out, nil
	}
	v := &View{ID: reg.ID, Name: reg.Name, Type: reg.Type, Model: reg.Model, Firmware: reg.Firmware,
		Location: reg.Location, Status: statusOffline, Origin: store.OriginAPI, Latest: map[string]float64{}}
	r.devices[reg.ID] = v
	out := v.clone()
	r.mu.Unlock()
	r.emit([]event{{bus.EventProvisioned, ProvisionedEvent{Device: out}}})
	return out, nil
}

// Status applies a device-reported state, emitting events only when it changes. Unknown devices are ignored.
func (r *Registry) Status(_ context.Context, id string, s protocol.Status) {
	at := r.now().UnixMilli() // server time: the device-reported s.TS is untrusted and ignored
	r.mu.Lock()
	v, ok := r.devices[id]
	if !ok {
		r.mu.Unlock()
		slog.Debug("status for unknown device ignored", "device", id)
		return
	}
	var evs []event
	switch s.State {
	case statusOnline:
		if v.Status != statusOnline {
			v.LastSeen = at
			evs = r.transition(v, statusOnline, "", allowedReason(s.Reason, reasonStatus), at)
		}
	case statusOffline:
		if v.Status != statusOffline {
			evs = r.transition(v, statusOffline, mapOfflineReason(s.Reason), allowedReason(s.Reason, reasonSignalLoss), at)
		}
	}
	lastSeen := v.LastSeen
	to := v.Status
	r.mu.Unlock()
	//nolint:contextcheck // deliberate: finish persists detached with its own timeout so the write outlives the caller
	r.finish(id, to, lastSeen, evs)
}

// Observe records accepted readings (lastSeen is server receive time; the frame ts is ignored), rejecting unknown devices and non-increasing sequence numbers.
func (r *Registry) Observe(id string, seq uint64, _ time.Time, rs []protocol.Reading) error {
	r.mu.Lock()
	v, ok := r.devices[id]
	if !ok {
		r.mu.Unlock()
		return &protocol.ValidationError{Reason: protocol.ReasonUnknownDevice, Detail: id}
	}
	if seq <= v.Seq {
		last := v.Seq
		r.mu.Unlock()
		return &protocol.ValidationError{Reason: protocol.ReasonStaleSeq, Detail: fmt.Sprintf("%s seq %d <= %d", id, seq, last)}
	}
	v.Seq = seq
	now := r.now().UnixMilli()
	v.LastSeen = now // receive time, not the frame ts: a skewed or replayed ts must not make a live device look stale
	for _, rd := range rs {
		if key := rd.Metric.Key(); key != "" {
			v.Latest[key] = rd.Value
		}
	}
	var evs []event
	if v.Status != statusOnline {
		evs = r.transition(v, statusOnline, "", reasonTelemetry, now)
	}
	lastSeen, to := v.LastSeen, v.Status
	r.mu.Unlock()
	r.finish(id, to, lastSeen, evs)
	return nil
}

// Get returns a copy of one device.
func (r *Registry) Get(id string) (View, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.devices[id]
	if !ok {
		return View{}, false
	}
	return v.clone(), true
}

// List returns copies of all devices sorted by ID.
func (r *Registry) List() []View {
	r.mu.RLock()
	out := make([]View, 0, len(r.devices))
	for _, v := range r.devices {
		out = append(out, v.clone())
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// MarkStale takes online devices last seen before cutoff offline and returns their ids.
func (r *Registry) MarkStale(cutoff time.Time) []string {
	cut := cutoff.UnixMilli()
	at := r.now().UnixMilli()
	type change struct {
		id       string
		lastSeen int64
		evs      []event
	}
	var changes []change
	r.mu.Lock()
	for id, v := range r.devices {
		if v.Status == statusOnline && v.LastSeen < cut {
			changes = append(changes, change{id, v.LastSeen, r.transition(v, statusOffline, reasonSignalLoss, reasonSignalLoss, at)})
		}
	}
	r.mu.Unlock()
	sort.Slice(changes, func(i, j int) bool { return changes[i].id < changes[j].id })
	ids := make([]string, 0, len(changes))
	for _, c := range changes {
		ids = append(ids, c.id)
		r.finish(c.id, statusOffline, c.lastSeen, c.evs)
	}
	return ids
}

// transition mutates v (caller holds the write lock) and returns the events to emit afterwards.
// offlineReason is only used for the offline event; statusReason is the status.changed reason.
func (r *Registry) transition(v *View, to, offlineReason, statusReason string, at int64) []event {
	from := v.Status
	v.Status = to
	var first event
	if to == statusOnline {
		first = event{bus.EventDeviceOnline, OnlineEvent{DeviceID: v.ID, At: at}}
	} else {
		first = event{bus.EventDeviceOffline, OfflineEvent{DeviceID: v.ID, At: at, Reason: offlineReason}}
	}
	return []event{first, {bus.EventStatusChanged, StatusChangedEvent{DeviceID: v.ID, From: from, To: to, At: at, Reason: statusReason}}}
}

// allowedReason passes a device-reported reason through only if it is a known one; anything else
// (including empty) becomes def, so untrusted text never reaches subscribers.
func allowedReason(reason, def string) string {
	if offlineReasons[reason] || reason == reasonTelemetry || reason == reasonStatus {
		return reason
	}
	return def
}

func mapOfflineReason(reason string) string {
	if offlineReasons[reason] {
		return reason
	}
	return reasonSignalLoss
}

// finish persists a status change (if any events) and publishes events, outside the lock.
func (r *Registry) finish(id, status string, lastSeenMS int64, evs []event) {
	if len(evs) == 0 {
		return
	}
	ls := time.UnixMilli(lastSeenMS)
	r.persist("update device status", id, func(ctx context.Context) error { return r.w.UpdateStatus(ctx, id, status, ls) })
	r.emit(evs)
}

func (r *Registry) emit(evs []event) {
	for _, e := range evs {
		r.pub.Publish(e.name, e.payload)
	}
}

// persist runs fn on a background goroutine with a timeout, logging failures.
func (r *Registry) persist(what, id string, fn func(context.Context) error) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), persistTimeout)
		defer cancel()
		if err := fn(ctx); err != nil {
			slog.Error("device persistence failed", "op", what, "device", id, "err", err)
		}
	}()
}

// Wait blocks until outstanding background persistence finishes or ctx is done, returning ctx.Err() in that case.
// Call it during graceful shutdown so in-flight status writes are not dropped. Stop every producer
// (MQTT handlers, the sweeper) before calling Wait, or a late Add can race it.
func (r *Registry) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
