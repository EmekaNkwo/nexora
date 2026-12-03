package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	maxProvisionBody = 16 << 10
	maxDeviceName    = 128
	maxAbsLat        = 90
	maxAbsLng        = 180
)

type provisionRequest struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Model    string `json:"model"`
	Firmware string `json:"firmwareVersion"`
	Location struct {
		Lat    *float64 `json:"lat"`
		Lng    *float64 `json:"lng"`
		Site   string   `json:"site"`
		City   string   `json:"city"`
		Region string   `json:"region"`
	} `json:"location"`
}

// fieldError names the first request field that failed validation.
type fieldError struct{ field, why string }

func (e *fieldError) Error() string { return e.field + ": " + e.why }

func (a *api) registerDevice(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		respondError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return
	}
	var req provisionRequest
	if !decodeProvisionBody(w, r, &req) {
		return
	}
	reg, err := req.validate()
	if err != nil {
		respondFieldError(w, err)
		return
	}
	v, err := a.Devices.Register(r.Context(), reg)
	switch {
	case errors.Is(err, device.ErrExists):
		writeJSON(w, http.StatusConflict, envelope{Error: &apiError{Code: "device_exists", Message: fmt.Sprintf("Device %s already exists", reg.ID), Field: "id"}})
	case err != nil:
		internalError(w, r, err)
	default:
		writeJSON(w, http.StatusCreated, envelope{Data: v})
	}
}

// decodeProvisionBody reads a single JSON object of at most maxProvisionBody bytes into dst, writing the error response on failure.
func decodeProvisionBody(w http.ResponseWriter, r *http.Request, dst *provisionRequest) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxProvisionBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if _, tail := dec.Token(); !errors.Is(tail, io.EOF) {
			err = errors.New("unexpected data after the JSON object")
		}
	}
	if err == nil {
		return true
	}
	var tooBig *http.MaxBytesError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooBig):
		respondError(w, http.StatusRequestEntityTooLarge, "payload_too_large", fmt.Sprintf("request body must be at most %d bytes", maxProvisionBody))
	case errors.As(err, &typeErr) && typeErr.Field != "":
		respondFieldError(w, &fieldError{typeErr.Field, "has the wrong type"})
	default:
		respondError(w, http.StatusBadRequest, "invalid_request", "request body must be a single valid JSON object with known fields")
	}
	return false
}

// validate checks every field in document order and returns the registration with trimmed strings.
func (p provisionRequest) validate() (device.Registration, error) {
	name := strings.TrimSpace(p.Name)
	loc := protocol.Location{Site: strings.TrimSpace(p.Location.Site),
		City: strings.TrimSpace(p.Location.City), Region: strings.TrimSpace(p.Location.Region)}
	model, fw := strings.TrimSpace(p.Model), strings.TrimSpace(p.Firmware)
	checks := []struct {
		field string
		err   string
	}{
		{"id", boolMsg(protocol.ValidDeviceID(p.ID), "must be 1-64 letters, digits, - or _, starting with a letter or digit")},
		{"name", runeLengthMsg(name, maxDeviceName)},
		{"type", boolMsg(slices.Contains(protocol.DeviceTypeList(), p.Type), "must be a known device type")},
		{"model", lengthMsg(model, protocol.MaxIdentLen)},
		{"firmwareVersion", lengthMsg(fw, protocol.MaxIdentLen)},
		{"location.lat", rangeMsg(p.Location.Lat, maxAbsLat)},
		{"location.lng", rangeMsg(p.Location.Lng, maxAbsLng)},
		{"location.site", lengthMsg(loc.Site, protocol.MaxNameLen)},
		{"location.city", lengthMsg(loc.City, protocol.MaxIdentLen)},
		{"location.region", lengthMsg(loc.Region, protocol.MaxIdentLen)},
	}
	for _, c := range checks {
		if c.err != "" {
			return device.Registration{}, &fieldError{c.field, c.err}
		}
	}
	loc.Lat, loc.Lng = *p.Location.Lat, *p.Location.Lng // presence checked above
	return device.Registration{ID: p.ID, Name: name, Type: p.Type, Model: model, Firmware: fw, Location: loc}, nil
}

func boolMsg(ok bool, msg string) string {
	if ok {
		return ""
	}
	return msg
}

// rangeMsg checks a required coordinate lies within [-limit, limit].
func rangeMsg(v *float64, limit float64) string {
	switch {
	case v == nil:
		return "is required"
	case *v < -limit || *v > limit:
		return fmt.Sprintf("must be between %g and %g", -limit, limit)
	}
	return ""
}

// textMsg rejects empty strings and text Postgres or the UI cannot hold: control characters (including NUL)
// and U+FFFD, which is what the JSON decoder substitutes for invalid UTF-8.
func textMsg(v string) string {
	if v == "" {
		return "must not be empty"
	}
	if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError }) {
		return "must be valid text without control characters"
	}
	return ""
}

// lengthMsg checks an already-trimmed string is valid text of at most limit bytes.
func lengthMsg(v string, limit int) string {
	if msg := textMsg(v); msg != "" {
		return msg
	}
	if len(v) > limit {
		return fmt.Sprintf("must be at most %d bytes", limit)
	}
	return ""
}

// runeLengthMsg is lengthMsg counting characters instead of bytes.
func runeLengthMsg(v string, limit int) string {
	if msg := textMsg(v); msg != "" {
		return msg
	}
	if utf8.RuneCountInString(v) > limit {
		return fmt.Sprintf("must be at most %d characters", limit)
	}
	return ""
}

func respondFieldError(w http.ResponseWriter, err error) {
	var fe *fieldError
	if !errors.As(err, &fe) {
		respondError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeJSON(w, http.StatusBadRequest, envelope{Error: &apiError{Code: "invalid_request", Message: fe.Error(), Field: fe.field}})
}
