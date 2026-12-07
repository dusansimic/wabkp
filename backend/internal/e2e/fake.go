//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

// Media download modes of the fake.
const (
	// ModeOK serves the file (the default).
	ModeOK = "ok"
	// ModeExpired fails with HTTP 410. The app then sends a media retry request.
	ModeExpired = "expired"
	// ModeError fails with a plain error. The app retries with backoff.
	ModeError = "error"
)

// Fake is the scripted WhatsApp. It makes the clients and keeps the state
// that the control API changes.
type Fake struct {
	log     *slog.Logger
	Fixture *Fixture

	mu        sync.Mutex
	manager   *wa.Manager
	clients   []*client
	modes     map[string]string // direct path -> mode
	downloads []Download
	retries   []Retry
	qrCount   int
	pairN     int
	liveN     int
}

// Download is one call of DownloadToFile.
type Download struct {
	DirectPath string `json:"direct_path"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

// Retry is one media retry receipt that the app sent.
type Retry struct {
	MessageID string `json:"message_id"`
	Chat      string `json:"chat"`
}

// NewFake returns a fake with the default fixture.
func NewFake(log *slog.Logger) *Fake {
	return &Fake{log: log, Fixture: NewFixture(), modes: make(map[string]string)}
}

// Attach gives the fake the manager. The control API needs it to find the
// client of an account.
func (f *Fake) Attach(m *wa.Manager) {
	f.mu.Lock()
	f.manager = m
	f.mu.Unlock()
}

// NewClient is the wa.ClientFactory of the fake.
func (f *Fake) NewClient(dev *store.Device) wa.Client {
	c := &client{FakeClient: watest.NewFakeClient(dev), f: f}
	c.PictureFn = func(types.JID) (*types.ProfilePictureInfo, error) {
		return nil, whatsmeow.ErrProfilePictureNotSet
	}
	c.Groups = f.Fixture.groupInfos()
	f.mu.Lock()
	f.clients = append(f.clients, c)
	f.mu.Unlock()
	return c
}

// mode returns the download mode of a file.
func (f *Fake) mode(directPath string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.modes[directPath]; ok {
		return m
	}
	return ModeOK
}

// SetMode sets the download mode of one file. An empty path sets all files
// (including the ones that are not known yet) back to ModeOK.
func (f *Fake) SetMode(directPath, mode string) error {
	switch mode {
	case ModeOK, ModeExpired, ModeError:
	default:
		return fmt.Errorf("unknown mode %q (use %s, %s or %s)", mode, ModeOK, ModeExpired, ModeError)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if directPath == "" {
		f.modes = make(map[string]string)
		return nil
	}
	if f.Fixture.mediaAt(directPath) == nil {
		return fmt.Errorf("unknown file %q", directPath)
	}
	f.modes[directPath] = mode
	return nil
}

func (f *Fake) logDownload(d Download) {
	f.mu.Lock()
	f.downloads = append(f.downloads, d)
	f.mu.Unlock()
}

// Downloads returns the download attempts so far.
func (f *Fake) Downloads() []Download {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Download(nil), f.downloads...)
}

// Retries returns the media retry receipts so far.
func (f *Fake) Retries() []Retry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Retry(nil), f.retries...)
}

// pending returns the client of a running pairing: it has no JID yet and the
// app asked for its QR channel.
func (f *Fake) pending() *client {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.clients {
		if c.pairable() {
			return c
		}
	}
	return nil
}

// forAccount returns the fake client of an account.
func (f *Fake) forAccount(id int64) (*client, error) {
	f.mu.Lock()
	m := f.manager
	f.mu.Unlock()
	if m == nil {
		return nil, errors.New("the fake is not attached to the manager yet")
	}
	cli, ok := m.Client(id)
	if !ok {
		return nil, fmt.Errorf("account %d has no client (not linked or unlinked)", id)
	}
	c, ok := cli.(*client)
	if !ok {
		return nil, fmt.Errorf("client of account %d is not a fake client", id)
	}
	return c, nil
}

func (f *Fake) nextQR() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.qrCount++
	return fmt.Sprintf("2@e2e-fake-qr-%d,e2e-noise,e2e-identity,e2e-adv", f.qrCount)
}

// client is a fake wa.Client. It builds on the generic fake of watest and adds
// the QR flow, the pair code and scripted media downloads.
type client struct {
	*watest.FakeClient
	f *Fake

	mu          sync.Mutex
	qrRequested bool
	paired      bool
	phone       string
}

var _ wa.Client = (*client)(nil)

func (c *client) pairable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.qrRequested && !c.paired && c.Dev.ID == nil
}

func (c *client) GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	ch, err := c.FakeClient.GetQRChannel(ctx)
	c.mu.Lock()
	c.qrRequested = true
	c.mu.Unlock()
	return ch, err
}

// Connect connects. An unpaired client with a QR channel gets its first QR
// code, like the first answer of WhatsApp.
func (c *client) Connect(ctx context.Context) error {
	if err := c.FakeClient.Connect(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	qr := c.qrRequested && !c.paired
	c.mu.Unlock()
	if qr {
		c.sendQR(whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: c.f.nextQR(), Timeout: 2 * time.Minute})
	}
	return nil
}

func (c *client) sendQR(item whatsmeow.QRChannelItem) {
	select {
	case c.QR <- item:
	default:
	}
}

// PairPhone gives a fixed pair code for a valid number.
func (c *client) PairPhone(_ context.Context, phone string) (string, error) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, phone)
	if len(digits) < 8 {
		return "", fmt.Errorf("%w: too short", wa.ErrInvalidPhone)
	}
	c.mu.Lock()
	c.phone = digits
	c.mu.Unlock()
	return "WABK-2345", nil
}

// DownloadToFile writes the fixture file of the message, or fails as the mode
// of the file says.
func (c *client) DownloadToFile(_ context.Context, msg whatsmeow.DownloadableMessage, file whatsmeow.File) error {
	path := msg.GetDirectPath()
	md := c.f.Fixture.mediaAt(path)
	var err error
	switch {
	case md == nil:
		err = fmt.Errorf("e2e fake: no file for %q: %w", path, whatsmeow.ErrMediaDownloadFailedWith404)
	case c.f.mode(path) == ModeExpired:
		err = whatsmeow.ErrMediaDownloadFailedWith410
	case c.f.mode(path) == ModeError:
		err = errors.New("e2e fake: scripted download error")
	default:
		_, err = file.Write(md.data)
	}
	d := Download{DirectPath: path, OK: err == nil}
	if err != nil {
		d.Error = err.Error()
	}
	c.f.logDownload(d)
	return err
}

// SendMediaRetryReceipt records the receipt. The phone does not answer until
// the control API sends the answer.
func (c *client) SendMediaRetryReceipt(ctx context.Context, info *types.MessageInfo, key []byte) error {
	if err := c.FakeClient.SendMediaRetryReceipt(ctx, info, key); err != nil {
		return err
	}
	c.f.mu.Lock()
	c.f.retries = append(c.f.retries, Retry{MessageID: info.ID, Chat: info.Chat.String()})
	c.f.mu.Unlock()
	return nil
}

// pair makes the client a paired device and sends the events of a successful
// pairing: PairSuccess, the end of the QR channel and Connected.
func (c *client) pair(ctx context.Context, jid, lid types.JID, pushName string) error {
	c.mu.Lock()
	if c.paired || c.Dev.ID != nil {
		c.mu.Unlock()
		return errors.New("client is paired already")
	}
	c.paired = true
	c.mu.Unlock()

	dev := c.Dev
	dev.ID = &jid
	dev.LID = lid
	dev.PushName = pushName
	// The columns of the device table are NOT NULL and have length checks.
	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{1},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	c.SetPushName(pushName)
	if err := dev.Save(ctx); err != nil {
		return fmt.Errorf("save device: %w", err)
	}
	if !c.Emit(&events.PairSuccess{ID: jid, LID: lid, BusinessName: "", Platform: "e2e"}) {
		return errors.New("the app did not accept PairSuccess")
	}
	c.sendQR(whatsmeow.QRChannelSuccess)
	if !c.Emit(&events.Connected{}) {
		return errors.New("the app did not accept Connected")
	}
	return nil
}

// loggedOut mimics WhatsApp: the phone removed the device. whatsmeow deletes
// the device keys before it sends the event.
func (c *client) loggedOut(ctx context.Context) error {
	if c.Dev.ID == nil {
		return errors.New("device is not paired")
	}
	if err := c.Dev.Delete(ctx); err != nil {
		return fmt.Errorf("delete device keys: %w", err)
	}
	c.Emit(&events.LoggedOut{OnConnect: false})
	return nil
}
