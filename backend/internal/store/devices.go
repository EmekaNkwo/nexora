package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

// Device is a registered device row.
type Device struct {
	ID, Name, Type, Model, Firmware string
	Location                        protocol.Location
	Status                          string
	LastSeenAt                      *time.Time
	CreatedAt                       time.Time
}

// DeviceRepo persists devices.
type DeviceRepo struct{ pool *pgxpool.Pool }

// NewDeviceRepo returns a DeviceRepo backed by pool.
func NewDeviceRepo(pool *pgxpool.Pool) *DeviceRepo { return &DeviceRepo{pool: pool} }

// Upsert inserts a device or updates its metadata, preserving created_at.
func (r *DeviceRepo) Upsert(ctx context.Context, d Device) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO devices (id, name, type, model, firmware, site, city, region, lat, lng, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, type=EXCLUDED.type, model=EXCLUDED.model,
  firmware=EXCLUDED.firmware, site=EXCLUDED.site, city=EXCLUDED.city, region=EXCLUDED.region,
  lat=EXCLUDED.lat, lng=EXCLUDED.lng, status=EXCLUDED.status`,
		d.ID, d.Name, d.Type, d.Model, d.Firmware, d.Location.Site, d.Location.City, d.Location.Region, d.Location.Lat, d.Location.Lng, d.Status)
	if err != nil {
		return fmt.Errorf("upsert device %s: %w", d.ID, err)
	}
	return nil
}

// UpdateStatus sets a device's status and last-seen time.
func (r *DeviceRepo) UpdateStatus(ctx context.Context, id, status string, lastSeen time.Time) error {
	if _, err := r.pool.Exec(ctx, `UPDATE devices SET status=$2, last_seen_at=$3 WHERE id=$1`, id, status, lastSeen); err != nil {
		return fmt.Errorf("update status %s: %w", id, err)
	}
	return nil
}

// All returns every device ordered by id, for registry warm start.
func (r *DeviceRepo) All(ctx context.Context) ([]Device, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, name, type, model, firmware, site, city, region, lat, lng, status, last_seen_at, created_at FROM devices ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	devices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) {
		var d Device
		err := row.Scan(&d.ID, &d.Name, &d.Type, &d.Model, &d.Firmware, &d.Location.Site, &d.Location.City, &d.Location.Region,
			&d.Location.Lat, &d.Location.Lng, &d.Status, &d.LastSeenAt, &d.CreatedAt)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan devices: %w", err)
	}
	return devices, nil
}
