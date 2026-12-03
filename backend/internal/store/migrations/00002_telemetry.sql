-- +goose Up
CREATE EXTENSION IF NOT EXISTS timescaledb;
CREATE TABLE telemetry (
  device_id text        NOT NULL,
  ts        timestamptz NOT NULL,
  metric    smallint    NOT NULL,
  value     real        NOT NULL,
  PRIMARY KEY (device_id, metric, ts)
);
SELECT create_hypertable('telemetry', by_range('ts', INTERVAL '1 day'));
ALTER TABLE telemetry SET (timescaledb.compress, timescaledb.compress_segmentby = 'device_id, metric', timescaledb.compress_orderby = 'ts DESC');
SELECT add_compression_policy('telemetry', INTERVAL '2 days');
SELECT add_retention_policy('telemetry', INTERVAL '30 days');
-- +goose Down
DROP TABLE telemetry;
