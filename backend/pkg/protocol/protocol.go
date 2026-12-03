// Package protocol is the MQTT contract shared by the Nexora server and device emulator.
package protocol

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// TopicPrefix is the root of every device topic.
const TopicPrefix = "nexora/v1/devices/"

// Kind is the message kind suffix of a device topic.
type Kind string

const (
	// KindHello is the device registration message.
	KindHello Kind = "hello"
	// KindTelemetry is the periodic sensor reading message.
	KindTelemetry Kind = "telemetry"
	// KindStatus is the online/offline state message.
	KindStatus Kind = "status"
)

var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidDeviceID reports whether id is a legal device identifier.
func ValidDeviceID(id string) bool { return deviceIDPattern.MatchString(id) }

// Topic builds the MQTT topic for a device message kind.
func Topic(deviceID string, k Kind) string { return TopicPrefix + deviceID + "/" + string(k) }

// ParseTopic splits a device topic into its device ID and message kind.
func ParseTopic(topic string) (string, Kind, error) {
	rest, ok := strings.CutPrefix(topic, TopicPrefix)
	if !ok {
		return "", "", fmt.Errorf("topic %q: missing prefix", topic)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || !ValidDeviceID(parts[0]) {
		return "", "", fmt.Errorf("topic %q: malformed", topic)
	}
	switch k := Kind(parts[1]); k {
	case KindHello, KindTelemetry, KindStatus:
		return parts[0], k, nil
	default:
		return "", "", fmt.Errorf("topic %q: unknown kind", topic)
	}
}

// Metric is a numeric sensor channel identified by a stable wire ID.
type Metric int16

const (
	// MetricTemperature is temperature in degrees Celsius.
	MetricTemperature Metric = iota + 1
	// MetricHumidity is relative humidity in percent.
	MetricHumidity
	// MetricBattery is battery charge in percent.
	MetricBattery
	// MetricSignalStrength is radio signal strength in dBm.
	MetricSignalStrength
	// MetricPowerConsumption is power draw in watts.
	MetricPowerConsumption
	// MetricPressure is air pressure in hPa.
	MetricPressure
	// MetricAirQuality is the air quality index.
	MetricAirQuality
	// MetricMotion is a motion intensity reading.
	MetricMotion
)

var metricKeys = [...]string{"", "temperature", "humidity", "battery", "signalStrength", "powerConsumption", "pressure", "airQuality", "motion"}

// Hard physical bounds; anything outside is a broken sensor or a forged frame.
var metricBounds = [...][2]float64{{}, {-60, 150}, {0, 100}, {0, 100}, {-140, 0}, {0, 1000}, {800, 1200}, {0, 1000}, {0, 1000}}

// MetricFromKey maps a wire key such as "temperature" to its Metric.
func MetricFromKey(key string) (Metric, bool) {
	for i := 1; i < len(metricKeys); i++ {
		if metricKeys[i] == key {
			return Metric(i), true
		}
	}
	return 0, false
}

// Key returns the wire key for m, or "" if m is unknown.
func (m Metric) Key() string {
	if m < 1 || int(m) >= len(metricKeys) {
		return ""
	}
	return metricKeys[m]
}

// deviceTypes is the set of device types accepted in a hello message.
var deviceTypes = map[string]struct{}{
	"temperature-sensor": {}, "humidity-sensor": {}, "gps-tracker": {}, "smart-meter": {}, "industrial-gateway": {},
	"cold-storage-sensor": {}, "vehicle-tracker": {}, "motion-sensor": {}, "air-quality-sensor": {}, "energy-monitor": {},
}

// DeviceTypeList returns a fresh, sorted copy of the accepted device types.
func DeviceTypeList() []string {
	out := make([]string, 0, len(deviceTypes))
	for t := range deviceTypes {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// Location is the geographic placement of a device.
type Location struct {
	Lat    float64 `json:"lat"`
	Lng    float64 `json:"lng"`
	Site   string  `json:"site"`
	City   string  `json:"city"`
	Region string  `json:"region"`
}

// Hello is the registration payload a device publishes on connect.
type Hello struct {
	Type     string   `json:"type"`
	Model    string   `json:"model"`
	Firmware string   `json:"fw"`
	Location Location `json:"location"`
}

// Telemetry is a batch of sensor values published by a device.
type Telemetry struct {
	Seq    uint64             `json:"seq"`
	TS     int64              `json:"ts"`
	Values map[string]float64 `json:"values"`
}

// Status is the online/offline state payload a device publishes.
type Status struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Firmware string `json:"fw,omitempty"`
	TS       int64  `json:"ts"`
}

// Reading is a single validated metric value.
type Reading struct {
	Metric Metric
	Value  float64
}

// DropReason is the machine-readable cause for discarding a message.
type DropReason string

const (
	// ReasonBadTopic means the topic did not match the device topic scheme.
	ReasonBadTopic DropReason = "bad_topic"
	// ReasonBadJSON means the payload was not valid JSON.
	ReasonBadJSON DropReason = "bad_json"
	// ReasonUnknownMetric means a telemetry key is not a known metric.
	ReasonUnknownMetric DropReason = "unknown_metric"
	// ReasonBadValue means a telemetry value was missing, non-finite, or out of bounds.
	ReasonBadValue DropReason = "bad_value"
	// ReasonClockSkew means the message timestamp is outside the accepted window.
	ReasonClockSkew DropReason = "clock_skew"
	// ReasonStaleSeq means the sequence number is not newer than the last accepted one.
	ReasonStaleSeq DropReason = "stale_seq"
	// ReasonUnknownDevice means the device is not registered.
	ReasonUnknownDevice DropReason = "unknown_device"
)

// ValidationError describes why a message was rejected.
type ValidationError struct {
	Reason DropReason
	Detail string
}

// Error implements the error interface.
func (e *ValidationError) Error() string { return string(e.Reason) + ": " + e.Detail }

func invalid(r DropReason, format string, args ...any) error {
	return &ValidationError{Reason: r, Detail: fmt.Sprintf(format, args...)}
}

const (
	maxFutureSkew = 5 * time.Minute
	maxPastSkew   = 24 * time.Hour
)

// ValidateTelemetry checks a telemetry batch against the clock window and metric bounds.
func ValidateTelemetry(t Telemetry, now time.Time) ([]Reading, error) {
	ts := time.UnixMilli(t.TS)
	if ts.After(now.Add(maxFutureSkew)) || ts.Before(now.Add(-maxPastSkew)) {
		return nil, invalid(ReasonClockSkew, "ts %d outside window", t.TS)
	}
	if len(t.Values) == 0 {
		return nil, invalid(ReasonBadValue, "no values")
	}
	readings := make([]Reading, 0, len(t.Values))
	for key, v := range t.Values {
		m, ok := MetricFromKey(key)
		if !ok {
			return nil, invalid(ReasonUnknownMetric, "%q", key)
		}
		b := metricBounds[m]
		if math.IsNaN(v) || math.IsInf(v, 0) || v < b[0] || v > b[1] {
			return nil, invalid(ReasonBadValue, "%s=%v", key, v)
		}
		readings = append(readings, Reading{Metric: m, Value: v})
	}
	return readings, nil
}

// Length caps (in bytes) for device-supplied strings, which are untrusted.
const (
	// MaxIdentLen caps identifier-like fields: model, firmware, city, region, status reason.
	MaxIdentLen = 64
	// MaxNameLen caps human-readable names such as the site.
	MaxNameLen = 128
)

func tooLong(field, v string, limit int) error {
	if len(v) > limit {
		return fmt.Errorf("%s longer than %d bytes", field, limit)
	}
	return nil
}

func checkLengths(fields []struct {
	name, value string
	limit       int
}) error {
	for _, f := range fields {
		if err := tooLong(f.name, f.value, f.limit); err != nil {
			return err
		}
	}
	return nil
}

// ValidateHello checks a registration payload's type, identity fields, and location.
func ValidateHello(h Hello) error {
	_, known := deviceTypes[h.Type]
	switch {
	case !known:
		return fmt.Errorf("unknown device type %q", h.Type)
	case h.Model == "" || h.Firmware == "":
		return errors.New("model and fw are required")
	}
	if err := checkLengths([]struct {
		name, value string
		limit       int
	}{
		{"model", h.Model, MaxIdentLen}, {"fw", h.Firmware, MaxIdentLen},
		{"site", h.Location.Site, MaxNameLen}, {"city", h.Location.City, MaxIdentLen}, {"region", h.Location.Region, MaxIdentLen},
	}); err != nil {
		return err
	}
	switch {
	case !(h.Location.Lat >= -90 && h.Location.Lat <= 90) || !(h.Location.Lng >= -180 && h.Location.Lng <= 180):
		return errors.New("location out of range")
	}
	return nil
}

// ValidateStatus checks that a status payload carries a known state and bounded strings.
func ValidateStatus(s Status) error {
	if s.State != "online" && s.State != "offline" {
		return fmt.Errorf("unknown state %q", s.State)
	}
	return checkLengths([]struct {
		name, value string
		limit       int
	}{{"reason", s.Reason, MaxIdentLen}, {"fw", s.Firmware, MaxIdentLen}})
}
