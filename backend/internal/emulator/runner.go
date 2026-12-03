package emulator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// ErrAlreadyRunning is returned when a device with the same id is running.
var ErrAlreadyRunning = errors.New("device already running")

// Runner owns the set of running devices and starts RunDevice goroutines on a
// shared context and WaitGroup, so the fleet and API-provisioned devices share
// duplicate detection.
type Runner struct {
	ctx    context.Context
	wg     *sync.WaitGroup
	cfg    ClientConfig
	faults *Faults
	seed   uint32
	run    func(context.Context, *Device, ClientConfig, *Faults) error

	mu      sync.Mutex
	running map[string]struct{}
	// reserved holds fleet ids, so API provisioning never claims one even
	// before that fleet device has started.
	reserved map[string]struct{}
}

// NewRunner returns a Runner. Devices stop when ctx ends; wg tracks them.
func NewRunner(ctx context.Context, wg *sync.WaitGroup, cfg ClientConfig, faults *Faults, seed uint32) *Runner {
	return &Runner{
		ctx: ctx, wg: wg, cfg: cfg, faults: faults, seed: seed,
		run:      RunDevice,
		running:  make(map[string]struct{}),
		reserved: make(map[string]struct{}),
	}
}

// Running reports whether a device with this id is currently running.
func (r *Runner) Running(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.running[id]
	return ok
}

// Reserve marks ids as owned by the fleet: PowerOn and restore treat them as
// already running (ErrAlreadyRunning), while Start still launches them.
func (r *Runner) Reserve(ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		r.reserved[id] = struct{}{}
	}
}

// Start launches d. It returns ErrAlreadyRunning for a duplicate id and an
// error once the runner's context has ended.
func (r *Runner) Start(d *Device) error { return r.start(d, true) }

// start launches d; allowReserved lets the fleet claim ids it reserved.
func (r *Runner) start(d *Device, allowReserved bool) error {
	r.mu.Lock()
	if err := r.ctx.Err(); err != nil {
		r.mu.Unlock()
		return fmt.Errorf("emulator is shutting down: %w", err)
	}
	if _, held := r.reserved[d.ID]; held && !allowReserved {
		r.mu.Unlock()
		return ErrAlreadyRunning
	}
	if _, dup := r.running[d.ID]; dup {
		r.mu.Unlock()
		return ErrAlreadyRunning
	}
	r.running[d.ID] = struct{}{}
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			delete(r.running, d.ID)
			r.mu.Unlock()
		}()
		if err := r.run(r.ctx, d, r.cfg, r.faults); err != nil {
			slog.Error("device stopped", "device", d.ID, "err", err)
		}
	}()
	return nil
}
