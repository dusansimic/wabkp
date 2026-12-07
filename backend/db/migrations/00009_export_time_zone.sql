-- +goose Up
-- IANA time zone name of an export. The writers show times in this zone.
ALTER TABLE app.exports ADD COLUMN time_zone text NOT NULL DEFAULT 'UTC';

-- +goose Down
ALTER TABLE app.exports DROP COLUMN time_zone;
