// Package watest has fakes of the wa package for tests: a fake client, an
// in-memory account store and a fake device store.
package watest

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/internal/wa"
)

var errNotImplemented = errors.New("watest: not implemented")

// DeviceContainer is a store.DeviceContainer that only records deletions.
type DeviceContainer struct {
	mu      sync.Mutex
	Deleted []types.JID
}

func (c *DeviceContainer) PutDevice(context.Context, *store.Device) error { return nil }

func (c *DeviceContainer) DeleteDevice(_ context.Context, d *store.Device) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Deleted = append(c.Deleted, d.GetJID())
	return nil
}

// DeletedJIDs returns the JIDs of the deleted devices.
func (c *DeviceContainer) DeletedJIDs() []types.JID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]types.JID(nil), c.Deleted...)
}

// Devices is a fake wa.DeviceStore.
type Devices struct {
	Container *DeviceContainer
	mu        sync.Mutex
	devices   []*store.Device
	created   []*store.Device
}

// NewDevices returns an empty device store.
func NewDevices() *Devices { return &Devices{Container: &DeviceContainer{}} }

// Add puts a paired device with the given JID in the store and returns it.
func (d *Devices) Add(jid types.JID) *store.Device {
	dev := &store.Device{ID: &jid, Container: d.Container}
	d.mu.Lock()
	d.devices = append(d.devices, dev)
	d.mu.Unlock()
	return dev
}

func (d *Devices) GetAllDevices(context.Context) ([]*store.Device, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*store.Device(nil), d.devices...), nil
}

// NewDevice returns a new unpaired device (no JID).
func (d *Devices) NewDevice() *store.Device {
	dev := &store.Device{Container: d.Container}
	d.mu.Lock()
	d.created = append(d.created, dev)
	d.mu.Unlock()
	return dev
}

// Created returns the devices that NewDevice made.
func (d *Devices) Created() []*store.Device {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*store.Device(nil), d.created...)
}

var _ wa.DeviceStore = (*Devices)(nil)

// FakeClient is a wa.Client without network.
type FakeClient struct {
	Dev *store.Device
	// QR is returned by GetQRChannel. Tests send the items.
	QR chan whatsmeow.QRChannelItem

	mu         sync.Mutex
	handlers   map[uint32]func(any) bool
	order      []uint32
	nextID     uint32
	connected  bool
	calls      []string
	push       string
	ConnectErr error
	LogoutErr  error
	// PairPhoneFn is called by PairPhone. Default returns "ABCD-EFGH".
	PairPhoneFn func(phone string) (string, error)

	// LIDs and Contacts are the in-memory stores of the device.
	LIDs     *MemLIDs
	Contacts *MemContacts
	// Groups is the answer of GetJoinedGroups. GroupsErr makes it fail.
	Groups    []*types.GroupInfo
	GroupsErr error
	// GroupInfos is the answer of GetGroupInfo.
	GroupInfos map[types.JID]*types.GroupInfo

	// DownloadFn is called by DownloadToFile. It writes the media into file.
	// Default: fails with an error.
	DownloadFn func(ctx context.Context, msg whatsmeow.DownloadableMessage, file whatsmeow.File) error
	// RetryErr makes SendMediaRetryReceipt fail.
	RetryErr error
	// PeerFn is called by SendPeerMessage. Default: succeeds.
	PeerFn func(ctx context.Context, msg *waE2E.Message) error
	// PictureFn is the answer of GetProfilePictureInfo.
	PictureFn func(jid types.JID) (*types.ProfilePictureInfo, error)

	retries  []RetryReceipt
	oldest   []types.MessageInfo
	peerSent int
}

// RetryReceipt is a call of SendMediaRetryReceipt.
type RetryReceipt struct {
	Info     types.MessageInfo
	MediaKey []byte
	At       time.Time
}

// RetryReceipts returns the media retry receipts that were sent.
func (f *FakeClient) RetryReceipts() []RetryReceipt {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]RetryReceipt(nil), f.retries...)
}

// HistoryRequests returns the oldest-message arguments of the history requests that were built.
func (f *FakeClient) HistoryRequests() []types.MessageInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]types.MessageInfo(nil), f.oldest...)
}

// PeerMessagesSent returns the number of SendPeerMessage calls.
func (f *FakeClient) PeerMessagesSent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peerSent
}

var _ wa.Client = (*FakeClient)(nil)

// NewFakeClient returns a fake client for the device.
func NewFakeClient(dev *store.Device) *FakeClient {
	f := &FakeClient{
		Dev:      dev,
		QR:       make(chan whatsmeow.QRChannelItem, 8),
		handlers: make(map[uint32]func(any) bool),
		LIDs:     NewMemLIDs(),
		Contacts: NewMemContacts(),
	}
	if dev.LIDs == nil {
		dev.LIDs = f.LIDs
	}
	if dev.Contacts == nil {
		dev.Contacts = f.Contacts
	}
	return f
}

func (f *FakeClient) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

// Calls returns the names of the methods that were called, in order.
func (f *FakeClient) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Called tells if the method was called.
func (f *FakeClient) Called(name string) bool {
	for _, c := range f.Calls() {
		if c == name {
			return true
		}
	}
	return false
}

// SetPushName sets the value that PushName returns.
func (f *FakeClient) SetPushName(name string) {
	f.mu.Lock()
	f.push = name
	f.mu.Unlock()
}

// HandlerCount returns the number of registered event handlers.
func (f *FakeClient) HandlerCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.handlers)
}

// Emit sends an event to all handlers like whatsmeow does. It returns false
// if a handler reports a failure.
func (f *FakeClient) Emit(evt any) bool {
	f.mu.Lock()
	var list []func(any) bool
	for _, id := range f.order {
		if h, ok := f.handlers[id]; ok {
			list = append(list, h)
		}
	}
	f.mu.Unlock()
	for _, h := range list {
		if !h(evt) {
			return false
		}
	}
	return true
}

func (f *FakeClient) JID() types.JID { return f.Dev.GetJID() }

func (f *FakeClient) PushName() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.push
}

func (f *FakeClient) Connect(context.Context) error {
	f.record("Connect")
	if f.ConnectErr != nil {
		return f.ConnectErr
	}
	f.mu.Lock()
	f.connected = true
	f.mu.Unlock()
	return nil
}

func (f *FakeClient) Disconnect() {
	f.record("Disconnect")
	f.mu.Lock()
	f.connected = false
	f.mu.Unlock()
}

func (f *FakeClient) Logout(context.Context) error {
	f.record("Logout")
	if f.LogoutErr != nil {
		return f.LogoutErr
	}
	f.mu.Lock()
	f.connected = false
	f.mu.Unlock()
	// whatsmeow deletes the device keys on logout.
	return f.Dev.Delete(context.Background())
}

func (f *FakeClient) IsConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *FakeClient) IsLoggedIn() bool { return f.IsConnected() }

func (f *FakeClient) AddEventHandler(h func(any) bool) uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.handlers[f.nextID] = h
	f.order = append(f.order, f.nextID)
	return f.nextID
}

func (f *FakeClient) RemoveEventHandler(id uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.handlers, id)
}

func (f *FakeClient) GetQRChannel(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	f.record("GetQRChannel")
	return f.QR, nil
}

func (f *FakeClient) PairPhone(_ context.Context, phone string) (string, error) {
	f.record("PairPhone")
	if f.PairPhoneFn != nil {
		return f.PairPhoneFn(phone)
	}
	return "ABCD-EFGH", nil
}

func (f *FakeClient) Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return nil, errNotImplemented
}

func (f *FakeClient) DownloadToFile(ctx context.Context, msg whatsmeow.DownloadableMessage, file whatsmeow.File) error {
	f.record("DownloadToFile")
	if f.DownloadFn == nil {
		return errNotImplemented
	}
	return f.DownloadFn(ctx, msg, file)
}

func (f *FakeClient) SendMediaRetryReceipt(_ context.Context, info *types.MessageInfo, key []byte) error {
	f.record("SendMediaRetryReceipt")
	if f.RetryErr != nil {
		return f.RetryErr
	}
	f.mu.Lock()
	f.retries = append(f.retries, RetryReceipt{Info: *info, MediaKey: key, At: time.Now()})
	f.mu.Unlock()
	return nil
}

func (f *FakeClient) BuildHistorySyncRequest(oldest *types.MessageInfo, _ int) *waE2E.Message {
	f.mu.Lock()
	f.oldest = append(f.oldest, *oldest)
	f.mu.Unlock()
	return &waE2E.Message{}
}

func (f *FakeClient) SendPeerMessage(ctx context.Context, msg *waE2E.Message) (whatsmeow.SendResponse, error) {
	f.record("SendPeerMessage")
	f.mu.Lock()
	f.peerSent++
	f.mu.Unlock()
	if f.PeerFn != nil {
		return whatsmeow.SendResponse{}, f.PeerFn(ctx, msg)
	}
	return whatsmeow.SendResponse{}, nil
}

func (f *FakeClient) GetJoinedGroups(context.Context) ([]*types.GroupInfo, error) {
	f.record("GetJoinedGroups")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.GroupsErr != nil {
		return nil, f.GroupsErr
	}
	return append([]*types.GroupInfo(nil), f.Groups...), nil
}

func (f *FakeClient) GetGroupInfo(_ context.Context, jid types.JID) (*types.GroupInfo, error) {
	f.record("GetGroupInfo")
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.GroupInfos[jid]; ok {
		return info, nil
	}
	return nil, errors.New("watest: group not found")
}

func (f *FakeClient) GetProfilePictureInfo(_ context.Context, jid types.JID, _ *whatsmeow.GetProfilePictureParams) (*types.ProfilePictureInfo, error) {
	f.record("GetProfilePictureInfo")
	if f.PictureFn == nil {
		return nil, errNotImplemented
	}
	return f.PictureFn(jid)
}

// ParseWebMessage runs the real whatsmeow parser with the JID of the device.
func (f *FakeClient) ParseWebMessage(chat types.JID, msg *waWeb.WebMessageInfo) (*events.Message, error) {
	return wa.NewOfflineParser(f.Dev.GetJID(), f.Dev.GetLID()).ParseWebMessage(chat, msg)
}

func (f *FakeClient) Store() *store.Device { return f.Dev }

// Factory records the clients it creates.
type Factory struct {
	mu      sync.Mutex
	clients []*FakeClient
	// Hook can change a new client, for example to set ConnectErr.
	Hook func(*FakeClient)
}

// New is the wa.ClientFactory.
func (f *Factory) New(dev *store.Device) wa.Client {
	c := NewFakeClient(dev)
	if f.Hook != nil {
		f.Hook(c)
	}
	f.mu.Lock()
	f.clients = append(f.clients, c)
	f.mu.Unlock()
	return c
}

// Clients returns the clients created so far.
func (f *Factory) Clients() []*FakeClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*FakeClient(nil), f.clients...)
}

// Guard is a wa.LockGuard with a fixed answer.
type Guard bool

func (g Guard) Held(context.Context) bool { return bool(g) }

// Accounts is an in-memory wa.AccountStore.
type Accounts struct {
	// FailInsert makes InsertPaired fail.
	FailInsert error

	mu     sync.Mutex
	nextID int64
	rows   map[int64]wa.Account
}

// NewAccounts returns an empty store.
func NewAccounts() *Accounts { return &Accounts{rows: make(map[int64]wa.Account)} }

var _ wa.AccountStore = (*Accounts)(nil)

// Put adds an account with the given JID and status and returns it.
func (a *Accounts) Put(jid string, status wa.Status) wa.Account {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.nextID++
	acct := wa.Account{ID: a.nextID, JID: jid, Status: status, CreatedAt: time.Now()}
	a.rows[acct.ID] = acct
	return acct
}

func (a *Accounts) sorted(keep func(wa.Account) bool) []wa.Account {
	var out []wa.Account
	for id := int64(1); id <= a.nextID; id++ {
		if r, ok := a.rows[id]; ok && keep(r) {
			out = append(out, r)
		}
	}
	return out
}

func (a *Accounts) List(context.Context) ([]wa.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sorted(func(wa.Account) bool { return true }), nil
}

func (a *Accounts) ListActive(context.Context) ([]wa.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sorted(func(r wa.Account) bool { return r.Status != wa.StatusUnlinked }), nil
}

func (a *Accounts) Get(_ context.Context, id int64) (wa.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.rows[id]
	if !ok {
		return wa.Account{}, wa.ErrAccountNotFound
	}
	return r, nil
}

func (a *Accounts) InsertPaired(_ context.Context, jid, lid, pushName string) (wa.Account, error) {
	if a.FailInsert != nil {
		return wa.Account{}, a.FailInsert
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, r := range a.rows {
		if r.JID == jid {
			r.LID, r.PushName, r.Status, r.StatusDetail, r.BannedUntil = lid, pushName, wa.StatusPairing, "", nil
			a.rows[id] = r
			return r, nil
		}
	}
	a.nextID++
	acct := wa.Account{ID: a.nextID, JID: jid, LID: lid, PushName: pushName, Status: wa.StatusPairing, CreatedAt: time.Now()}
	a.rows[acct.ID] = acct
	return acct, nil
}

func (a *Accounts) SetStatus(_ context.Context, id int64, u wa.StatusUpdate) (wa.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.rows[id]
	if !ok {
		return wa.Account{}, wa.ErrAccountNotFound
	}
	r.Status, r.StatusDetail, r.BannedUntil = u.Status, u.Detail, u.BannedUntil
	if u.Status == wa.StatusConnected {
		now := time.Now()
		r.LastConnectedAt = &now
	}
	a.rows[id] = r
	return r, nil
}

func (a *Accounts) SetPushName(_ context.Context, id int64, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r, ok := a.rows[id]; ok {
		r.PushName = name
		a.rows[id] = r
	}
	return nil
}

func (a *Accounts) SetLID(_ context.Context, id int64, lid string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r, ok := a.rows[id]; ok {
		r.LID = lid
		a.rows[id] = r
	}
	return nil
}

func (a *Accounts) Delete(_ context.Context, id int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.rows, id)
	return nil
}
