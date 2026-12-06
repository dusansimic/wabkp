package wa

import (
	"fmt"
	"time"

	"go.mau.fi/whatsmeow/types/events"
)

// StatusForEvent maps a connection event to a status change. The second
// result is false when the event does not change the status.
//
// PairSuccess is not handled here. The manager creates the account for it.
func StatusForEvent(evt any, now time.Time) (StatusUpdate, bool) {
	switch e := evt.(type) {
	case *events.Connected:
		return StatusUpdate{Status: StatusConnected}, true
	case *events.KeepAliveRestored:
		return StatusUpdate{Status: StatusConnected}, true
	case *events.Disconnected:
		return StatusUpdate{Status: StatusDisconnected, Detail: "connection lost, reconnecting"}, true
	case *events.KeepAliveTimeout:
		return StatusUpdate{
			Status: StatusDisconnected,
			Detail: fmt.Sprintf("keep-alive timed out (%d failures)", e.ErrorCount),
		}, true
	case *events.LoggedOut:
		detail := "removed from the phone"
		if e.OnConnect {
			detail = e.Reason.String()
		}
		return StatusUpdate{Status: StatusUnlinked, Detail: detail}, true
	case *events.TemporaryBan:
		u := StatusUpdate{Status: StatusBanned, Detail: e.String()}
		if e.Expire > 0 {
			until := now.Add(e.Expire)
			u.BannedUntil = &until
		}
		return u, true
	case *events.StreamReplaced:
		return StatusUpdate{
			Status: StatusDisconnected,
			Detail: "stream replaced: another client uses the same device keys",
		}, true
	case *events.ClientOutdated:
		return StatusUpdate{Status: StatusDisconnected, Detail: DetailClientOutdated}, true
	case *events.ConnectFailure:
		detail := e.Reason.String()
		if e.Message != "" {
			detail += ": " + e.Message
		}
		return StatusUpdate{Status: StatusDisconnected, Detail: detail}, true
	}
	return StatusUpdate{}, false
}
