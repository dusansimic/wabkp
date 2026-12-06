package wa

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
)

// Status is the connection state of an account. The values are stored in
// app.wa_accounts.status.
type Status string

const (
	StatusPairing      Status = "pairing"
	StatusConnected    Status = "connected"
	StatusDisconnected Status = "disconnected"
	StatusUnlinked     Status = "unlinked"
	StatusBanned       Status = "banned"
)

// DetailClientOutdated is the status detail when WhatsApp rejects the
// whatsmeow version. The UI shows an "update wabkp" banner for it.
const DetailClientOutdated = "client_outdated"

// ErrAccountNotFound means no account has the given ID.
var ErrAccountNotFound = errors.New("account not found")

// Account is a linked WhatsApp account.
type Account struct {
	ID              int64
	JID             string
	LID             string
	PushName        string
	Status          Status
	StatusDetail    string
	HistoryProgress int
	CreatedAt       time.Time
	LastConnectedAt *time.Time
	BannedUntil     *time.Time
}

// StatusUpdate is a change of the account status.
type StatusUpdate struct {
	Status      Status
	Detail      string
	BannedUntil *time.Time
}

// AccountStore persists the accounts.
type AccountStore interface {
	List(ctx context.Context) ([]Account, error)
	// ListActive returns the accounts that are not unlinked.
	ListActive(ctx context.Context) ([]Account, error)
	Get(ctx context.Context, id int64) (Account, error)
	// InsertPaired creates the account of a new pairing, with status "pairing".
	InsertPaired(ctx context.Context, jid, lid, pushName string) (Account, error)
	SetStatus(ctx context.Context, id int64, u StatusUpdate) (Account, error)
	SetPushName(ctx context.Context, id int64, name string) error
	SetLID(ctx context.Context, id int64, lid string) error
	Delete(ctx context.Context, id int64) error
}

// PGAccountStore is the Postgres implementation of AccountStore.
type PGAccountStore struct {
	q *sqlcgen.Queries
}

// NewPGAccountStore returns an AccountStore that uses the app pool.
func NewPGAccountStore(pool *pgxpool.Pool) *PGAccountStore {
	return &PGAccountStore{q: sqlcgen.New(pool)}
}

var _ AccountStore = (*PGAccountStore)(nil)

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func accountFromRow(r sqlcgen.AppWaAccount) Account {
	return Account{
		ID:              r.ID,
		JID:             r.Jid,
		LID:             r.Lid,
		PushName:        r.PushName,
		Status:          Status(r.Status),
		StatusDetail:    r.StatusDetail,
		HistoryProgress: int(r.HistoryProgress),
		CreatedAt:       r.CreatedAt.Time,
		LastConnectedAt: timePtr(r.LastConnectedAt),
		BannedUntil:     timePtr(r.BannedUntil),
	}
}

func accountsFromRows(rows []sqlcgen.AppWaAccount) []Account {
	out := make([]Account, len(rows))
	for i, r := range rows {
		out[i] = accountFromRow(r)
	}
	return out
}

func (s *PGAccountStore) List(ctx context.Context) ([]Account, error) {
	rows, err := s.q.ListWAAccounts(ctx)
	return accountsFromRows(rows), err
}

func (s *PGAccountStore) ListActive(ctx context.Context) ([]Account, error) {
	rows, err := s.q.ListActiveWAAccounts(ctx)
	return accountsFromRows(rows), err
}

func (s *PGAccountStore) Get(ctx context.Context, id int64) (Account, error) {
	row, err := s.q.GetWAAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, err
	}
	return accountFromRow(row), nil
}

func (s *PGAccountStore) InsertPaired(ctx context.Context, jid, lid, pushName string) (Account, error) {
	row, err := s.q.InsertWAAccount(ctx, sqlcgen.InsertWAAccountParams{Jid: jid, Lid: lid, PushName: pushName})
	if err != nil {
		return Account{}, err
	}
	return accountFromRow(row), nil
}

func (s *PGAccountStore) SetStatus(ctx context.Context, id int64, u StatusUpdate) (Account, error) {
	var until pgtype.Timestamptz
	if u.BannedUntil != nil {
		until = pgtype.Timestamptz{Time: *u.BannedUntil, Valid: true}
	}
	row, err := s.q.UpdateWAAccountStatus(ctx, sqlcgen.UpdateWAAccountStatusParams{
		ID: id, Status: string(u.Status), StatusDetail: u.Detail, BannedUntil: until,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, err
	}
	return accountFromRow(row), nil
}

func (s *PGAccountStore) SetPushName(ctx context.Context, id int64, name string) error {
	return s.q.UpdateWAAccountPushName(ctx, sqlcgen.UpdateWAAccountPushNameParams{ID: id, PushName: name})
}

func (s *PGAccountStore) SetLID(ctx context.Context, id int64, lid string) error {
	return s.q.UpdateWAAccountLID(ctx, sqlcgen.UpdateWAAccountLIDParams{ID: id, Lid: lid})
}

func (s *PGAccountStore) Delete(ctx context.Context, id int64) error {
	return s.q.DeleteWAAccount(ctx, id)
}
