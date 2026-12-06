package wa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Client is the part of a whatsmeow client that wabkp uses. Later phases
// (ingest, media, history) depend on this interface, so tests can use a fake.
type Client interface {
	// JID is the device JID. It is empty before pairing.
	JID() types.JID
	// PushName is the display name of the account owner.
	PushName() string
	// Connect opens the connection. ctx must live as long as the connection
	// should live, not only as long as the call.
	Connect(ctx context.Context) error
	Disconnect()
	// Logout removes this device from the phone and deletes the device keys.
	Logout(ctx context.Context) error
	IsConnected() bool
	IsLoggedIn() bool
	// AddEventHandler registers a handler for all events. If the handler
	// returns false, WhatsApp is not told that the event was handled and sends
	// it again later (at-least-once delivery).
	AddEventHandler(handler func(evt any) bool) uint32
	RemoveEventHandler(id uint32)

	// GetQRChannel must be called before Connect on an unpaired client.
	GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error)
	// PairPhone returns a pair code for the phone number. Call it after the
	// first QR code arrived.
	PairPhone(ctx context.Context, phone string) (string, error)

	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
	DownloadToFile(ctx context.Context, msg whatsmeow.DownloadableMessage, file whatsmeow.File) error
	SendMediaRetryReceipt(ctx context.Context, info *types.MessageInfo, mediaKey []byte) error
	// BuildHistorySyncRequest builds the request for older messages. Send it
	// with SendPeerMessage. The answer is an events.HistorySync (ON_DEMAND).
	BuildHistorySyncRequest(oldest *types.MessageInfo, count int) *waE2E.Message
	SendPeerMessage(ctx context.Context, msg *waE2E.Message) (whatsmeow.SendResponse, error)
	GetJoinedGroups(ctx context.Context) ([]*types.GroupInfo, error)
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	GetProfilePictureInfo(ctx context.Context, jid types.JID, params *whatsmeow.GetProfilePictureParams) (*types.ProfilePictureInfo, error)
	ParseWebMessage(chat types.JID, msg *waWeb.WebMessageInfo) (*events.Message, error)
	// Store gives access to the device store: Contacts, LIDs, ChatSettings.
	Store() *store.Device
}

// ClientFactory creates a client for a device.
type ClientFactory func(dev *store.Device) Client

// NewWhatsmeowClientFactory returns the factory for real clients. Whatsmeow
// logs go to log.
func NewWhatsmeowClientFactory(log *slog.Logger) ClientFactory {
	return func(dev *store.Device) Client {
		cli := whatsmeow.NewClient(dev, NewLogger(log, "wa/Client"))
		// Event handlers return an error when the database fails. Then the
		// message is not acknowledged and WhatsApp sends it again.
		cli.SynchronousAck = true
		cli.EnableAutoReconnect = true
		// If the network is down at start, retry in the background.
		cli.InitialAutoReconnect = true
		return &whatsmeowClient{cli: cli}
	}
}

// whatsmeowClient implements Client with a real whatsmeow client.
type whatsmeowClient struct {
	cli *whatsmeow.Client
}

var _ Client = (*whatsmeowClient)(nil)

func (c *whatsmeowClient) JID() types.JID { return c.cli.Store.GetJID() }

func (c *whatsmeowClient) PushName() string { return c.cli.Store.PushName }

func (c *whatsmeowClient) Connect(ctx context.Context) error {
	err := c.cli.ConnectContext(ctx)
	if errors.Is(err, whatsmeow.ErrAlreadyConnected) {
		return ErrAlreadyConnected
	}
	return err
}

func (c *whatsmeowClient) Disconnect() { c.cli.Disconnect() }

func (c *whatsmeowClient) Logout(ctx context.Context) error { return c.cli.Logout(ctx) }

func (c *whatsmeowClient) IsConnected() bool { return c.cli.IsConnected() }

func (c *whatsmeowClient) IsLoggedIn() bool { return c.cli.IsLoggedIn() }

func (c *whatsmeowClient) AddEventHandler(handler func(evt any) bool) uint32 {
	return c.cli.AddEventHandlerWithSuccessStatus(handler)
}

func (c *whatsmeowClient) RemoveEventHandler(id uint32) { c.cli.RemoveEventHandler(id) }

func (c *whatsmeowClient) GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	return c.cli.GetQRChannel(ctx)
}

func (c *whatsmeowClient) PairPhone(ctx context.Context, phone string) (string, error) {
	code, err := c.cli.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if errors.Is(err, whatsmeow.ErrPhoneNumberTooShort) || errors.Is(err, whatsmeow.ErrPhoneNumberIsNotInternational) {
		return "", fmt.Errorf("%w: %w", ErrInvalidPhone, err)
	}
	return code, err
}

func (c *whatsmeowClient) Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	return c.cli.Download(ctx, msg)
}

func (c *whatsmeowClient) DownloadToFile(ctx context.Context, msg whatsmeow.DownloadableMessage, file whatsmeow.File) error {
	return c.cli.DownloadToFile(ctx, msg, file)
}

func (c *whatsmeowClient) SendMediaRetryReceipt(ctx context.Context, info *types.MessageInfo, mediaKey []byte) error {
	return c.cli.SendMediaRetryReceipt(ctx, info, mediaKey)
}

func (c *whatsmeowClient) BuildHistorySyncRequest(oldest *types.MessageInfo, count int) *waE2E.Message {
	return c.cli.BuildHistorySyncRequest(oldest, count)
}

func (c *whatsmeowClient) SendPeerMessage(ctx context.Context, msg *waE2E.Message) (whatsmeow.SendResponse, error) {
	return c.cli.SendPeerMessage(ctx, msg)
}

func (c *whatsmeowClient) GetJoinedGroups(ctx context.Context) ([]*types.GroupInfo, error) {
	return c.cli.GetJoinedGroups(ctx)
}

func (c *whatsmeowClient) GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error) {
	return c.cli.GetGroupInfo(ctx, jid)
}

func (c *whatsmeowClient) GetProfilePictureInfo(ctx context.Context, jid types.JID, params *whatsmeow.GetProfilePictureParams) (*types.ProfilePictureInfo, error) {
	return c.cli.GetProfilePictureInfo(ctx, jid, params)
}

func (c *whatsmeowClient) ParseWebMessage(chat types.JID, msg *waWeb.WebMessageInfo) (*events.Message, error) {
	return c.cli.ParseWebMessage(chat, msg)
}

func (c *whatsmeowClient) Store() *store.Device { return c.cli.Store }
