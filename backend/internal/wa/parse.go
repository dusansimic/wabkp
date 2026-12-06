package wa

import (
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// WebMessageParser turns the messages of a history sync into message events.
// Every Client is one. The result is the same as for a live message.
type WebMessageParser interface {
	ParseWebMessage(chat types.JID, msg *waWeb.WebMessageInfo) (*events.Message, error)
}

// NewOfflineParser returns a parser that needs no connection and no device
// keys. It only knows the JID and LID of the account owner, which it needs for
// messages sent by the owner. Use it for accounts that have no client (unlinked).
func NewOfflineParser(jid, lid types.JID) WebMessageParser {
	dev := &store.Device{LID: lid}
	if !jid.IsEmpty() {
		dev.ID = &jid
	}
	return whatsmeow.NewClient(dev, nil)
}
