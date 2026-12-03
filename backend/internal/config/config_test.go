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
