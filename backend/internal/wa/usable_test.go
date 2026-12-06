package wa

import (
	"testing"
	"time"
)

func TestAccountUsable(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	cases := []struct {
		name string
		acct Account
		ok   bool
	}{
		{"connected", Account{Status: StatusConnected}, true},
		{"connected with old ban", Account{Status: StatusConnected, BannedUntil: &past}, true},
		{"connected with ban", Account{Status: StatusConnected, BannedUntil: &future}, false},
		{"banned", Account{Status: StatusBanned, BannedUntil: &future}, false},
		{"banned, ban over, not reconnected", Account{Status: StatusBanned, BannedUntil: &past}, false},
		{"unlinked", Account{Status: StatusUnlinked}, false},
		{"disconnected", Account{Status: StatusDisconnected}, false},
		{"pairing", Account{Status: StatusPairing}, false},
	}
	for _, c := range cases {
		ok, why := c.acct.Usable(now)
		if ok != c.ok || (!ok && why == "") {
			t.Errorf("%s: ok=%v why=%q", c.name, ok, why)
		}
	}
}
