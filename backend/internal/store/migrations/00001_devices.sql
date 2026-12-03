-- +goose Up
CREATE TABLE devices (
  id           text PRIMARY KEY,
  name         text NOT NULL,
  type         text NOT NULL,
  model        text NOT NULL,
  firmware     text NOT NULL,
  site         text NOT NULL DEFAULT '',
  city         text NOT NULL DEFAULT '',
  region       text NOT NULL DEFAULT '',
  lat          double precision NOT NULL,
  lng          double precision NOT NULL,
  status       text NOT NULL DEFAULT 'offline',
  last_seen_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX devices_status_idx ON devices (status);
CREATE INDEX devices_region_idx ON devices (region);
-- +goose Down
DROP TABLE devices;
