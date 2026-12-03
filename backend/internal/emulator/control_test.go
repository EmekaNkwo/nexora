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
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const testOrigin = "http://localhost:3000"

func newHandler(f *Faults) http.Handler { return ControlHandler(f, []string{testOrigin}) }

func doRequest(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestControlPreflightAllowedOrigin(t *testing.T) {
	rec := doRequest(newHandler(NewFaults()), http.MethodOptions, "/faults/LAG-1000/spike", "", map[string]string{
		"Origin":                        testOrigin,
		"Access-Control-Request-Method": "POST",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", rec.Code)
	}
	h := rec.Header()
	if h.Get("Access-Control-Allow-Origin") != testOrigin {
		t.Fatalf("allow-origin %q", h.Get("Access-Control-Allow-Origin"))
	}
	if h.Get("Access-Control-Allow-Methods") != "POST" || h.Get("Access-Control-Allow-Headers") != "Content-Type" {
		t.Fatalf("methods/headers %q %q", h.Get("Access-Control-Allow-Methods"), h.Get("Access-Control-Allow-Headers"))
	}
	if h.Get("Vary") != "Origin" {
		t.Fatalf("vary %q", h.Get("Vary"))
	}
}

func TestControlPreflightDeniedOrigin(t *testing.T) {
	for _, origin := range []string{"http://evil.example", "http://localhost:3000.evil.example", ""} {
		headers := map[string]string{"Access-Control-Request-Method": "POST"}
		if origin != "" {
			headers["Origin"] = origin
		}
		rec := doRequest(newHandler(NewFaults()), http.MethodOptions, "/outage", "", headers)
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("origin %q: unexpected allow-origin %q", origin, rec.Header().Get("Access-Control-Allow-Origin"))
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("origin %q: status %d, want 403", origin, rec.Code)
		}
	}
}

func TestControlPostCORSHeaders(t *testing.T) {
	h := newHandler(NewFaults())
	rec := doRequest(h, http.MethodPost, "/outage", `{"seconds":5}`, map[string]string{
		"Origin": testOrigin, "Content-Type": "application/json",
	})
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != testOrigin || rec.Header().Get("Vary") != "Origin" {
		t.Fatalf("allowed: %d %v", rec.Code, rec.Header())
	}
	rec = doRequest(h, http.MethodPost, "/outage", `{"seconds":5}`, map[string]string{
		"Origin": "http://evil.example", "Content-Type": "application/json",
	})
	if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Vary") != "Origin" {
		t.Fatalf("denied: %v", rec.Header())
	}
}

func TestControlRequiresJSONContentType(t *testing.T) {
	h := newHandler(NewFaults())
	paths := []struct{ path, body string }{
		{"/faults/LAG-1000", `{"active":true}`},
		{"/faults/LAG-1000/spike", ""},
		{"/outage", `{"seconds":5}`},
	}
	for _, p := range paths {
		for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
			headers := map[string]string{}
			if ct != "" {
				headers["Content-Type"] = ct
			}
			if rec := doRequest(h, http.MethodPost, p.path, p.body, headers); rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("%s ct=%q: status %d, want 415", p.path, ct, rec.Code)
			}
		}
	}
	rec := doRequest(h, http.MethodPost, "/faults/LAG-1000/spike", "{}", map[string]string{"Content-Type": "application/json; charset=utf-8"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("json with charset: status %d", rec.Code)
	}
}

func TestControlSetFault(t *testing.T) {
	f := NewFaults()
	h := newHandler(f)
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
	if rec := doPost(newHandler(f), "/faults/LAG-1000/spike", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
	if !f.TakeSpike("LAG-1000") {
		t.Fatal("spike not queued")
	}
}

func TestControlRejectsBadInput(t *testing.T) {
	h := newHandler(NewFaults())
	tests := []struct{ name, path, body string }{
		{"bad json", "/faults/LAG-1000", `{"active":`},
		{"unknown field", "/faults/LAG-1000", `{"active":true,"x":1}`},
		{"missing active", "/faults/LAG-1000", `{}`},
		{"bad id", "/faults/bad%20id", `{"active":true}`},
		{"oversized body", "/faults/LAG-1000", `{"active":true}` + strings.Repeat(" ", 4096)},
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
	if rec := doPost(newHandler(f), "/outage", `{"seconds":5}`); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d", rec.Code)
	}
	if !f.InOutage(time.Now()) {
		t.Fatal("outage not active")
	}
}

func TestControlWrongMethod(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/outage", nil)
	rec := httptest.NewRecorder()
	newHandler(NewFaults()).ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d, want 405", rec.Code)
	}
}
