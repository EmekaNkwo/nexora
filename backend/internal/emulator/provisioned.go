package emulator

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

// SiteByID returns the deployment site with the given id.
func SiteByID(id string) (Site, bool) {
	for _, s := range Sites {
		if s.ID == id {
			return s, true
		}
	}
	return Site{}, false
}

// SiteByName returns the deployment site with the given display name, which
// is what the backend stores as a device's location.site.
func SiteByName(name string) (Site, bool) {
	for _, s := range Sites {
		if s.Name == name {
			return s, true
		}
	}
	return Site{}, false
}

// NewProvisionedDevice builds a device registered through the API. It sits at
// the site centre, is never faulty, and draws only from a stream derived from
// (seed, id), so it is deterministic and independent of NewFleet.
func NewProvisionedDevice(seed uint32, id, deviceType, model, firmware string, site Site) (*Device, error) {
	info, ok := deviceTypeInfos[deviceType]
	if !ok {
		return nil, fmt.Errorf("unknown device type %q", deviceType)
	}
	if !slices.Contains(info.Models, model) {
		return nil, fmt.Errorf("unknown model %q for type %q", model, deviceType)
	}
	r := NewRng(DeriveSeed(seed, "provisioned:"+id))
	entries := buildMetricEntries(deviceType, site, r, false)
	d := &Device{
		ID: id, Type: deviceType, Model: model, Firmware: firmware,
		Site: site, Lat: site.Lat, Lng: site.Lng,
		Profile: make(MetricProfile, len(entries)),
		Metrics: make([]string, 0, len(entries)),
		State:   make(map[string]SignalState, len(entries)),
		Rng:     r,
		mobile:  info.Mobile,
	}
	for _, e := range entries {
		d.Profile[e.Key] = e.Config
		d.Metrics = append(d.Metrics, e.Key)
		d.State[e.Key] = NewSignalState(e.Config, r)
	}
	d.heading = r.Range(0, 360)
	for step := 0; step < settleSteps; step++ {
		at := settleAnchor.Add(-time.Duration(settleSteps-step) * 5 * time.Second)
		d.advance(at, settleDT, false, 0)
	}
	// Speed is set after settling so mobile devices do not drift and the
	// first hello reports the site centre.
	if info.Mobile {
		d.speedKmh = r.Range(12, 72)
	}
	return d, nil
}

// ErrInvalidProvision marks a power-on request the emulator cannot honour
// because of its content (bad id, unknown type, model or site).
var ErrInvalidProvision = errors.New("invalid provision request")

// PowerOnRequest is the body of POST /devices.
type PowerOnRequest struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Model    string `json:"model"`
	Firmware string `json:"firmwareVersion"`
	SiteID   string `json:"siteId"`
}

// PowerOn validates req, builds the device and starts it on the runner.
func (r *Runner) PowerOn(req PowerOnRequest) error {
	site, ok := SiteByID(req.SiteID)
	if !ok {
		return fmt.Errorf("%w: unknown site %q", ErrInvalidProvision, req.SiteID)
	}
	return r.startProvisioned(req.ID, req.Type, req.Model, req.Firmware, site)
}

func (r *Runner) startProvisioned(id, deviceType, model, firmware string, site Site) error {
	firmware = strings.TrimSpace(firmware)
	if !protocol.ValidDeviceID(id) {
		return fmt.Errorf("%w: invalid device id", ErrInvalidProvision)
	}
	if firmware == "" || len(firmware) > protocol.MaxIdentLen {
		return fmt.Errorf("%w: firmwareVersion must be 1-%d characters", ErrInvalidProvision, protocol.MaxIdentLen)
	}
	d, err := NewProvisionedDevice(r.seed, id, deviceType, model, firmware, site)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidProvision, err)
	}
	return r.start(d, false)
}
