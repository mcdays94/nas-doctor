package notifier

import (
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

// A drive that was not read keeps its counters. How warm it is now is not
// known, and a drive that stopped answering is not healthy.
func TestPrometheus_UnreadDrives(t *testing.T) {
	m := NewMetrics()
	drive := func(device, state string) internal.SMARTInfo {
		return internal.SMARTInfo{Device: device, Model: "WD80", Serial: "S", HealthPassed: true, Temperature: 41, Reallocated: 7,
			Unread: &internal.UnreadDrive{State: state}}
	}
	awake := drive("/dev/sda", "")
	awake.Unread = nil
	m.Update(&internal.Snapshot{SMART: []internal.SMARTInfo{
		awake, drive("/dev/sdb", internal.DriveAsleep), drive("/dev/sdc", internal.DriveNoAnswer),
	}})

	body := scrapeMetrics(t, m)
	for device, want := range map[string]struct {
		healthy string
		temp    bool
	}{"/dev/sda": {"1", true}, "/dev/sdb": {"1", false}, "/dev/sdc": {"0", false}} {
		labels := `{device="` + device + `",model="WD80",serial="S"}`
		if !strings.Contains(body, "nasdoctor_smart_healthy"+labels+" "+want.healthy) {
			t.Errorf("%s: healthy is not %s", device, want.healthy)
		}
		if got := strings.Contains(body, "nasdoctor_smart_temperature_celsius"+labels); got != want.temp {
			t.Errorf("%s: has a temperature: %v, want %v", device, got, want.temp)
		}
		if !strings.Contains(body, "nasdoctor_smart_reallocated_sectors"+labels+" 7") {
			t.Errorf("%s: lost its counters", device)
		}
	}
}
