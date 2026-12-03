package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

// Device origins: how a device came to be registered.
const (
	OriginSelf = "self" // announced itself with a hello
	OriginAPI  = "api"  // registered through the REST API

	uniqueViolation = "23505" // Postgres SQLSTATE
)

// ErrDeviceExists is returned by Insert when the device id is already taken.
var ErrDeviceExists = errors.New("device already exists")

// Device is a registered device row.
type Device struct {
	ID, Name, Type, Model, Firmware string
	Origin                          string
	Location                        protocol.Location
	Status                          string
	LastSeenAt                      *time.Time
	CreatedAt                       time.Time
}

// DeviceRepo persists devices.
type DeviceRepo struct{ pool *pgxpool.Pool }

// NewDeviceRepo returns a DeviceRepo backed by pool.
func NewDeviceRepo(pool *pgxpool.Pool) *DeviceRepo { return &DeviceRepo{pool: pool} }

// Insert adds a new device and returns ErrDeviceExists if the id is taken. An empty Origin means self.
func (r *DeviceRepo) Insert(ctx context.Context, d Device) error {
	origin := d.Origin
	if origin == "" {
		origin = OriginSelf
	}
	_, err := r.pool.Exec(ctx, `
INSERT INTO devices (id, name, type, model, firmware, site, city, region, lat, lng, status, origin)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		d.ID, d.Name, d.Type, d.Model, d.Firmware, d.Location.Site, d.Location.City, d.Location.Region, d.Location.Lat, d.Location.Lng, d.Status, origin)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		return fmt.Errorf("insert device %s: %w", d.ID, ErrDeviceExists)
	}
	if err != nil {
		return fmt.Errorf("insert device %s: %w", d.ID, err)
	}
	return nil
}

// Upsert inserts a device or updates its metadata, preserving created_at, name and origin.
func (r *DeviceRepo) Upsert(ctx context.Context, d Device) error {
	_, err := r.pool.Exec(ctx, `
INSERT INTO devices (id, name, type, model, firmware, site, city, region, lat, lng, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (id) DO UPDATE SET type=EXCLUDED.type, model=EXCLUDED.model,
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
	rows, err := r.pool.Query(ctx, `SELECT id, name, type, model, firmware, site, city, region, lat, lng, status, last_seen_at, created_at, origin FROM devices ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	devices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) {
		var d Device
		err := row.Scan(&d.ID, &d.Name, &d.Type, &d.Model, &d.Firmware, &d.Location.Site, &d.Location.City, &d.Location.Region,
			&d.Location.Lat, &d.Location.Lng, &d.Status, &d.LastSeenAt, &d.CreatedAt, &d.Origin)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan devices: %w", err)
	}
	return devices, nil
}
