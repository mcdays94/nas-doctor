package analyzer

import (
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

func TestAnalyzeUPS_LowBattery(t *testing.T) {
	titles := func(ups internal.UPSInfo) string {
		var out []string
		for _, f := range analyzeUPS(&ups) {
			out = append(out, string(f.Severity)+": "+f.Title)
		}
		return strings.Join(out, "; ")
	}
	for _, tc := range []struct {
		name string
		ups  internal.UPSInfo
		want string
	}{
		{"power cut, battery running out",
			internal.UPSInfo{Status: "ONBATT LOWBATT", StatusHuman: "On Battery, Low Battery", OnBattery: true, LowBattery: true, BatteryPct: 8},
			"critical: UPS On Battery — On Battery, Low Battery; critical: UPS Low Battery (8%)"},
		{"mains are back, still recharging",
			internal.UPSInfo{Status: "ONLINE LOWBATT", LowBattery: true, BatteryPct: 8},
			"warning: UPS Battery Not Fully Charged (8%)"},
		{"low on mains without an explanation",
			internal.UPSInfo{Status: "OL LB", LowBattery: true, BatteryPct: 100},
			"critical: UPS Low Battery (100%)"},
		{"worn battery, apcupsd",
			internal.UPSInfo{Status: "ONLINE REPLACEBATT", BatteryPct: 100},
			"warning: UPS Battery Replacement Needed"},
		{"worn battery, NUT",
			internal.UPSInfo{Status: "OL RB", BatteryPct: 100},
			"warning: UPS Battery Replacement Needed"},
		{"all well", internal.UPSInfo{Status: "ONLINE", BatteryPct: 100}, ""},
	} {
		if got := titles(tc.ups); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}
