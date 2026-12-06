-- +goose Up
CREATE SCHEMA app;
CREATE SCHEMA whatsmeow;

-- +goose Down
DROP SCHEMA whatsmeow;
DROP SCHEMA app;
