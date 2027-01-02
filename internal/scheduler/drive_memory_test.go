package scheduler

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/collector"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// simDrive is a simulated drive: what it says when it is read, and what keeps
// it from being read.
type simDrive struct {
	internal.SMARTInfo
	asleep  bool
	denied  bool
	stale   bool   // unplugged, but the container still has it in /dev
	dead    string // the reason smartctl gives
	hiccups int    // fails this many times and then answers again
}

// driveLab runs whole scans, half an hour apart, on simulated drives. The
// database is real.
type driveLab struct {
	t       *testing.T
	s       *Scheduler
	db      *storage.DB
	now     time.Time
	scans   int
	bays    []*simDrive
	noDev   bool     // the container has no /dev
	wokenUp []string // drives that were read without minding their sleep
}

func newDriveLab(t *testing.T, bays ...*simDrive) *driveLab {
	t.Helper()
	db, err := storage.Open(t.TempDir()+"/test.db", silentTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// Old data is pruned by the real clock, so start close to it.
	lab := &driveLab{t: t, db: db, bays: bays, now: time.Now().UTC().AddDate(0, 0, -20).Truncate(time.Hour)}
	lab.restart()
	return lab
}

// restart leaves only the database, like a new container.
func (l *driveLab) restart() {
	l.s = New(collector.New(internal.HostPaths{}, silentTestLogger()), l.db, nil, nil, silentTestLogger(), 30*time.Minute)
	l.s.drives = l
}

func (l *driveLab) CollectSMART(string) (drives []internal.SMARTInfo, asleep []string, err error) {
	if l.noDev {
		return nil, nil, collector.ErrNoDrives
	}
	for _, d := range l.bays {
		info := d.ask(false)
		if info.Unread != nil && info.Unread.State == internal.DriveAsleep {
			asleep = append(asleep, d.Device)
		}
		drives = append(drives, info)
	}
	return drives, asleep, nil
}

func (l *driveLab) CollectSMARTForced(devices []string) (drives []internal.SMARTInfo, err error) {
	l.wokenUp = append(l.wokenUp, devices...)
	for _, d := range l.bays {
		if slices.Contains(devices, d.Device) {
			info := d.ask(true)
			if info.Unread != nil {
				err = errors.Join(err, errors.New(info.Unread.Reason))
			}
			drives = append(drives, info)
		}
	}
	return drives, err
}

func (d *simDrive) ask(wake bool) internal.SMARTInfo {
	unread := func(state, reason string) internal.SMARTInfo {
		return internal.SMARTInfo{Device: d.Device, Serial: d.Serial, ArraySlot: d.ArraySlot, USB: d.USB,
			Unread: &internal.UnreadDrive{State: state, Reason: reason}}
	}
	switch {
	case d.denied:
		return unread(internal.DriveNoAccess, "Permission denied")
	case d.stale:
		return unread(internal.DriveMissing, "No such device")
	case d.dead != "":
		return unread(internal.DriveNoAnswer, d.dead)
	case d.hiccups > 0:
		d.hiccups--
		return unread(internal.DriveNoAnswer, "Input/output error")
	case d.asleep && !wake:
		return unread(internal.DriveAsleep, "")
	}
	return d.SMARTInfo
}

// scan runs the next scan, half an hour after the last one.
func (l *driveLab) scan() *internal.Snapshot {
	l.t.Helper()
	return l.scanAfter(30 * time.Minute)
}

func (l *driveLab) scanAfter(wait time.Duration) *internal.Snapshot {
	l.t.Helper()
	l.now = l.now.Add(wait)
	l.scans++
	for _, name := range ConfigurableSubsystems() {
		if name != "smart" { // the others would look at the computer that runs the tests
			l.s.dispatcher.MarkRan(name, l.now)
		}
	}
	l.s.completeScan(&internal.Snapshot{
		ID: fmt.Sprintf("scan-%03d", l.scans), Timestamp: l.now,
		System: internal.SystemInfo{Hostname: "tower", Platform: "linux"},
	})
	return l.s.Latest()
}

func (l *driveLab) openAlerts() []string {
	l.t.Helper()
	alerts, err := l.db.ListAlerts("", 0, l.now)
	if err != nil {
		l.t.Fatal(err)
	}
	var open []string
	for _, a := range alerts {
		if a.ResolvedAt == "" {
			open = append(open, a.Title)
		}
	}
	slices.Sort(open)
	return open
}

// allAlerts counts every alert there ever was. One that closes and opens again
// counts twice.
func (l *driveLab) allAlerts() int {
	l.t.Helper()
	alerts, err := l.db.ListAlerts("", 0, l.now)
	if err != nil {
		l.t.Fatal(err)
	}
	return len(alerts)
}

func (l *driveLab) readings(serial string) int {
	l.t.Helper()
	history, err := l.db.GetDiskHistory(serial, 1000)
	if err != nil {
		l.t.Fatal(err)
	}
	return len(history)
}

func drive(snap *internal.Snapshot, serial string) internal.SMARTInfo {
	for _, d := range snap.SMART {
		if d.Serial == serial {
			return d
		}
	}
	return internal.SMARTInfo{}
}

func state(d internal.SMARTInfo) string {
	if d.Unread == nil {
		return "read"
	}
	return d.Unread.State
}

func titles(snap *internal.Snapshot) []string {
	var out []string
	for _, f := range snap.Findings {
		out = append(out, f.Title)
	}
	slices.Sort(out)
	return out
}

func wantTitles(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got  %q\n want %q", when, got, want)
	}
}

func healthy(device, serial string) *simDrive {
	return &simDrive{SMARTInfo: internal.SMARTInfo{Device: device, Serial: serial, Model: "WD80",
		HealthPassed: true, DataAvailable: true, Temperature: 31, PowerOnHours: 900, DiskType: "hdd"}}
}

// failing has unreadable sectors.
func failing(device, serial string) *simDrive {
	d := healthy(device, serial)
	d.Pending = 2
	return d
}

func stopped(on time.Time, device string) string {
	return "Drive Stopped Answering on " + on.Local().Format("2 Jan 2006") + ": " + device + " (WD80)"
}

// A failing drive used to be reported as fixed while it slept.
func TestDrives_SleepingDriveKeepsItsFindings(t *testing.T) {
	sick := failing("/dev/sdc", "S1")
	sick.Temperature = 52
	lab := newDriveLab(t, sick)

	snap := lab.scan()
	readAt := lab.now
	wantTitles(t, "awake", titles(snap), "Pending Sectors on /dev/sdc (WD80)", "Drive Temperature: /dev/sdc at 52°C")
	alerts, _ := lab.db.ListAlerts("", 0, lab.now)
	for _, a := range alerts {
		if ok, err := lab.db.AcknowledgeAlert(a.ID, "me", lab.now); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}

	sick.asleep = true
	for range 3 {
		snap = lab.scan()
	}
	// How warm it is now is anyone's guess.
	wantTitles(t, "asleep", titles(snap), "Pending Sectors on /dev/sdc (WD80)")
	if d := drive(snap, "S1"); state(d) != internal.DriveAsleep || d.Pending != 2 || !d.ReadAt.Equal(readAt) || !d.Unread.Since.IsZero() {
		t.Errorf("want the reading of %s, marked as asleep, got %+v, %+v", readAt, d, d.Unread)
	}
	if !slices.Equal(snap.SMARTStandbyDevices, []string{"/dev/sdc"}) {
		t.Errorf("sleeping drives %q", snap.SMARTStandbyDevices)
	}
	if n := lab.readings("S1"); n != 1 {
		t.Errorf("%d readings in the history, want 1: the drive was read once", n)
	}

	sick.asleep, sick.Temperature = false, 31
	snap = lab.scan()
	if d := drive(snap, "S1"); state(d) != "read" || !d.ReadAt.Equal(lab.now) {
		t.Errorf("want a new reading after it woke up, got %+v", d)
	}
	acked, _ := lab.db.ListAlerts(string(storage.AlertStatusAcknowledged), 0, lab.now)
	if len(acked) != 1 || acked[0].Title != "Pending Sectors on /dev/sdc (WD80)" || lab.allAlerts() != 2 {
		t.Errorf("want the same alert, still acknowledged, got %+v of %d", acked, lab.allAlerts())
	}
}

func TestDrives_SleepThroughARestart(t *testing.T) {
	sick, other := failing("/dev/sdb", "S1"), healthy("/dev/sdc", "S2")
	lab := newDriveLab(t, sick, other)
	lab.scan()
	readAt := lab.now

	// The server restarts, and the two drives swap names.
	lab.restart()
	sick.asleep, other.asleep = true, true
	sick.Device, other.Device = "/dev/sdc", "/dev/sdb"
	snap := lab.scan()
	if d := drive(snap, "S1"); d.Device != "/dev/sdc" || d.Pending != 2 || !d.ReadAt.Equal(readAt) {
		t.Errorf("want its own reading under its new name, got %+v", d)
	}
	if d := drive(snap, "S2"); d.Device != "/dev/sdb" || d.Pending != 0 {
		t.Errorf("want its own reading under its new name, got %+v", d)
	}
	wantTitles(t, "after the restart", titles(snap), "Pending Sectors on /dev/sdc (WD80)")
}

// Versions up to v0.11.1 saved only the drives they read in a scan.
func TestDrives_SleepThroughTheUpdate(t *testing.T) {
	sick, other := failing("/dev/sdb", "S1"), healthy("/dev/sdc", "S2")
	gone := healthy("/dev/sdd", "S3")
	lab := newDriveLab(t, sick, other)
	awake := lab.now.Add(-2 * time.Hour)
	for _, old := range []internal.Snapshot{
		{ID: "old-1", Timestamp: awake, SMART: []internal.SMARTInfo{sick.SMARTInfo, other.SMARTInfo, gone.SMARTInfo}},
		{ID: "old-2", Timestamp: awake.Add(time.Hour), SMART: []internal.SMARTInfo{other.SMARTInfo, gone.SMARTInfo}, SMARTStandbyDevices: []string{"/dev/sdb"}},
	} {
		if err := lab.db.SaveSnapshot(&old); err != nil {
			t.Fatal(err)
		}
	}

	sick.asleep = true
	snap := lab.scan()
	if d := drive(snap, "S1"); state(d) != internal.DriveAsleep || d.Pending != 2 || !d.ReadAt.Equal(awake) {
		t.Errorf("want the reading of %s, got %+v", awake, d)
	}
	// Old snapshots don't say which drives are on USB, so a drive that is no
	// longer there may just have been unplugged.
	wantTitles(t, "after the update", titles(snap), "Pending Sectors on /dev/sdb (WD80)")
}

func TestDrives_StillWokenOnceAWeek(t *testing.T) {
	sleeper := healthy("/dev/sdc", "S1")
	lab := newDriveLab(t, sleeper)
	lab.scan()
	sleeper.asleep = true
	var snap *internal.Snapshot
	for range 15 {
		snap = lab.scanAfter(12 * time.Hour)
	}
	if !slices.Equal(lab.wokenUp, []string{"/dev/sdc"}) || lab.readings("S1") != 2 {
		t.Errorf("woken for %q with %d readings, want once in the 8th day", lab.wokenUp, lab.readings("S1"))
	}
	if d := drive(snap, "S1"); state(d) != "read" || !d.ReadAt.Equal(lab.now) || len(snap.SMARTStandbyDevices) != 0 {
		t.Errorf("want the drive read and no longer asleep, got %+v, asleep %q", d, snap.SMARTStandbyDevices)
	}
}

// A drive that stopped answering used to disappear without a word.
func TestDrives_StopsAnswering(t *testing.T) {
	sick := failing("/dev/sdc", "S1")
	lab := newDriveLab(t, healthy("/dev/sdb", "S2"), sick)
	lab.scan()
	readAt := lab.now

	sick.dead = "Input/output error"
	snap := lab.scan()
	since := lab.now
	wantTitles(t, "silent", titles(snap), stopped(since, "/dev/sdc"), "Pending Sectors on /dev/sdc (WD80)")
	d := drive(snap, "S1")
	if state(d) != internal.DriveNoAnswer || d.Unread.Reason != "Input/output error" || !d.Unread.Since.Equal(since) || !d.ReadAt.Equal(readAt) {
		t.Errorf("got %+v, %+v", d, d.Unread)
	}
	for _, f := range snap.Findings {
		if f.Title == stopped(since, "/dev/sdc") && (f.Severity != internal.SeverityCritical || !strings.Contains(strings.Join(f.Evidence, " "), "Input/output error")) {
			t.Errorf("want a critical finding with the reason, got %+v", f)
		}
	}

	// It stays one problem, and is not asked twice at every scan.
	for range 50 {
		snap = lab.scan()
	}
	wantTitles(t, "a day later", lab.openAlerts(), stopped(since, "/dev/sdc"), "Pending Sectors on /dev/sdc (WD80)")
	if lab.allAlerts() != 2 || !slices.Equal(lab.wokenUp, []string{"/dev/sdc"}) || lab.readings("S1") != 1 {
		t.Errorf("%d alerts, asked again for %q, %d readings", lab.allAlerts(), lab.wokenUp, lab.readings("S1"))
	}

	sick.dead = ""
	wantTitles(t, "answers again", titles(lab.scan()), "Pending Sectors on /dev/sdc (WD80)")
	wantTitles(t, "answers again", lab.openAlerts(), "Pending Sectors on /dev/sdc (WD80)")
}

// After fixing a cable, people press Run Scan. That used to leave out the
// drives until it was their turn again.
func TestDrives_RunScanReadsThemAgain(t *testing.T) {
	sick := healthy("/dev/sdc", "S1")
	lab := newDriveLab(t, sick)
	lab.scan()
	sick.dead = "Input/output error"
	lab.scan()
	since := lab.now
	sick.dead = ""
	wantTitles(t, "before its turn", titles(lab.scanAfter(time.Minute)), stopped(since, "/dev/sdc"))

	lab.s.running = true // this scan would look at the computer that runs the tests
	lab.s.scanEverything()
	lab.s.running = false
	wantTitles(t, "after Run Scan", titles(lab.scanAfter(time.Minute)))
}

func TestDrives_Disappears(t *testing.T) {
	here, lost := healthy("/dev/sdb", "S2"), failing("/dev/sdc", "S1")
	lab := newDriveLab(t, here, lost)
	lab.scan()

	lost.dead = "No such device or address"
	lab.scan()
	since := lab.now
	lab.bays = []*simDrive{here}
	var snap *internal.Snapshot
	for range 2 {
		snap = lab.scan()
	}
	lab.restart()
	snap = lab.scan()
	if d := drive(snap, "S1"); state(d) != internal.DriveMissing || d.Pending != 2 || !d.Unread.Since.Equal(since) {
		t.Errorf("want the drive listed as missing since %s, got %+v, %+v", since, d, d.Unread)
	}
	// Silent first and then gone is one problem.
	wantTitles(t, "gone", lab.openAlerts(), stopped(since, "/dev/sdc"), "Pending Sectors on /dev/sdc (WD80)")
	if lab.allAlerts() != 2 {
		t.Errorf("%d alerts, want 2", lab.allAlerts())
	}

	lost.Device, lost.dead = "/dev/sdf", ""
	lab.bays = []*simDrive{here, lost}
	snap = lab.scan()
	wantTitles(t, "back under another name", titles(snap), "Pending Sectors on /dev/sdf (WD80)")
	if len(snap.SMART) != 2 {
		t.Errorf("%d drives listed, want 2", len(snap.SMART))
	}
}

func TestDrives_OneHiccupIsNoAlarm(t *testing.T) {
	busy := healthy("/dev/sdc", "S1")
	lab := newDriveLab(t, busy)
	lab.scan()
	busy.hiccups = 1
	snap := lab.scan()
	wantTitles(t, "after one missed answer", titles(snap))
	if d := drive(snap, "S1"); state(d) != "read" || !d.ReadAt.Equal(lab.now) || lab.readings("S1") != 2 {
		t.Errorf("want the second answer, got %+v, %d readings", d, lab.readings("S1"))
	}
}

func TestDrives_DoesNotWakeUp(t *testing.T) {
	sleeper := healthy("/dev/sdc", "S1")
	lab := newDriveLab(t, sleeper)
	lab.scan()
	sleeper.asleep = true
	lab.scan()
	// A dead drive can still look asleep until someone asks for more.
	lab.bays[0] = &simDrive{SMARTInfo: sleeper.SMARTInfo, asleep: true}
	dead := lab.bays[0]
	lab.s.drives = deadOnWake{lab, dead}
	snap := lab.scanAfter(8 * 24 * time.Hour)
	wantTitles(t, "after the weekly read", titles(snap), stopped(lab.now, "/dev/sdc"))
	if len(snap.SMARTStandbyDevices) != 0 {
		t.Errorf("still listed as asleep: %q", snap.SMARTStandbyDevices)
	}
}

// deadOnWake is a lab in which one drive looks asleep but never wakes up.
type deadOnWake struct {
	*driveLab
	drive *simDrive
}

func (l deadOnWake) CollectSMARTForced(devices []string) ([]internal.SMARTInfo, error) {
	l.drive.dead = "no answer within 60 seconds"
	return l.driveLab.CollectSMARTForced(devices)
}

// Some drives still say who they are when they can no longer say how they are.
func TestDrives_LosesItsSMARTData(t *testing.T) {
	sick := failing("/dev/sdc", "S1")
	lab := newDriveLab(t, sick)
	lab.scan()
	sick.SMARTInfo = internal.SMARTInfo{Device: "/dev/sdc", Serial: "S1", Model: "WD80", HealthPassed: true}
	lab.scan()
	since := lab.now
	snap := lab.scan()
	wantTitles(t, "no data", titles(snap), stopped(since, "/dev/sdc"), "Pending Sectors on /dev/sdc (WD80)")
}

func TestDrives_Replaced(t *testing.T) {
	slot := func(d *simDrive, slot string) *simDrive { d.ArraySlot = slot; return d }
	tests := []struct {
		name     string
		old, new *simDrive
		replaced bool
	}{
		{"new drive under the same device name", failing("/dev/sdc", "S1"), healthy("/dev/sdc", "S9"), true},
		{"new drive in the same Unraid slot", slot(failing("/dev/sdc", "S1"), "disk2"), slot(healthy("/dev/sdh", "S9"), "disk2"), true},
		{"new drive somewhere else", failing("/dev/sdc", "S1"), healthy("/dev/sdh", "S9"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lab := newDriveLab(t, tt.old)
			lab.scan()
			lab.bays = []*simDrive{tt.new}
			snap := lab.scan()
			if listed := drive(snap, "S1").Device != ""; listed == tt.replaced {
				t.Errorf("old drive listed: %v, findings %q", listed, titles(snap))
			}
		})
	}

	// A drive that only got the name of the missing one does not replace it.
	a, b := failing("/dev/sdb", "S1"), healthy("/dev/sdc", "S2")
	lab := newDriveLab(t, a, b)
	lab.scan()
	b.Device = "/dev/sdb"
	lab.bays = []*simDrive{b}
	if d := drive(lab.scan(), "S1"); state(d) != internal.DriveMissing {
		t.Errorf("want S1 missing, got %+v", d)
	}
}

func TestDrives_UnpluggedUSBDriveIsNoAlarm(t *testing.T) {
	usb := failing("/dev/sdd", "S1")
	usb.USB = true
	lab := newDriveLab(t, healthy("/dev/sdb", "S2"), usb)
	lab.scan()
	lab.bays = lab.bays[:1]
	snap := lab.scan()
	wantTitles(t, "unplugged", titles(snap))
	if len(snap.SMART) != 1 {
		t.Errorf("%d drives listed, want 1", len(snap.SMART))
	}

	lab.bays = append(lab.bays, usb)
	lab.scan()
	usb.stale = true
	snap = lab.scan()
	wantTitles(t, "unplugged, but still in /dev", titles(snap))
	if len(snap.SMART) != 1 {
		t.Errorf("%d drives listed, want 1", len(snap.SMART))
	}
	usb.stale = false
	lab.bays = lab.bays[:1]

	// One that belongs to the array is missed.
	usb.ArraySlot = "disk4"
	lab.bays = append(lab.bays, usb)
	lab.scan()
	lab.bays = lab.bays[:1]
	snap = lab.scan()
	wantTitles(t, "array drive", titles(snap), stopped(lab.now, "/dev/sdd"), "Pending Sectors on /dev/sdd (WD80)")
}

func TestDrives_OnePathOfTwoIsNoAlarm(t *testing.T) {
	lab := newDriveLab(t, healthy("/dev/sdb", "S1"), healthy("/dev/sdc", "S1"))
	lab.scan()
	lab.bays = lab.bays[:1]
	wantTitles(t, "the drive is still there", titles(lab.scan()))
}

// Dismissing the finding is how someone who took a drive out says so.
func TestDrives_DismissedMissingDriveIsForgotten(t *testing.T) {
	here, lost, dead := healthy("/dev/sdb", "S2"), failing("/dev/sdc", "S1"), healthy("/dev/sde", "S3")
	lab := newDriveLab(t, here, lost, dead)
	lab.scan()
	lab.bays = []*simDrive{here, dead}
	dead.dead = "Input/output error"
	lab.scan()
	dismissed := fmt.Sprintf(`{"settings_version":3,"dismissed_findings":[%q,%q]}`, stopped(lab.now, "/dev/sdc"), stopped(lab.now, "/dev/sde"))
	if err := lab.db.SetConfig("settings", dismissed); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		snap := lab.scan()
		if drive(snap, "S1").Device != "" {
			t.Error("the drive that was taken out is still listed")
		}
		if state(drive(snap, "S3")) != internal.DriveNoAnswer {
			t.Error("the drive that is still there should stay listed")
		}
	}

	// Back again, it counts like any other drive.
	lab.bays = append(lab.bays, lost)
	lab.scanAfter(48 * time.Hour)
	lab.bays = []*simDrive{here, dead}
	if d := drive(lab.scan(), "S1"); state(d) != internal.DriveMissing {
		t.Errorf("want it missed again, got %+v", d)
	}
}

// When NAS Doctor lacks a permission, that says nothing about the drives.
func TestDrives_NoAccess(t *testing.T) {
	sick, never := failing("/dev/sdc", "S1"), healthy("/dev/nvme0n1", "S2")
	never.denied = true
	lab := newDriveLab(t, sick, never)
	wantTitles(t, "one never read", titles(lab.scan()), "Pending Sectors on /dev/sdc (WD80)", "No Access to /dev/nvme0n1")
	sick.denied = true
	snap := lab.scan()
	wantTitles(t, "none read", titles(snap), "Pending Sectors on /dev/sdc (WD80)", "No Access to 2 Drives")
	if len(snap.SMART) != 1 || state(snap.SMART[0]) != internal.DriveNoAccess {
		t.Errorf("want the last reading of S1 only, got %+v", snap.SMART)
	}
}

func TestDrives_NoDrivesAtAll(t *testing.T) {
	dead := healthy("/dev/sdd", "S3")
	lab := newDriveLab(t, healthy("/dev/sdb", "S2"), failing("/dev/sdc", "S1"), dead)
	lab.scan()
	dead.dead = "Input/output error"
	lab.scan()
	since := lab.now
	lab.noDev = true
	snap := lab.scan()
	wantTitles(t, "without /dev", titles(snap), stopped(since, "/dev/sdd"), "Pending Sectors on /dev/sdc (WD80)", "No Access to 3 Drives")
	if len(snap.SMART) != 3 || state(drive(snap, "S2")) != internal.DriveNoAccess || state(drive(snap, "S3")) != internal.DriveNoAnswer {
		t.Errorf("want the three drives, the dead one still dead, got %+v", snap.SMART)
	}
	lab.noDev = false
	wantTitles(t, "with /dev again", titles(lab.scan()), stopped(since, "/dev/sdd"), "Pending Sectors on /dev/sdc (WD80)")
}

// A card reader never answers, and a new drive may sleep at its first scan.
func TestDrives_NeverReadIsNoAlarm(t *testing.T) {
	reader, sleeper := healthy("/dev/sdf", ""), healthy("/dev/sdg", "S5")
	reader.dead, sleeper.asleep = "Unsupported field in scsi command", true
	lab := newDriveLab(t, reader, sleeper)
	// Another drive once had the name of the card reader.
	once := healthy("/dev/sdf", "S9")
	if err := lab.db.SaveSnapshot(&internal.Snapshot{ID: "old", Timestamp: lab.now.Add(-time.Hour), SMART: []internal.SMARTInfo{once.SMARTInfo}}); err != nil {
		t.Fatal(err)
	}
	if err := lab.db.SaveSnapshot(&internal.Snapshot{ID: "without it", Timestamp: lab.now}); err != nil {
		t.Fatal(err)
	}
	lab.scan()
	snap := lab.scan()
	wantTitles(t, "never read", titles(snap))
	if len(snap.SMART) != 0 || !slices.Equal(snap.SMARTStandbyDevices, []string{"/dev/sdg"}) {
		t.Errorf("drives %+v, asleep %q", snap.SMART, snap.SMARTStandbyDevices)
	}
}

// Between two drive scans the list is carried over. That is not a new reading.
func TestDrives_SkippedScanIsNoReading(t *testing.T) {
	blocked := healthy("/dev/nvme0n1", "S3")
	blocked.denied = true
	lab := newDriveLab(t, healthy("/dev/sdb", "S2"), blocked)
	lab.s.SetDispatcherIntervals(DispatcherIntervalsConfig{SMARTSec: 24 * 3600}, 30*time.Minute)
	lab.scan()
	readAt := lab.now
	for range 3 {
		snap := lab.scan()
		if d := drive(snap, "S2"); !d.ReadAt.Equal(readAt) {
			t.Errorf("read at %s, want %s", d.ReadAt, readAt)
		}
		wantTitles(t, "carried over", titles(snap), "No Access to /dev/nvme0n1")
	}
	if n := lab.readings("S2"); n != 1 {
		t.Errorf("%d readings in the history, want 1", n)
	}
}

func TestPairDrives(t *testing.T) {
	info := func(device, serial string) internal.SMARTInfo {
		return internal.SMARTInfo{Device: device, Serial: serial}
	}
	unread := func(device, serial string, usb bool) internal.SMARTInfo {
		return internal.SMARTInfo{Device: device, Serial: serial, USB: usb, Unread: &internal.UnreadDrive{State: internal.DriveAsleep}}
	}
	known := []internal.SMARTInfo{info("/dev/sdb", "S1"), info("/dev/sdc", "S2"), info("/dev/sdd", "S2"), info("/dev/sde", "S4")}
	for _, tt := range []struct {
		name  string
		found []internal.SMARTInfo
		want  []int
	}{
		{"swapped names", []internal.SMARTInfo{info("/dev/sdc", "S1"), info("/dev/sdb", "S2")}, []int{0, 1}},
		{"two paths to one drive", []internal.SMARTInfo{info("/dev/sdd", "S2"), info("/dev/sdc", "S2")}, []int{2, 1}},
		{"kernel knows no serial number", []internal.SMARTInfo{unread("/dev/sde", "", false)}, []int{3}},
		{"USB adapter has its own serial number", []internal.SMARTInfo{unread("/dev/sde", "ADAPTER", true)}, []int{3}},
		{"another sleeping drive under the same name", []internal.SMARTInfo{unread("/dev/sde", "S9", false)}, []int{-1}},
		{"another drive under the same name", []internal.SMARTInfo{info("/dev/sde", "S9")}, []int{-1}},
	} {
		if got := pairDrives(tt.found, known); !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}
