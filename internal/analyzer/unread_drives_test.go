package analyzer

import (
	"strings"
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
)

var (
	missedOn = time.Date(2027, 1, 2, 9, 30, 0, 0, time.Local)
	unread   = func(state string) internal.SMARTInfo {
		return internal.SMARTInfo{
			Device: "/dev/sdc", Model: "WD80", Serial: "S3", SizeGB: 8000, HealthPassed: true, Temperature: 61, PowerOnHours: 20000,
			ReadAt: missedOn.Add(-30 * time.Minute),
			Unread: &internal.UnreadDrive{State: state, Reason: "Input/output error", Since: missedOn},
		}
	}
)

func finding(findings []internal.Finding, title string) *internal.Finding {
	for i, f := range findings {
		if strings.HasPrefix(f.Title, title) {
			return &findings[i]
		}
	}
	return nil
}

func TestAnalyze_SilentDrive(t *testing.T) {
	usb := unread(internal.DriveNoAnswer)
	usb.USB = true
	usbInArray := usb
	usbInArray.ArraySlot = "disk3"
	for name, tc := range map[string]struct {
		drive  internal.SMARTInfo
		want   internal.Severity
		action string
	}{
		"no answer":           {unread(internal.DriveNoAnswer), internal.SeverityCritical, "data and power cables"},
		"gone":                {unread(internal.DriveMissing), internal.SeverityCritical, "dismiss this finding"},
		"USB":                 {usb, internal.SeverityWarning, "plug it in again"},
		"USB and in an array": {usbInArray, internal.SeverityCritical, "plug it in again"},
	} {
		f := finding(Analyze(&internal.Snapshot{SMART: []internal.SMARTInfo{tc.drive}}), "Drive Stopped Answering")
		if f == nil {
			t.Errorf("%s: no finding", name)
			continue
		}
		if f.Title != "Drive Stopped Answering on 2 Jan 2027: /dev/sdc (WD80)" || f.Severity != tc.want {
			t.Errorf("%s: %s %q", name, f.Severity, f.Title)
		}
		if !strings.Contains(f.Action, tc.action) {
			t.Errorf("%s: action %q", name, f.Action)
		}
		evidence := strings.Join(f.Evidence, ", ")
		if !strings.Contains(evidence, "Input/output error") || !strings.Contains(evidence, "Last reading: 2 Jan 2027, 09:00") {
			t.Errorf("%s: evidence %q", name, evidence)
		}
	}
}

// A sleeping drive is no problem of its own, and nobody knows how warm it is.
func TestAnalyze_SleepingDriveIsNotHot(t *testing.T) {
	awake := unread("")
	awake.Unread = nil
	if finding(Analyze(&internal.Snapshot{SMART: []internal.SMARTInfo{awake}}), "Drive Temperature") == nil &&
		len(analyzeThermal([]internal.SMARTInfo{awake})) == 0 {
		t.Fatal("61°C is no longer a problem, so this test proves nothing")
	}
	for _, f := range Analyze(&internal.Snapshot{SMART: []internal.SMARTInfo{unread(internal.DriveAsleep)}}) {
		if f.Category == internal.CategoryThermal || strings.HasPrefix(f.Title, "Drive Stopped") {
			t.Errorf("unexpected finding %q", f.Title)
		}
	}
}

func TestAnalyze_NoAccessIsOneFinding(t *testing.T) {
	snap := &internal.Snapshot{SMARTNoAccess: []internal.UnreadDevice{{Device: "/dev/nvme0n1", Reason: "Permission denied"}}}
	if f := finding(Analyze(snap), "No Access to /dev/nvme0n1"); f == nil || f.Severity != internal.SeverityWarning {
		t.Errorf("one drive: %+v", f)
	}
	snap.SMARTNoAccess = append(snap.SMARTNoAccess, internal.UnreadDevice{Device: "/dev/nvme1n1", Reason: "Operation not permitted"})
	f := finding(Analyze(snap), "No Access to 2 Drives")
	if f == nil {
		t.Fatal("two drives: no finding")
	}
	if got := strings.Join(f.Evidence, ", "); got != "/dev/nvme0n1: Permission denied, /dev/nvme1n1: Operation not permitted" {
		t.Errorf("evidence %q", got)
	}
}

func TestReplacementPlan_SilentDriveComesFirst(t *testing.T) {
	healthy := unread(internal.DriveAsleep)
	healthy.Device, healthy.Temperature = "/dev/sda", 35
	usb := unread(internal.DriveNoAnswer)
	usb.Device, usb.USB = "/dev/sdx", true

	plan := BuildReplacementPlan([]internal.SMARTInfo{healthy, usb, unread(internal.DriveMissing)}, 0)
	if d := plan.Drives[0]; d.Device != "/dev/sdc" || d.Urgency != UrgencyReplaceNow || d.HealthScore != 0 || !d.Silent ||
		!strings.Contains(d.UrgencyLabel, "cables") || d.RiskFactors[0] != "Stopped answering on 2 Jan 2027" {
		t.Errorf("first: %+v", d)
	}
	if d := plan.Drives[1]; d.Device != "/dev/sdx" || d.Urgency != UrgencyMonitor {
		t.Errorf("a USB drive may only have lost its connection: %+v", d)
	}
	if d := plan.Drives[2]; d.Urgency != UrgencyHealthy || d.Silent {
		t.Errorf("a sleeping drive keeps its verdict: %+v", d)
	}
}
