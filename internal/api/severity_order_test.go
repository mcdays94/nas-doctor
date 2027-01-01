package api

import (
	"regexp"
	"testing"
)

// TestSeverityRanks_StartAboveZero: the pages sort by
// `rank[severity] || 9`, where a rank of 0 counts as missing. Critical had
// rank 0, so critical findings were listed last on the dashboard, on Fleet
// and in the capacity forecast.
func TestSeverityRanks_StartAboveZero(t *testing.T) {
	zeroRank := regexp.MustCompile(`critical["']?\s*:\s*0\s*,\s*["']?warning["']?\s*:\s*1\b`)
	for name, src := range map[string]string{
		"charts.js":    ChartJS,
		"dashboard.js": DashboardJS,
		"fleet":        fleetPageHTML,
		"stats":        statsPageHTML,
		"alerts":       alertsPageHTML,
		"disk detail":  DiskDetailPage,
	} {
		if m := zeroRank.FindString(src); m != "" {
			t.Errorf("%s ranks critical 0 (%q); start at 1 so that \"|| 9\" does not take it for missing", name, m)
		}
	}
}

func TestSortFindings_CriticalFirst(t *testing.T) {
	runSpeedLiveScenario(t, true, `
  function order(key) {
    var list = ["info", "critical", "made-up", "ok", "warning", "critical"].map(function(s) { return { severity: s }; });
    return NasSort.sortFindings(list, key).map(function(f) { return f.severity; }).join(" ");
  }
  check(order("severity") === "critical critical warning info ok made-up", "worst first, got: " + order("severity"));
  check(order("severity-rev") === "made-up ok info warning critical critical", "reversed, got: " + order("severity-rev"));
`)
}
