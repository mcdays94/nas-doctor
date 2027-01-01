package notifier

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

// TestNotifyWebhook_WorstFirstAndSaysWhatIsMissing: messages have room for 8
// to 10 findings. They used to take the first ones in scan order, so a
// message about 13 critical findings could name only one of them, and nothing
// said that the list was cut.
func TestNotifyWebhook_WorstFirstAndSaysWhatIsMissing(t *testing.T) {
	// 12 info, then 2 warnings, then 3 critical: the worst comes last.
	var findings []internal.Finding
	add := func(n int, sev internal.Severity, name string) {
		for i := 1; i <= n; i++ {
			findings = append(findings, internal.Finding{Severity: sev, Title: fmt.Sprintf("%s-%02d", name, i), Description: "d"})
		}
	}
	add(12, internal.SeverityInfo, "info")
	add(2, internal.SeverityWarning, "warning")
	add(3, internal.SeverityCritical, "critical")

	for _, tc := range []struct{ typ, lastShown, firstCut, more string }{
		{"discord", "info-05", "info-06", "…and 7 more (7 info)"},
		{"gotify", "info-05", "info-06", "…and 7 more (7 info)"},
		{"ntfy", "info-05", "info-06", "…and 7 more (7 info)"},
		{"slack", "info-03", "info-04", "…and 9 more (9 info)"},
	} {
		body := sentBody(t, tc.typ, findings)
		order := []string{"critical-01", "critical-02", "critical-03", "warning-01", "warning-02", "info-01", tc.lastShown, tc.more, seeAll}
		at := -1
		for _, want := range order {
			next := strings.Index(body, want)
			if next <= at {
				t.Errorf("%s: %q is missing or out of order in:\n%s", tc.typ, want, body)
				break
			}
			at = next
		}
		if strings.Contains(body, tc.firstCut) {
			t.Errorf("%s: shows more findings than it has room for (%s)", tc.typ, tc.firstCut)
		}
	}

	// A generic webhook gets every finding, worst first, and no extra line.
	var payload genericPayload
	if err := json.Unmarshal([]byte(sentBody(t, "generic", findings)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Findings) != len(findings) || payload.Findings[0].Title != "critical-01" || payload.Findings[16].Title != "info-12" {
		t.Errorf("generic: got %d findings, first %q, last %q", len(payload.Findings), payload.Findings[0].Title, payload.Findings[len(payload.Findings)-1].Title)
	}

	if findings[0].Title != "info-01" {
		t.Errorf("the caller's findings were reordered; first is now %q", findings[0].Title)
	}
}

func TestNotifyWebhook_NoExtraLineWhenEverythingFits(t *testing.T) {
	for _, typ := range []string{"discord", "slack", "gotify", "ntfy"} {
		if body := sentBody(t, typ, testFindings()); strings.Contains(body, "more") || strings.Contains(body, seeAll) {
			t.Errorf("%s: says something was left out:\n%s", typ, body)
		}
	}
}

func TestFirstFindings_CountsWhatIsLeft(t *testing.T) {
	mixed := []internal.Finding{
		{Severity: internal.SeverityCritical}, {Severity: internal.SeverityCritical},
		{Severity: internal.SeverityWarning}, {Severity: internal.SeverityInfo}, {Severity: "made-up"},
	}
	for limit, want := range map[int]string{
		1: "…and 4 more (1 critical, 1 warning, 1 info)",
		4: "…and 1 more",
		5: "",
		6: "",
	} {
		shown, more := firstFindings(mixed, limit)
		if more != want || len(shown) != min(limit, len(mixed)) {
			t.Errorf("limit %d: shown %d, %q; want %q", limit, len(shown), more, want)
		}
	}
}

// sentBody delivers findings to a local server and returns what arrived.
func sentBody(t *testing.T, typ string, findings []internal.Finding) string {
	t.Helper()
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()
	if err := New(nil, quietLogger()).NotifyWebhook(internal.WebhookConfig{Name: "w", Type: typ, URL: srv.URL, Enabled: true}, findings, "tower"); err != nil {
		t.Fatalf("%s: %v", typ, err)
	}
	if body == "" {
		t.Fatalf("%s: nothing arrived", typ)
	}
	return body
}
