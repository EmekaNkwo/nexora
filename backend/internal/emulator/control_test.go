package emulator

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func doPost(h http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestControlSetFault(t *testing.T) {
	f := NewFaults()
	h := ControlHandler(f)
	if rec := doPost(h, "/faults/LAG-1000", `{"active":true}`); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
	if !f.Active("LAG-1000") {
		t.Fatal("fault not active")
	}
	if rec := doPost(h, "/faults/LAG-1000", `{"active":false}`); rec.Code != http.StatusNoContent || f.Active("LAG-1000") {
		t.Fatalf("clear failed: %d", rec.Code)
	}
}

func TestControlSpike(t *testing.T) {
	f := NewFaults()
	if rec := doPost(ControlHandler(f), "/faults/LAG-1000/spike", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
	if !f.TakeSpike("LAG-1000") {
		t.Fatal("spike not queued")
	}
}

func TestControlRejectsBadInput(t *testing.T) {
	h := ControlHandler(NewFaults())
	tests := []struct{ name, path, body string }{
		{"bad json", "/faults/LAG-1000", `{"active":`},
		{"unknown field", "/faults/LAG-1000", `{"active":true,"x":1}`},
		{"missing active", "/faults/LAG-1000", `{}`},
		{"bad id", "/faults/bad%20id", `{"active":true}`},
		{"oversized body", "/faults/LAG-1000", `{"active":true,"pad":"` + strings.Repeat("x", 4096) + `"}`},
		{"outage zero", "/outage", `{"seconds":0}`},
		{"outage too long", "/outage", `{"seconds":601}`},
		{"outage bad json", "/outage", `nope`},
		{"spike bad id", "/faults/bad%20id/spike", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rec := doPost(h, tt.path, tt.body); rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", rec.Code)
			}
		})
	}
}

func TestControlOutage(t *testing.T) {
	f := NewFaults()
	if rec := doPost(ControlHandler(f), "/outage", `{"seconds":5}`); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
	if !f.InOutage(time.Now()) {
		t.Fatal("outage not active")
	}
}

func TestControlWrongMethod(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/outage", nil)
	rec := httptest.NewRecorder()
	ControlHandler(NewFaults()).ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d, want 405", rec.Code)
	}
}
