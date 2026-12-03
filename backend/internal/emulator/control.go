package emulator

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	maxControlBody   = 1 << 10
	minOutageSeconds = 1
	maxOutageSeconds = 600
)

// ControlHandler returns the fault-injection HTTP API:
//
//	POST /faults/{id}        {"active": bool}  start or clear a sensor fault
//	POST /faults/{id}/spike                    queue a one-shot spike
//	POST /outage             {"seconds": 1-600} drop every connection for a while
//
// Successful calls answer 204; invalid input answers 400. Every POST must
// carry Content-Type: application/json (else 415), which forces a CORS
// preflight from browsers so other sites cannot fire faults with a plain form
// post. Browsers may call the API only from allowedOrigins (exact match).
func ControlHandler(f *Faults, allowedOrigins []string) http.Handler {
	return ControlHandlerWithRunner(f, allowedOrigins, nil)
}

// ControlHandlerWithRunner is ControlHandler plus, when rn is non-nil,
//
//	POST /devices   {id,type,model,firmwareVersion,siteId}  power on a device
//
// which answers 201 {"id":...}, 400 for invalid input and 409 when a device
// with that id is already running. It shares the CORS and JSON-only rules.
func ControlHandlerWithRunner(f *Faults, allowedOrigins []string, rn *Runner) http.Handler {
	mux := http.NewServeMux()
	if rn != nil {
		mux.HandleFunc("POST /devices", powerOnHandler(rn))
	}
	mux.HandleFunc("POST /faults/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := deviceIDParam(w, r)
		if !ok {
			return
		}
		var body struct {
			Active *bool `json:"active"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Active == nil {
			http.Error(w, `"active" is required`, http.StatusBadRequest)
			return
		}
		f.Set(id, *body.Active)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /faults/{id}/spike", func(w http.ResponseWriter, r *http.Request) {
		id, ok := deviceIDParam(w, r)
		if !ok {
			return
		}
		f.Spike(id)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /outage", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Seconds int `json:"seconds"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Seconds < minOutageSeconds || body.Seconds > maxOutageSeconds {
			http.Error(w, fmt.Sprintf("seconds must be %d-%d", minOutageSeconds, maxOutageSeconds), http.StatusBadRequest)
			return
		}
		f.Outage(time.Duration(body.Seconds) * time.Second)
		w.WriteHeader(http.StatusNoContent)
	})
	return withCORS(requireJSON(mux), allowedOrigins)
}

func powerOnHandler(rn *Runner) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req PowerOnRequest
		if err := decodeBody(w, r, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch err := rn.PowerOn(req); {
		case err == nil:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			if err := json.NewEncoder(w).Encode(map[string]string{"id": req.ID}); err != nil {
				slog.Debug("write power-on response", "err", err)
			}
		case errors.Is(err, ErrAlreadyRunning):
			http.Error(w, "device "+req.ID+" is already running", http.StatusConflict)
		case errors.Is(err, ErrInvalidProvision):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			slog.Error("power on device", "device", req.ID, "err", err)
			http.Error(w, "emulator unavailable", http.StatusServiceUnavailable)
		}
	}
}

// withCORS answers preflights and tags responses for exactly-matching origins.
// It never emits a wildcard.
func withCORS(next http.Handler, allowedOrigins []string) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[o] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		_, ok := allowed[origin]
		w.Header().Add("Vary", "Origin")
		if ok {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if r.Method == http.MethodOptions {
			if !ok {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireJSON rejects POSTs whose Content-Type is not application/json.
func requireJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func deviceIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !protocol.ValidDeviceID(id) {
		http.Error(w, "invalid device id", http.StatusBadRequest)
		return "", false
	}
	return id, true
}

// decodeBody reads a size-limited JSON object, rejecting unknown fields and
// trailing data.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxControlBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if dec.More() {
		return errors.New("invalid JSON body: trailing data")
	}
	return nil
}
