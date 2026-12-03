package emulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	restorePageLimit   = 200
	maxRestoreBody     = 4 << 20
	maxRestorePages    = 10_000
	defaultMinBackoff  = time.Second
	defaultMaxBackoff  = 30 * time.Second
	restoreHTTPTimeout = 10 * time.Second
)

// RestoreConfig configures Restore. Zero values pick production defaults.
type RestoreConfig struct {
	// BackendURL is the backend's base URL, e.g. http://nexora:8080.
	BackendURL string
	Client     *http.Client
	// MinBackoff and MaxBackoff bound the retry delay after a network or 5xx
	// error; the delay doubles from MinBackoff up to MaxBackoff.
	MinBackoff, MaxBackoff time.Duration
}

type restorePage struct {
	Data  []backendDevice `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Meta struct {
		NextCursor *string `json:"nextCursor"`
	} `json:"meta"`
}

type backendDevice struct {
	ID       string            `json:"id"`
	Type     string            `json:"type"`
	Model    string            `json:"model"`
	Firmware string            `json:"firmwareVersion"`
	Location protocol.Location `json:"location"`
}

// errTransient marks failures worth retrying (network errors and 5xx).
var errTransient = errors.New("transient backend error")

// Restore powers on every API-registered device the backend knows about. It
// pages GET /api/v1/devices?origin=api, retrying network and 5xx errors with
// backoff until ctx ends, and returns nil once every page was processed.
// Unknown sites, invalid devices and devices already running are skipped.
// Any other failure (4xx, malformed or oversized response) is returned.
func Restore(ctx context.Context, rn *Runner, cfg RestoreConfig) error {
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: restoreHTTPTimeout}
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = defaultMinBackoff
	}
	if cfg.MaxBackoff < cfg.MinBackoff {
		cfg.MaxBackoff = max(defaultMaxBackoff, cfg.MinBackoff)
	}
	seen := map[string]struct{}{}
	cursor := ""
	restored := 0
	for pages := 0; pages < maxRestorePages; pages++ {
		p, err := fetchRestorePageWithRetry(ctx, cfg, cursor)
		if err != nil {
			return err
		}
		for _, d := range p.Data {
			if restoreOne(rn, d) {
				restored++
			}
		}
		if p.Meta.NextCursor == nil || *p.Meta.NextCursor == "" {
			slog.Info("provisioned devices restored", "count", restored)
			return nil
		}
		next := *p.Meta.NextCursor
		if _, dup := seen[next]; dup || next == cursor {
			return fmt.Errorf("restore: backend returned a repeated cursor %q", next)
		}
		seen[next] = struct{}{}
		cursor = next
	}
	return fmt.Errorf("restore: more than %d pages", maxRestorePages)
}

func restoreOne(rn *Runner, d backendDevice) bool {
	site, ok := SiteByName(d.Location.Site)
	if !ok {
		slog.Warn("restore: skipping device with unknown site", "device", d.ID, "site", d.Location.Site)
		return false
	}
	err := rn.startProvisioned(d.ID, d.Type, d.Model, d.Firmware, site)
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrAlreadyRunning):
		slog.Warn("restore: device already running", "device", d.ID)
	default:
		slog.Warn("restore: skipping device", "device", d.ID, "err", err)
	}
	return false
}

func fetchRestorePageWithRetry(ctx context.Context, cfg RestoreConfig, cursor string) (restorePage, error) {
	delay := cfg.MinBackoff
	for {
		p, err := fetchRestorePage(ctx, cfg, cursor)
		if err == nil || !errors.Is(err, errTransient) {
			return p, err
		}
		slog.Warn("restore: backend not ready, retrying", "err", err, "in", delay)
		select {
		case <-ctx.Done():
			return restorePage{}, fmt.Errorf("restore: %w", ctx.Err())
		case <-time.After(delay):
		}
		delay = min(delay*2, cfg.MaxBackoff)
	}
}

func fetchRestorePage(ctx context.Context, cfg RestoreConfig, cursor string) (restorePage, error) {
	u, err := url.Parse(cfg.BackendURL)
	if err != nil {
		return restorePage{}, fmt.Errorf("restore: backend url: %w", err)
	}
	u = u.JoinPath("api", "v1", "devices")
	q := url.Values{"origin": {"api"}, "limit": {fmt.Sprint(restorePageLimit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return restorePage{}, fmt.Errorf("restore: build request: %w", err)
	}
	resp, err := cfg.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return restorePage{}, fmt.Errorf("restore: %w", ctx.Err())
		}
		return restorePage{}, fmt.Errorf("%w: %w", errTransient, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Debug("restore: close body", "err", err)
		}
	}()
	switch {
	case resp.StatusCode >= 500:
		return restorePage{}, fmt.Errorf("%w: backend status %d", errTransient, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return restorePage{}, fmt.Errorf("restore: backend status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRestoreBody+1))
	if err != nil {
		return restorePage{}, fmt.Errorf("%w: read body: %w", errTransient, err)
	}
	if len(body) > maxRestoreBody {
		return restorePage{}, fmt.Errorf("restore: response exceeds %d bytes", maxRestoreBody)
	}
	var p restorePage
	if err := json.Unmarshal(body, &p); err != nil {
		return restorePage{}, fmt.Errorf("restore: decode response: %w", err)
	}
	if p.Error != nil {
		return restorePage{}, fmt.Errorf("restore: backend error %s: %s", p.Error.Code, p.Error.Message)
	}
	return p, nil
}
