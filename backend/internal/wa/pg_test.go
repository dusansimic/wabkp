package wa_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/dusansimic/wabkp/backend/internal/config"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

func TestPGAccountStore(t *testing.T) {
	ctx := context.Background()
	s := wa.NewPGAccountStore(dbtest.Pool(t))

	a, err := s.InsertPaired(ctx, "111:1@s.whatsapp.net", "9@lid", "Dusan")
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != wa.StatusPairing || a.PushName != "Dusan" || a.LastConnectedAt != nil {
		t.Fatalf("inserted: %+v", a)
	}

	// Connected sets last_connected_at, other statuses keep it.
	a, err = s.SetStatus(ctx, a.ID, wa.StatusUpdate{Status: wa.StatusConnected})
	if err != nil || a.LastConnectedAt == nil {
		t.Fatalf("connected: %+v %v", a, err)
	}
	first := *a.LastConnectedAt
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	a, err = s.SetStatus(ctx, a.ID, wa.StatusUpdate{Status: wa.StatusBanned, Detail: "ban", BannedUntil: &until})
	if err != nil {
		t.Fatal(err)
	}
	if a.LastConnectedAt == nil || !a.LastConnectedAt.Equal(first) {
		t.Errorf("last_connected_at changed: %v vs %v", a.LastConnectedAt, first)
	}
	if a.BannedUntil == nil || !a.BannedUntil.Equal(until) || a.StatusDetail != "ban" {
		t.Errorf("banned: %+v", a)
	}

	if err := s.SetPushName(ctx, a.ID, "New"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLID(ctx, a.ID, "10@lid"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, a.ID)
	if err != nil || got.PushName != "New" || got.LID != "10@lid" {
		t.Fatalf("get: %+v %v", got, err)
	}

	// Pairing the same JID again reuses the row.
	again, err := s.InsertPaired(ctx, "111:1@s.whatsapp.net", "", "Again")
	if err != nil || again.ID != a.ID || again.Status != wa.StatusPairing || again.BannedUntil != nil {
		t.Fatalf("re-insert: %+v %v", again, err)
	}

	other, _ := s.InsertPaired(ctx, "222:1@s.whatsapp.net", "", "")
	if _, err := s.SetStatus(ctx, other.ID, wa.StatusUpdate{Status: wa.StatusUnlinked}); err != nil {
		t.Fatal(err)
	}
	all, _ := s.List(ctx)
	active, _ := s.ListActive(ctx)
	if len(all) != 2 || len(active) != 1 || active[0].ID != a.ID {
		t.Errorf("list: all=%d active=%d", len(all), len(active))
	}

	if err := s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, a.ID); !errors.Is(err, wa.ErrAccountNotFound) {
		t.Errorf("after delete: %v", err)
	}
	if _, err := s.SetStatus(ctx, a.ID, wa.StatusUpdate{Status: wa.StatusConnected}); !errors.Is(err, wa.ErrAccountNotFound) {
		t.Errorf("status of deleted: %v", err)
	}
	if err := s.Delete(ctx, 12345); err != nil {
		t.Errorf("delete unknown must not fail: %v", err)
	}
}

func TestOpenStoreCreatesDeviceTablesInWhatsmeowSchema(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t)
	cfg := &config.Config{DatabaseURL: pool.Config().ConnString()}
	dsn, err := cfg.WhatsmeowDatabaseURL()
	if err != nil {
		t.Fatal(err)
	}
	container, err := wa.OpenStore(ctx, dsn, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = container.Close() }()

	var n int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'whatsmeow' AND table_name = 'whatsmeow_device'`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("whatsmeow_device in schema whatsmeow: n=%d err=%v", n, err)
	}
	devices, err := container.GetAllDevices(ctx)
	if err != nil || len(devices) != 0 {
		t.Fatalf("devices: %v %v", devices, err)
	}
	// An unpaired device is not stored.
	_ = container.NewDevice()
	devices, _ = container.GetAllDevices(ctx)
	if len(devices) != 0 {
		t.Errorf("unpaired device was stored")
	}
}
