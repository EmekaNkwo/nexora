package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoad(t *testing.T) {
	base := map[string]string{ //nolint:gosec // G101: fake DSN fixture
		"DATABASE_URL": "postgres://u:p@localhost:5432/nexora",
		"MQTT_URL":     "mqtt://127.0.0.1:1883",
	}
	tests := []struct {
		name    string
		extra   map[string]string
		drop    string
		wantErr string
		check   func(t *testing.T, c Config)
	}{
		{name: "defaults", check: func(t *testing.T, c Config) {
			if c.HTTPAddr != "127.0.0.1:8080" {
				t.Errorf("HTTPAddr = %q", c.HTTPAddr)
			}
			if len(c.AllowedOrigins) != 1 || c.AllowedOrigins[0] != "http://localhost:3000" {
				t.Errorf("AllowedOrigins = %v", c.AllowedOrigins)
			}
			if c.LogLevel != slog.LevelInfo {
				t.Errorf("LogLevel = %v", c.LogLevel)
			}
			if c.ReportInterval != 2*time.Second {
				t.Errorf("ReportInterval = %v", c.ReportInterval)
			}
		}},
		{name: "origins split and trimmed", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": "http://a.test, http://b.test"},
			check: func(t *testing.T, c Config) {
				if strings.Join(c.AllowedOrigins, "|") != "http://a.test|http://b.test" {
					t.Errorf("AllowedOrigins = %v", c.AllowedOrigins)
				}
			}},
		{name: "origins normalised", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": "HTTP://LocalHost:3000"},
			check: func(t *testing.T, c Config) {
				if strings.Join(c.AllowedOrigins, "|") != "http://localhost:3000" {
					t.Errorf("AllowedOrigins = %v", c.AllowedOrigins)
				}
			}},
		{name: "origins wildcard", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": "*"}, wantErr: "NEXORA_ALLOWED_ORIGINS"},
		{name: "origins glob", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": "https://*.example.com"}, wantErr: "NEXORA_ALLOWED_ORIGINS"},
		{name: "origins with path", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": "http://a.test/app"}, wantErr: "NEXORA_ALLOWED_ORIGINS"},
		{name: "origins only separators", extra: map[string]string{"NEXORA_ALLOWED_ORIGINS": ", ,"}, wantErr: "NEXORA_ALLOWED_ORIGINS"},
		{name: "mqtt url without host", extra: map[string]string{"MQTT_URL": "mqtt://"}, wantErr: "MQTT_URL must include a host"},
		{name: "mqtt url port only", extra: map[string]string{"MQTT_URL": "mqtt://:1883"}, wantErr: "MQTT_URL must include a host"},
		{name: "missing database url", drop: "DATABASE_URL", wantErr: "DATABASE_URL is required"},
		{name: "missing mqtt url", drop: "MQTT_URL", wantErr: "MQTT_URL is required"},
		{name: "bad mqtt scheme", extra: map[string]string{"MQTT_URL": "http://x"}, wantErr: "MQTT_URL must use mqtt:// or mqtts://"},
		{name: "bad log level", extra: map[string]string{"LOG_LEVEL": "loud"}, wantErr: "LOG_LEVEL"},
		{name: "bad report interval", extra: map[string]string{"REPORT_INTERVAL": "-1s"}, wantErr: "REPORT_INTERVAL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]string{}
			for k, v := range base {
				m[k] = v
			}
			for k, v := range tt.extra {
				m[k] = v
			}
			delete(m, tt.drop)
			c, err := Load(env(m))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			tt.check(t, c)
		})
	}
}

func TestLoadJoinsEveryProblem(t *testing.T) {
	_, err := Load(env(map[string]string{
		"MQTT_URL": "mqtt://", "NEXORA_ALLOWED_ORIGINS": "*", "LOG_LEVEL": "loud", "REPORT_INTERVAL": "0s",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"DATABASE_URL", "MQTT_URL must include a host", "NEXORA_ALLOWED_ORIGINS", "LOG_LEVEL", "REPORT_INTERVAL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestParseOrigins(t *testing.T) {
	got, err := ParseOrigins("X_ORIGINS", " HTTP://A.example , https://b.example:81,")
	if err != nil || strings.Join(got, "|") != "http://a.example|https://b.example:81" {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", ",", "*", "http://*.a.example", "ftp://a.example", "http://a.example/", "http://a.example?x", "http://a.example#x", "http://u@a.example", "a.example"} {
		if _, err := ParseOrigins("X_ORIGINS", bad); err == nil || !strings.Contains(err.Error(), "X_ORIGINS") {
			t.Errorf("ParseOrigins(%q) err = %v, want error naming X_ORIGINS", bad, err)
		}
	}
}
