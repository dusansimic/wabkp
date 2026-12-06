package wa

import (
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types/events"
)

func TestStatusForEvent(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	banEnd := now.Add(2 * time.Hour)

	tests := []struct {
		name       string
		evt        any
		wantOK     bool
		wantStatus Status
		wantDetail string // substring, "" = any
		wantUntil  *time.Time
	}{
		{"connected", &events.Connected{}, true, StatusConnected, "", nil},
		{"keepalive restored", &events.KeepAliveRestored{}, true, StatusConnected, "", nil},
		{"disconnected", &events.Disconnected{}, true, StatusDisconnected, "reconnecting", nil},
		{"keepalive timeout", &events.KeepAliveTimeout{ErrorCount: 3}, true, StatusDisconnected, "3 failures", nil},
		{"logged out from stream", &events.LoggedOut{}, true, StatusUnlinked, "removed from the phone", nil},
		{"logged out on connect", &events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureLoggedOut}, true, StatusUnlinked, "401", nil},
		{"temporary ban", &events.TemporaryBan{Code: events.TempBanBlockedByUsers, Expire: 2 * time.Hour}, true, StatusBanned, "102", &banEnd},
		{"temporary ban without time", &events.TemporaryBan{Code: events.TempBanBlockedByUsers}, true, StatusBanned, "102", nil},
		{"stream replaced", &events.StreamReplaced{}, true, StatusDisconnected, "stream replaced", nil},
		{"client outdated", &events.ClientOutdated{}, true, StatusDisconnected, DetailClientOutdated, nil},
		{"connect failure", &events.ConnectFailure{Reason: events.ConnectFailureGeneric, Message: "boom"}, true, StatusDisconnected, "boom", nil},
		{"pair success is not mapped", &events.PairSuccess{}, false, "", "", nil},
		{"message is not mapped", &events.Message{}, false, "", "", nil},
		{"nil", nil, false, "", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := StatusForEvent(tt.evt, now)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if got.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tt.wantStatus)
			}
			if tt.wantDetail != "" && !strings.Contains(got.Detail, tt.wantDetail) {
				t.Errorf("detail = %q, want it to contain %q", got.Detail, tt.wantDetail)
			}
			switch {
			case tt.wantUntil == nil && got.BannedUntil != nil:
				t.Errorf("banned until = %v, want nil", got.BannedUntil)
			case tt.wantUntil != nil && (got.BannedUntil == nil || !got.BannedUntil.Equal(*tt.wantUntil)):
				t.Errorf("banned until = %v, want %v", got.BannedUntil, tt.wantUntil)
			}
		})
	}
}
