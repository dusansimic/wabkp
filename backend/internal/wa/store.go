package wa

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"go.mau.fi/whatsmeow/store/sqlstore"
)

// OpenStore opens the whatsmeow device store on its own connection pool and
// applies its migrations. dsn must use search_path=whatsmeow (see
// config.Config.WhatsmeowDatabaseURL), so its tables stay in that schema. The
// schema is created by the goose migrations of the app.
func OpenStore(ctx context.Context, dsn string, log *slog.Logger) (*sqlstore.Container, error) {
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open whatsmeow database: %w", err)
	}
	container := sqlstore.NewWithDB(sqlDB, "postgres", NewLogger(log, "wa/Store"))
	if err := container.Upgrade(ctx); err != nil {
		_ = container.Close()
		return nil, fmt.Errorf("upgrade whatsmeow database: %w", err)
	}
	return container, nil
}
