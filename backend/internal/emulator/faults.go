package emulator

import (
	"sync"
	"time"
)

// Faults is the shared, runtime-mutable fault-injection state for a fleet:
// per-device sensor faults, queued one-shot spikes and a fleet-wide network
// outage. It is safe for concurrent use; build one with NewFaults.
type Faults struct {
	mu          sync.RWMutex
	active      map[string]bool
	spikes      map[string]bool
	outageUntil time.Time
	// outageChanged is closed, and replaced, whenever Outage is called.
	outageChanged chan struct{}
}

// NewFaults returns an empty Faults with nothing injected.
func NewFaults() *Faults {
	return &Faults{active: make(map[string]bool), spikes: make(map[string]bool), outageChanged: make(chan struct{})}
}

// Set turns the escalating sensor fault for device id on or off.
func (f *Faults) Set(id string, active bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if active {
		f.active[id] = true
		return
	}
	delete(f.active, id)
}

// Active reports whether device id currently has a sensor fault.
func (f *Faults) Active(id string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.active[id]
}

// Spike queues a one-shot impulse for device id, consumed by TakeSpike.
func (f *Faults) Spike(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spikes[id] = true
}

// TakeSpike reports whether a spike was queued for id and clears it.
func (f *Faults) TakeSpike(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	queued := f.spikes[id]
	delete(f.spikes, id)
	return queued
}

// Outage starts a fleet-wide network outage lasting d from now. Devices drop
// their connections without a DISCONNECT so the broker publishes each Will.
func (f *Faults) Outage(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outageUntil = time.Now().Add(d)
	close(f.outageChanged)
	f.outageChanged = make(chan struct{})
}

// OutageUntil returns when the current outage ends; the zero time or a past
// time means no outage.
func (f *Faults) OutageUntil() time.Time {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.outageUntil
}

// InOutage reports whether an outage is in force at now.
func (f *Faults) InOutage(now time.Time) bool {
	return now.Before(f.OutageUntil())
}

// OutageNotify returns a channel closed the next time Outage is called, so a
// device can react to a new outage immediately rather than at its next tick.
func (f *Faults) OutageNotify() <-chan struct{} {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.outageChanged
}
