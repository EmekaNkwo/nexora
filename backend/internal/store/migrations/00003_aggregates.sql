-- +goose NO TRANSACTION
-- +goose Up
CREATE MATERIALIZED VIEW telemetry_1m WITH (timescaledb.continuous) AS
  SELECT device_id, metric, time_bucket(INTERVAL '1 minute', ts) AS bucket,
         avg(value) AS avg, min(value) AS min, max(value) AS max, count(*) AS count, last(value, ts) AS last
  FROM telemetry GROUP BY device_id, metric, bucket WITH NO DATA;
ALTER MATERIALIZED VIEW telemetry_1m SET (timescaledb.materialized_only = false);
SELECT add_continuous_aggregate_policy('telemetry_1m', start_offset => INTERVAL '3 hours', end_offset => INTERVAL '1 minute', schedule_interval => INTERVAL '1 minute');
CREATE MATERIALIZED VIEW telemetry_1h WITH (timescaledb.continuous) AS
  SELECT device_id, metric, time_bucket(INTERVAL '1 hour', ts) AS bucket,
         avg(value) AS avg, min(value) AS min, max(value) AS max, count(*) AS count, last(value, ts) AS last
  FROM telemetry GROUP BY device_id, metric, bucket WITH NO DATA;
ALTER MATERIALIZED VIEW telemetry_1h SET (timescaledb.materialized_only = false);
SELECT add_continuous_aggregate_policy('telemetry_1h', start_offset => INTERVAL '3 days', end_offset => INTERVAL '1 hour', schedule_interval => INTERVAL '30 minutes');
-- +goose Down
DROP MATERIALIZED VIEW telemetry_1h;
DROP MATERIALIZED VIEW telemetry_1m;
