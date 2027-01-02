package scheduler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/collector"
	"github.com/mcdays94/nas-doctor/internal/notifier"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// alertLab runs scans half an hour apart, the default, against a webhook that
// records what it was told.
type alertLab struct {
	t     *testing.T
	s     *Scheduler
	notif *notifier.Notifier
	now   time.Time
	sent  [][]string // titles per message
	fail  bool       // the webhook answers 503
}

func newAlertLab(t *testing.T, cfg AlertingConfig) *alertLab {
	t.Helper()
	lab := &alertLab{t: t, now: time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if lab.fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var msg struct {
			Findings []internal.Finding `json:"findings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Errorf("unreadable message: %v", err)
		}
		var titles []string
		for _, f := range msg.Findings {
			titles = append(titles, f.Title)
		}
		lab.sent = append(lab.sent, titles)
	}))
	t.Cleanup(srv.Close)
	lab.notif = notifier.New([]internal.WebhookConfig{{Name: "Phone", Type: "generic", URL: srv.URL, Enabled: true}}, silentTestLogger())
	lab.s = New(collector.New(internal.HostPaths{}, silentTestLogger()), storage.NewFakeStore(), lab.notif, nil, silentTestLogger(), 30*time.Minute)
	lab.s.alerting = cfg
	return lab
}

// scan runs one scan, moves the clock on by half an hour, and returns the
// titles that were sent, or "" when nothing was.
func (l *alertLab) scan(findings ...internal.Finding) string {
	return l.scanSnapshot(&internal.Snapshot{Findings: findings})
}

func (l *alertLab) scanSnapshot(snap *internal.Snapshot) string {
	l.t.Helper()
	before := len(l.sent)
	l.s.dispatchNotifications(l.notif, snap, "tower", l.now)
	l.now = l.now.Add(30 * time.Minute)
	if len(l.sent) == before {
		return ""
	}
	if len(l.sent) > before+1 {
		l.t.Errorf("one scan sent %d messages", len(l.sent)-before)
	}
	return strings.Join(l.sent[before], ", ")
}

func (l *alertLab) want(got, want string) {
	l.t.Helper()
	if got != want {
		l.t.Errorf("sent %q, want %q", got, want)
	}
}

func hotDrive(temp int) internal.Finding {
	return internal.Finding{Severity: internal.SeverityWarning, Category: internal.CategoryThermal,
		Title: fmt.Sprintf("Drive Temperature: /dev/sdb at %d°C", temp), RelatedDisk: "disk1"}
}

var (
	badDrive = internal.Finding{Severity: internal.SeverityCritical, Category: internal.CategorySMART,
		Title: "Pending Sectors on /dev/sdc (WD80)", RelatedDisk: "disk2"}
	fullDisk = internal.Finding{Severity: internal.SeverityWarning, Category: internal.CategoryDisk,
		Title: "Low Disk Space: /mnt/disk3 (91%)"}
)

// TestAlerts_UnchangedProblemOncePerDay: with the default settings an
// unchanged problem used to be sent at every scan, 48 times a day.
func TestAlerts_UnchangedProblemOncePerDay(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{})
	start := lab.now
	var at []int
	for i := 0; i < 3*48; i++ {
		// Scans start up to 10 seconds early or late.
		lab.now = start.Add(time.Duration(i)*30*time.Minute + time.Duration(10-5*(i%5))*time.Second)
		if lab.scan(hotDrive(46+i%3), fullDisk) != "" {
			at = append(at, i)
		}
	}
	if fmt.Sprint(at) != "[0 48 96]" {
		t.Errorf("sent at scans %v, want [0 48 96]: the same time on each of three days", at)
	}
}

// Problems that start at different times still make one reminder a day.
func TestAlerts_OneReminderForEverythingOpen(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{})
	lab.want(lab.scan(hotDrive(46)), "Drive Temperature: /dev/sdb at 46°C")
	lab.scan(hotDrive(46))
	lab.want(lab.scan(hotDrive(46), badDrive), badDrive.Title) // news goes out alone
	for i := 3; i < 48; i++ {
		lab.want(lab.scan(hotDrive(47), badDrive), "")
	}
	lab.want(lab.scan(hotDrive(47), badDrive), badDrive.Title+", Drive Temperature: /dev/sdb at 47°C")
	for i := 49; i < 96; i++ {
		lab.want(lab.scan(hotDrive(47), badDrive), "")
	}
	if len(lab.sent) != 3 {
		t.Errorf("%d messages in two days, want 3", len(lab.sent))
	}
}

func TestAlerts_WorseIsNews(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{})
	lab.scan(hotDrive(46))
	worse := hotDrive(56)
	worse.Severity = internal.SeverityCritical
	lab.want(lab.scan(worse), worse.Title)
	lab.want(lab.scan(worse), "")
}

func TestAlerts_ClearedAndBack(t *testing.T) {
	// The cooldown is the gap between two messages about the same problem.
	lab := newAlertLab(t, AlertingConfig{DefaultCooldownSec: 2 * 3600})
	lab.want(lab.scan(badDrive), badDrive.Title) // 08:00
	lab.want(lab.scan(), "")                     // 08:30, cleared
	lab.want(lab.scan(badDrive), "")             // 09:00, back too soon
	lab.want(lab.scan(badDrive), "")             // 09:30
	lab.want(lab.scan(badDrive), badDrive.Title) // 10:00, two hours on
	lab.want(lab.scan(badDrive), "")             // 10:30, unchanged

	log, err := lab.s.store.GetNotificationLog(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 {
		t.Errorf("%d \"held back\" entries in the log, want 2 (09:00 and 09:30)", len(log))
	}
}

// A problem that clears and returns during quiet hours is news when they end.
func TestAlerts_ClearedAndBackDuringQuietHours(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{QuietHours: QuietHours{Enabled: true, StartHHMM: "08:15", EndHHMM: "09:45", Timezone: "UTC"}})
	lab.want(lab.scan(badDrive), badDrive.Title) // 08:00
	lab.want(lab.scan(), "")                     // 08:30, quiet, cleared
	lab.want(lab.scan(badDrive), "")             // 09:00, quiet, back
	lab.want(lab.scan(badDrive), "")             // 09:30, quiet
	lab.want(lab.scan(badDrive), badDrive.Title) // 10:00
}

// Nobody knows how warm a sleeping drive is, so its heat is missing from the
// scan. That does not make it news when the drive wakes up as warm as before.
func TestAlerts_SleepingDriveIsNotCool(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{})
	slowParity := internal.Finding{Severity: internal.SeverityWarning, Category: internal.CategorySystem,
		Title: "Correlation: High Temperatures May Be Affecting Parity Speed"}
	lab.scan(hotDrive(51), slowParity, badDrive, fullDisk)
	asleep := &internal.Snapshot{SMARTStandbyDevices: []string{"/dev/sdb"}}
	lab.want(lab.scanSnapshot(asleep), "")
	// All else stays in the scan while drives sleep. These two did clear, so
	// they are news again.
	lab.want(lab.scan(hotDrive(52), slowParity, badDrive, fullDisk), badDrive.Title+", "+fullDisk.Title)
}

func TestAlerts_FailedMessageIsTriedAgain(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{})
	lab.fail = true
	lab.want(lab.scan(badDrive), "")
	lab.fail = false
	lab.want(lab.scan(badDrive), badDrive.Title)
	lab.want(lab.scan(badDrive), "")
}

func TestAlerts_RulesFollowTheSameLimits(t *testing.T) {
	pending := internal.NotificationRule{Enabled: true, Webhook: "phone", Category: "smart", Condition: "pending_above", Value: "0", CooldownSec: 900}
	realloc := pending
	realloc.Condition = "reallocated_above"
	withID := pending
	withID.ID = "rule-1"

	sick := &internal.Snapshot{SMART: []internal.SMARTInfo{{Device: "/dev/sdc", Serial: "S1", HealthPassed: true, Pending: 3, Reallocated: 8}}}
	healthy := &internal.Snapshot{SMART: []internal.SMARTInfo{{Device: "/dev/sdc", Serial: "S1", HealthPassed: true}}}

	lab := newAlertLab(t, AlertingConfig{Rules: []internal.NotificationRule{withID}})
	lab.want(lab.scanSnapshot(sick), "Pending sectors: /dev/sdc")
	for i := 1; i < 48; i++ {
		lab.want(lab.scanSnapshot(sick), "")
	}
	lab.want(lab.scanSnapshot(sick), "Pending sectors: /dev/sdc")
	lab.want(lab.scanSnapshot(healthy), "")
	lab.want(lab.scanSnapshot(sick), "Pending sectors: /dev/sdc")

	// Rules without an ID must not clear each other's problems.
	lab = newAlertLab(t, AlertingConfig{Rules: []internal.NotificationRule{pending, realloc}})
	lab.s.dispatchNotifications(lab.notif, sick, "tower", lab.now)
	if len(lab.sent) != 2 {
		t.Fatalf("%d messages from two rules, want 2", len(lab.sent))
	}
	lab.now = lab.now.Add(time.Hour)
	lab.want(lab.scanSnapshot(sick), "")
}

func TestAlerts_ClockSetBackDoesNotSilence(t *testing.T) {
	lab := newAlertLab(t, AlertingConfig{})
	lab.scan(badDrive)
	lab.now = lab.now.AddDate(-3, 0, 0)
	lab.want(lab.scan(badDrive), badDrive.Title)
	lab.want(lab.scan(badDrive), "")
}

// Readings move from scan to scan; names do not.
func TestNotificationKey_IgnoresReadingsOnly(t *testing.T) {
	key := func(cat internal.Category, title string) string {
		return notificationKey(internal.Finding{Category: cat, Severity: internal.SeverityWarning, Title: title})
	}
	for _, same := range [][2]string{
		{"Low Health Score: /dev/sdb at 45/100", "Low Health Score: /dev/sdb at 44/100"},
		{"Drive Temperature: /dev/sdb at 46°C", "Drive Temperature: /dev/sdb at 47°C"},
		{"Historical Overheating on /dev/sdb (max 61°C)", "Historical Overheating on /dev/sdb (max 63°C)"},
		{"Disk Almost Full: /mnt/disk1 (96%)", "Disk Almost Full: /mnt/disk1 (97%)"},
		{"Extreme CPU: Container 'plex' (153%)", "Extreme CPU: Container 'plex' (98%)"},
		{"2 Stopped Containers", "3 Stopped Containers"},
		{"Frequent ATA/SATA Errors (57 occurrences)", "Frequent ATA/SATA Errors (60 occurrences)"},
		{"ZFS Scrub Errors on 'tank' (3 errors)", "ZFS Scrub Errors on 'tank' (4 errors)"},
		{"Resilver in Progress on 'tank' (45.1%)", "Resilver in Progress on 'tank' (88.0%)"},
		{"ZFS Pool 'tank' at 81% Capacity", "ZFS Pool 'tank' at 82% Capacity"},
		{"UPS Overloaded (101% load)", "UPS Overloaded (104% load)"},
		{"UPS Very Low Runtime (4 min)", "UPS Very Low Runtime (3 min)"},
		{"Backup stale: photos (borg) — last success 3d ago", "Backup stale: photos (borg) — last success 4d ago"},
		{"Backup healthy: photos (borg) — 12 snapshots, 1.2 GB", "Backup healthy: photos (borg) — 13 snapshots, 1.3 TB"},
		{"K8s pod high restarts: media/plex-0 (12)", "K8s pod high restarts: media/plex-0 (13)"},
	} {
		if a, b := key(internal.CategorySystem, same[0]), key(internal.CategorySystem, same[1]); a != b {
			t.Errorf("counted as two problems:\n  %s\n  %s", a, b)
		}
	}
	for _, different := range []struct {
		cat  internal.Category
		a, b string
	}{
		{internal.CategoryDisk, "Low Disk Space: /mnt/disk1 (91%)", "Low Disk Space: /mnt/disk2 (91%)"},
		{internal.CategoryDisk, "Low Disk Space: /mnt/disks/WD 4 TB (91%)", "Low Disk Space: /mnt/disks/WD 8 TB (91%)"},
		{internal.CategoryDocker, "High CPU: Container 'app-1' (85%)", "High CPU: Container 'app-2' (85%)"},
		{internal.CategoryService, "Service Check Failed: Router (5 min)", "Service Check Failed: Router (10 min)"},
		{internal.CategorySystem, "K8s pod high restarts: media/plex-0 (12)", "K8s pod high restarts: media/plex-1 (12)"},
		{internal.CategorySystem, "HA-managed guest stopped: vm (VMID 101)", "HA-managed guest stopped: vm (VMID 102)"},
		{internal.CategorySystem, "OS Update Available: unraid 7.0.1 → 7.1.3", "OS Update Available: unraid 7.0.1 → 7.1.4"},
		{internal.CategoryParity, "Parity Errors on 2026-11-01", "Parity Errors on 2026-12-01"},
	} {
		if key(different.cat, different.a) == key(different.cat, different.b) {
			t.Errorf("counted as one problem: %q and %q", different.a, different.b)
		}
	}
}
