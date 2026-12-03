-- +goose Up
ALTER TABLE devices ADD COLUMN origin text NOT NULL DEFAULT 'self' CHECK (origin IN ('self', 'api'));
-- +goose Down
ALTER TABLE devices DROP COLUMN origin;
