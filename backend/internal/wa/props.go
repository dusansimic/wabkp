// Package wa is the only place that talks to whatsmeow. It owns the device
// store, one client per linked account, the pairing flow and the event router.
// Other packages use the Client interface and the Router.
package wa

import (
	"sync"

	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/store"
)

var configureOnce sync.Once

// ConfigureDevice sets the whatsmeow package globals that describe this
// companion device to WhatsApp. They must be set before the first client
// pairs or connects. Only the first call has an effect, because the globals
// are shared by all clients.
func ConfigureDevice(deviceName string) {
	configureOnce.Do(func() { configureDeviceProps(deviceName) })
}

func configureDeviceProps(deviceName string) {
	// The name is shown in "Linked devices" on the phone.
	store.SetOSInfo(deviceName, [3]uint32{1, 0, 0})
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()
	// Ask the phone for the full history, not only the recent part.
	store.DeviceProps.RequireFullSync = new(true)

	cfg := store.DeviceProps.HistorySyncConfig
	if cfg == nil {
		cfg = &waCompanionReg.DeviceProps_HistorySyncConfig{}
		store.DeviceProps.HistorySyncConfig = cfg
	}
	// High limits, so the phone does not cut the history.
	cfg.StorageQuotaMb = new(uint32(102400))
	cfg.FullSyncSizeMbLimit = new(uint32(102400))
	cfg.FullSyncDaysLimit = new(uint32(36500))
	cfg.InlineInitialPayloadInE2EeMsg = new(true)
	cfg.SupportGroupHistory = new(true)
	cfg.OnDemandReady = new(true)
}
