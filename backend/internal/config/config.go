// Package config loads and validates process configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

// Config holds the validated process configuration read from the environment.
type Config struct {
	DatabaseURL    string
	MQTTURL        string
	HTTPAddr       string
	AllowedOrigins []string
	LogLevel       slog.Level
	ReportInterval time.Duration
}

// Load reads and validates configuration through getenv, applying defaults and joining every problem found.
func Load(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	var errs []error
	cfg := Config{
		DatabaseURL: get("DATABASE_URL", ""),
		MQTTURL:     get("MQTT_URL", ""),
		HTTPAddr:    get("HTTP_ADDR", "127.0.0.1:8080"),
	}
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if cfg.MQTTURL == "" {
		errs = append(errs, errors.New("MQTT_URL is required"))
	} else if u, err := url.Parse(cfg.MQTTURL); err != nil || (u.Scheme != "mqtt" && u.Scheme != "mqtts") {
		errs = append(errs, errors.New("MQTT_URL must use mqtt:// or mqtts://"))
	}
	for _, o := range strings.Split(get("NEXORA_ALLOWED_ORIGINS", "http://localhost:3000"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			cfg.AllowedOrigins = append(cfg.AllowedOrigins, o)
		}
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(get("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	interval, err := time.ParseDuration(get("REPORT_INTERVAL", "2s"))
	if err != nil || interval <= 0 {
		errs = append(errs, fmt.Errorf("REPORT_INTERVAL must be a positive duration, got %q", get("REPORT_INTERVAL", "")))
	}
	cfg.ReportInterval = interval
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}
