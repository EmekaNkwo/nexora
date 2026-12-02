package emulator

import (
	"encoding/json"
	"errors"
	"fmt"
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
// Successful calls answer 204; invalid input answers 400.
func ControlHandler(f *Faults) http.Handler {
	mux := http.NewServeMux()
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
	return mux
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
