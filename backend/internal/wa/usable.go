package wa

import (
	"fmt"
	"time"
)

// Usable tells if workers may use the account for WhatsApp requests (media
// downloads, history requests, profile pictures) at the given time. If not,
// the second result says why. Banned, unlinked and disconnected accounts are
// not usable. Workers wait and try again later.
func (a Account) Usable(now time.Time) (bool, string) {
	switch a.Status {
	case StatusConnected:
		if a.BannedUntil != nil && a.BannedUntil.After(now) {
			return false, fmt.Sprintf("account is banned until %s", a.BannedUntil.Format(time.RFC3339))
		}
		return true, ""
	case StatusBanned:
		if a.BannedUntil != nil && !a.BannedUntil.After(now) {
			// The ban time is over. The status changes with the next connect event.
			return false, "waiting for the connection after a ban"
		}
		return false, "account is banned"
	case StatusUnlinked:
		return false, "account is unlinked"
	default:
		return false, "account is not connected"
	}
}
