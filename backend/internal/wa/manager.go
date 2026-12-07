package wa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"
)

var (
	// ErrNotStarted means the manager did not start yet.
	ErrNotStarted = errors.New("whatsapp manager is not started")
	// ErrLockNotHeld means the single-instance database lock is not held.
	// The manager never connects without it, because two processes with the
	// same device keys replace each other's connection.
	ErrLockNotHeld = errors.New("single-instance database lock is not held")
	// ErrNotLinked means the account has no device to use (unlinked).
	ErrNotLinked = errors.New("account is not linked")
	// ErrAlreadyConnected means the client is connected already.
	ErrAlreadyConnected = errors.New("client is already connected")
	// ErrUnlinkFailed means WhatsApp did not accept the unlink request.
	ErrUnlinkFailed = errors.New("unlink request failed")
	// ErrConnectFailed means the connection to WhatsApp could not open.
	ErrConnectFailed = errors.New("connect to WhatsApp failed")
)

// LockGuard tells if this process holds the single-instance database lock.
type LockGuard interface {
	Held(ctx context.Context) bool
}

// DeviceStore is the part of the whatsmeow sqlstore container that the
// manager uses.
type DeviceStore interface {
	GetAllDevices(ctx context.Context) ([]*store.Device, error)
	NewDevice() *store.Device
}

// DeleteHook runs when an account is deleted, before the account row and the
// device keys are removed. Later phases register hooks that delete the data
// of the account (chats, messages, segments, media) when deleteData is true.
// If a hook returns an error, nothing is deleted.
type DeleteHook func(ctx context.Context, accountID int64, deleteData bool) error

// Options are the dependencies of the Manager.
type Options struct {
	Log       *slog.Logger
	Accounts  AccountStore
	Devices   DeviceStore
	NewClient ClientFactory
	// Guard proves that the single-instance lock is held. Required.
	Guard LockGuard
	// Router receives the events of all accounts. Optional.
	Router *Router
}

// Manager owns one WhatsApp client per linked account.
type Manager struct {
	log       *slog.Logger
	accounts  AccountStore
	devices   DeviceStore
	newClient ClientFactory
	guard     LockGuard
	router    *Router

	// ctx lives until Close. Clients connect with it, because whatsmeow ties
	// the lifetime of the connection to the context of Connect.
	ctx    context.Context
	cancel context.CancelFunc

	started atomic.Bool

	mu      sync.Mutex
	clients map[int64]*managed
	hooks   []DeleteHook

	pairMu  sync.Mutex
	pairing *Pairing
}

// NewManager creates a manager. Call Start to connect the accounts.
func NewManager(opts Options) *Manager {
	router := opts.Router
	if router == nil {
		router = NewRouter()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		log:       opts.Log,
		accounts:  opts.Accounts,
		devices:   opts.Devices,
		newClient: opts.NewClient,
		guard:     opts.Guard,
		router:    router,
		ctx:       ctx,
		cancel:    cancel,
		clients:   make(map[int64]*managed),
	}
}

// Router returns the event router. Subscribe to it to receive events.
func (m *Manager) Router() *Router { return m.router }

// OnDelete registers a hook for account deletion.
func (m *Manager) OnDelete(h DeleteHook) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooks = append(m.hooks, h)
}

// Client returns the client of an account. It returns false if the account is
// unknown or unlinked.
func (m *Manager) Client(accountID int64) (Client, bool) {
	h := m.get(accountID)
	if h == nil {
		return nil, false
	}
	return h.client, true
}

func (m *Manager) get(id int64) *managed {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clients[id]
}

// Start connects all accounts that are not unlinked. It needs the
// single-instance lock. Connection errors are logged and shown as account
// status. They do not stop the start.
func (m *Manager) Start(ctx context.Context) error {
	if m.guard == nil || !m.guard.Held(ctx) {
		return ErrLockNotHeld
	}
	devices, err := m.devices.GetAllDevices(ctx)
	if err != nil {
		return fmt.Errorf("load devices: %w", err)
	}
	accts, err := m.accounts.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("load accounts: %w", err)
	}
	byJID := make(map[string]*store.Device, len(devices))
	for _, d := range devices {
		if d.ID != nil {
			byJID[d.ID.String()] = d
		}
	}

	var wg sync.WaitGroup
	for _, a := range accts {
		dev := byJID[a.JID]
		delete(byJID, a.JID)
		if dev == nil {
			m.log.Warn("device keys of account are missing, marking it unlinked", "account", a.ID, "jid", a.JID)
			m.setStatus(ctx, a.ID, StatusUpdate{Status: StatusUnlinked, Detail: "device keys not found"})
			continue
		}
		h := m.attach(a.ID, dev)
		m.setStatus(ctx, a.ID, StatusUpdate{Status: StatusDisconnected, Detail: "connecting"})
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.client.Connect(m.ctx); err != nil && !errors.Is(err, ErrAlreadyConnected) {
				m.log.Error("connect account", "account", a.ID, "error", err)
				m.setStatus(m.ctx, a.ID, StatusUpdate{Status: StatusDisconnected, Detail: "connect failed: " + err.Error()})
			}
		}()
	}
	for jid := range byJID {
		m.log.Warn("device in whatsmeow store has no account, ignoring it", "jid", jid)
	}
	wg.Wait()
	m.started.Store(true)
	m.log.Info("whatsapp manager started", "accounts", len(accts))
	return nil
}

// CancelPairing cancels a running pairing, if there is one. The shutdown
// calls it so that the pairing stream ends.
func (m *Manager) CancelPairing() {
	m.pairMu.Lock()
	p := m.pairing
	m.pairMu.Unlock()
	if p != nil {
		p.Cancel()
	}
}

// Close cancels a running pairing and disconnects all clients. It is safe to
// call it more than once.
func (m *Manager) Close() {
	m.CancelPairing()

	m.started.Store(false)
	m.cancel()
	m.mu.Lock()
	all := make([]*managed, 0, len(m.clients))
	for _, h := range m.clients {
		all = append(all, h)
	}
	m.clients = make(map[int64]*managed)
	m.mu.Unlock()
	for _, h := range all {
		h.client.RemoveEventHandler(h.handlerID)
		h.client.Disconnect()
	}
}

// attach creates the client of an existing account and registers it.
func (m *Manager) attach(accountID int64, dev *store.Device) *managed {
	h := &managed{m: m, client: m.newClient(dev)}
	h.accountID.Store(accountID)
	h.handlerID = h.client.AddEventHandler(h.handle)
	m.mu.Lock()
	m.clients[accountID] = h
	m.mu.Unlock()
	return h
}

// forget removes the client from the map and the handler from the client.
// Do not call it from an event handler.
func (m *Manager) forget(accountID int64, h *managed) {
	m.mu.Lock()
	if m.clients[accountID] == h {
		delete(m.clients, accountID)
	}
	m.mu.Unlock()
	h.client.RemoveEventHandler(h.handlerID)
}

func (m *Manager) setStatus(ctx context.Context, id int64, u StatusUpdate) {
	if _, err := m.accounts.SetStatus(ctx, id, u); err != nil {
		m.log.Error("save account status", "account", id, "status", u.Status, "error", err)
	}
}

// Reconnect connects an account again, for example after a stream replace or
// a long network outage.
func (m *Manager) Reconnect(ctx context.Context, id int64) (Account, error) {
	acct, err := m.accounts.Get(ctx, id)
	if err != nil {
		return Account{}, err
	}
	h := m.get(id)
	if h == nil || acct.Status == StatusUnlinked {
		return Account{}, ErrNotLinked
	}
	if h.client.IsConnected() {
		return acct, nil
	}
	m.setStatus(ctx, id, StatusUpdate{Status: StatusDisconnected, Detail: "connecting"})
	if err := h.client.Connect(m.ctx); err != nil && !errors.Is(err, ErrAlreadyConnected) {
		m.setStatus(ctx, id, StatusUpdate{Status: StatusDisconnected, Detail: "connect failed: " + err.Error()})
		return Account{}, fmt.Errorf("%w: %w", ErrConnectFailed, err)
	}
	return m.accounts.Get(ctx, id)
}

// Unlink removes this device from the phone and deletes the device keys. The
// account row and all data stay, with status "unlinked".
func (m *Manager) Unlink(ctx context.Context, id int64) (Account, error) {
	acct, err := m.accounts.Get(ctx, id)
	if err != nil {
		return Account{}, err
	}
	h := m.get(id)
	if h == nil || acct.Status == StatusUnlinked {
		return Account{}, ErrNotLinked
	}

	// Stop status updates and routing while the logout runs.
	h.accountID.Store(0)
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := h.client.Logout(lctx); err != nil {
		h.accountID.Store(id)
		return Account{}, fmt.Errorf("%w: %w", ErrUnlinkFailed, err)
	}
	m.forget(id, h)
	return m.accounts.SetStatus(ctx, id, StatusUpdate{Status: StatusUnlinked, Detail: "unlinked in wabkp"})
}

// Delete removes the account. deleteData asks the delete hooks to remove the
// data of the account too. The device is removed from the phone if the
// connection is up. If that fails, only the local keys are deleted, and the
// owner must remove the device in WhatsApp on the phone.
func (m *Manager) Delete(ctx context.Context, id int64, deleteData bool) error {
	acct, err := m.accounts.Get(ctx, id)
	if err != nil {
		return err
	}
	h := m.get(id)
	if h != nil {
		h.accountID.Store(0) // no more status updates and routing
	}

	m.mu.Lock()
	hooks := append([]DeleteHook(nil), m.hooks...)
	m.mu.Unlock()
	for _, hook := range hooks {
		if err := hook(ctx, id, deleteData); err != nil {
			if h != nil {
				h.accountID.Store(id)
			}
			return fmt.Errorf("delete account data: %w", err)
		}
	}

	if h != nil {
		m.forget(id, h)
		if acct.Status != StatusUnlinked && h.client.IsConnected() {
			lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := h.client.Logout(lctx); err != nil {
				m.log.Warn("remove device from phone failed, deleting local keys only", "account", id, "error", err)
			}
			cancel()
		}
		h.client.Disconnect()
		if dev := h.client.Store(); dev != nil && dev.ID != nil {
			if err := dev.Delete(ctx); err != nil {
				m.log.Error("delete device keys", "account", id, "error", err)
			}
		}
	}
	return m.accounts.Delete(ctx, id)
}

// managed is a client with its event handler. For a client that is in the
// pairing flow, accountID is 0 until PairSuccess.
type managed struct {
	m         *Manager
	client    Client
	handlerID uint32
	accountID atomic.Int64
	// paired gets the result of PairSuccess. Only set for pairing clients.
	paired chan pairResult
}

type pairResult struct {
	account Account
	err     error
}

// handle is the whatsmeow event handler. It must be fast. The result false
// means that the event was not processed, so WhatsApp sends it again.
func (h *managed) handle(evt any) bool {
	m := h.m
	if ps, ok := evt.(*events.PairSuccess); ok {
		h.onPairSuccess(ps)
		return true
	}
	id := h.accountID.Load()
	if id == 0 {
		return true
	}
	m.applyEvent(h, id, evt)
	if err := m.router.dispatch(m.ctx, id, evt); err != nil {
		m.log.Error("event subscriber failed, event will be delivered again", "account", id, "type", fmt.Sprintf("%T", evt), "error", err)
		return false
	}
	return true
}

// onPairSuccess creates the account row. It runs inside the event loop of the
// client, so the account exists before the first Connected event arrives.
func (h *managed) onPairSuccess(ps *events.PairSuccess) {
	m := h.m
	ctx, cancel := context.WithTimeout(m.ctx, 10*time.Second)
	defer cancel()

	jid := h.client.JID()
	if jid.IsEmpty() {
		jid = ps.ID
	}
	lid := ""
	if !ps.LID.IsEmpty() {
		lid = ps.LID.String()
	}
	acct, err := m.accounts.InsertPaired(ctx, jid.String(), lid, h.client.PushName())
	if err != nil {
		m.log.Error("save paired account", "jid", jid, "error", err)
		h.sendPairResult(pairResult{err: fmt.Errorf("save account: %w", err)})
		return
	}
	h.accountID.Store(acct.ID)
	m.mu.Lock()
	m.clients[acct.ID] = h
	m.mu.Unlock()
	m.log.Info("account paired", "account", acct.ID, "jid", jid)
	h.sendPairResult(pairResult{account: acct})
}

func (h *managed) sendPairResult(r pairResult) {
	if h.paired == nil {
		return
	}
	select {
	case h.paired <- r:
	default:
	}
}

// applyEvent saves the status change of an event and runs side effects.
func (m *Manager) applyEvent(h *managed, id int64, evt any) {
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()

	if upd, ok := StatusForEvent(evt, time.Now()); ok {
		level := slog.LevelInfo
		switch evt.(type) {
		case *events.ClientOutdated, *events.TemporaryBan, *events.StreamReplaced:
			level = slog.LevelError
		case *events.LoggedOut:
			level = slog.LevelWarn
		}
		m.log.Log(ctx, level, "account status changed", "account", id, "status", upd.Status, "detail", upd.Detail)
		m.setStatus(ctx, id, upd)
	}

	switch e := evt.(type) {
	case *events.Connected:
		m.syncIdentity(ctx, h, id)
	case *events.PushNameSetting:
		if name := e.Action.GetName(); name != "" {
			m.savePushName(ctx, id, name)
		}
	case *events.PushName:
		// A message from another device of the owner can carry a new name.
		own := h.client.JID().ToNonAD()
		if e.NewPushName != "" && (e.JID.ToNonAD() == own || e.JIDAlt.ToNonAD() == own) {
			m.savePushName(ctx, id, e.NewPushName)
		}
	case *events.LoggedOut:
		// whatsmeow already deleted the device keys. Keep the data, drop the client.
		go func() {
			m.forget(id, h)
			h.client.Disconnect()
		}()
	}
}

// syncIdentity copies the push name and the LID of the device to the account.
func (m *Manager) syncIdentity(ctx context.Context, h *managed, id int64) {
	if name := h.client.PushName(); name != "" {
		m.savePushName(ctx, id, name)
	}
	if dev := h.client.Store(); dev != nil {
		if lid := dev.GetLID(); !lid.IsEmpty() {
			if err := m.accounts.SetLID(ctx, id, lid.String()); err != nil {
				m.log.Error("save account lid", "account", id, "error", err)
			}
		}
	}
}

func (m *Manager) savePushName(ctx context.Context, id int64, name string) {
	if err := m.accounts.SetPushName(ctx, id, name); err != nil {
		m.log.Error("save push name", "account", id, "error", err)
	}
}
