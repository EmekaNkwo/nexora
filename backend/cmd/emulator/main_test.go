package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseBackendURLRedactsCredentials(t *testing.T) {
	_, err := parseBackendURL("ftp://user:s3cret@nexora")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error must exist and not leak the password: %v", err)
	}
}

func TestParseOptions(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
		check   func(options) bool
	}{
		{"defaults", nil, false, func(o options) bool {
			return o.devices == 500 && o.seed == 24301 && o.interval == 2*time.Second &&
				o.broker == "mqtt://127.0.0.1:1883" && o.connectRate == 200 && o.control == "127.0.0.1:8090"
		}},
		{"overrides", []string{"--devices", "5", "--seed", "7", "--interval", "250ms", "--connect-rate", "10"}, false,
			func(o options) bool {
				return o.devices == 5 && o.seed == 7 && o.interval == 250*time.Millisecond && o.connectRate == 10
			}},
		{"backend default empty", nil, false, func(o options) bool { return o.backend == "" }},
		{"backend set", []string{"--backend", "http://nexora:8080"}, false, func(o options) bool { return o.backend == "http://nexora:8080" }},
		{"backend trailing slash", []string{"--backend", "http://nexora:8080/"}, false, func(o options) bool { return o.backend == "http://nexora:8080" }},
		{"backend bad scheme", []string{"--backend", "ftp://nexora"}, true, nil},
		{"backend no host", []string{"--backend", "http://"}, true, nil},
		{"backend garbage", []string{"--backend", "nexora:8080"}, true, nil},
		{"origins default", nil, false, func(o options) bool {
			return len(o.allowedOrigins) == 1 && o.allowedOrigins[0] == "http://localhost:3000"
		}},
		{"origins list", []string{"--allowed-origins", "http://a.example, http://b.example:81,"}, false, func(o options) bool {
			return len(o.allowedOrigins) == 2 && o.allowedOrigins[0] == "http://a.example" && o.allowedOrigins[1] == "http://b.example:81"
		}},
		{"origins empty", []string{"--allowed-origins", ""}, true, nil},
		{"origins only commas", []string{"--allowed-origins", ", ,"}, true, nil},
		{"origins normalised", []string{"--allowed-origins", "HTTP://LocalHost:3000"}, false, func(o options) bool {
			return len(o.allowedOrigins) == 1 && o.allowedOrigins[0] == "http://localhost:3000"
		}},
		{"origins trailing slash", []string{"--allowed-origins", "http://a.example/"}, true, nil},
		{"origins force query", []string{"--allowed-origins", "http://a.example?"}, true, nil},
		{"origins fragment", []string{"--allowed-origins", "http://a.example#"}, true, nil},
		{"origins userinfo", []string{"--allowed-origins", "http://u:p@a.example"}, true, nil},
		{"origins wildcard", []string{"--allowed-origins", "*"}, true, nil},
		{"origins not an origin", []string{"--allowed-origins", "http://a.example/path"}, true, nil},
		{"zero devices", []string{"--devices", "0"}, true, nil},
		{"seed too big", []string{"--seed", "4294967296"}, true, nil},
		{"zero interval", []string{"--interval", "0s"}, true, nil},
		{"zero rate", []string{"--connect-rate", "0"}, true, nil},
		{"huge rate", []string{"--connect-rate", "2000000"}, true, nil},
		{"unknown flag", []string{"--nope"}, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := parseOptions(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.check != nil && !tt.check(o) {
				t.Fatalf("unexpected options %+v", o)
			}
		})
	}
}
