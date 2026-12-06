package wa

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/store"
)

func TestConfigureDeviceProps(t *testing.T) {
	configureDeviceProps("wabkp-test")

	p := store.DeviceProps
	if p.GetOs() != "wabkp-test" {
		t.Errorf("os = %q", p.GetOs())
	}
	if p.GetPlatformType() != waCompanionReg.DeviceProps_DESKTOP {
		t.Errorf("platform = %v", p.GetPlatformType())
	}
	if !p.GetRequireFullSync() {
		t.Error("RequireFullSync is false")
	}
	c := p.GetHistorySyncConfig()
	if c.GetStorageQuotaMb() != 102400 || c.GetFullSyncSizeMbLimit() != 102400 || c.GetFullSyncDaysLimit() != 36500 {
		t.Errorf("limits: %v", c)
	}
	if !c.GetInlineInitialPayloadInE2EeMsg() || !c.GetSupportGroupHistory() || !c.GetOnDemandReady() {
		t.Errorf("flags: %v", c)
	}
}
