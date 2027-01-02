package api

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// A drive that was not read keeps its last reading. Every page has to say so,
// or an old "PASSED" looks like news. The JS tests skip without node.

// unreadDrivesJS has one drive for each thing that can happen to one.
const unreadDrivesJS = `
  function hoursAgo(h) { return iso(Date.now() - h * 3600 * 1000); }
  function drive(device, over) {
    return Object.assign({ device: device, serial: "SN" + device.slice(-1), model: "WD Red", size_gb: 8000, temperature_c: 38,
      power_on_hours: 20000, health_passed: true, data_available: true, read_at: hoursAgo(0) }, over);
  }
  var since = hoursAgo(30);
  var day = new Date(since).toLocaleDateString([], { day: "numeric", month: "short" });
  var awake = drive("/dev/sda", {});
  var asleep = drive("/dev/sdb", { temperature_c: 59, read_at: hoursAgo(3), unread: { state: "asleep" } });
  var quiet = drive("/dev/sdc", { read_at: hoursAgo(31), unread: { state: "no_answer", reason: "<b>Input/output error</b>", since: since } });
  var gone = drive("/dev/sdd", { read_at: hoursAgo(31), unread: { state: "missing", reason: "the server no longer lists it", since: since } });
  var blocked = drive("/dev/sde", { read_at: hoursAgo(72), unread: { state: "no_access", reason: "Permission denied", since: since } });
  var failed = drive("/dev/sdf", { health_passed: false, read_at: hoursAgo(3), unread: { state: "asleep" } });
`

func TestNasDrive_SortsUnreadDrives(t *testing.T) {
	runSpeedLiveScenario(t, false, unreadDrivesJS+`
  check(NasDrive.state(awake) === null, "a drive that was read needs no words");
  check(NasDrive.state(drive("/dev/sdg", { read_at: hoursAgo(0.5), unread: { state: "asleep" } })).tag === "asleep, read 30m ago", "minutes");
  check(NasDrive.state(blocked).tag === "no access, read 3d ago", "days, got " + NasDrive.state(blocked).tag);

  function order(key) {
    return NasSort.sortDrives([awake, asleep, quiet, failed, gone], key).map(function(d) { return d.device.slice(-1); }).join("");
  }
  check(order("health") === "cdfab", "silent, then failed, then healthy, got " + order("health"));
  var warm = drive("/dev/sdw", { temperature_c: 51 });
  function byTemp(key) { return NasSort.sortDrives([asleep, awake, quiet, warm], key).map(function(d) { return d.device.slice(-1); }).join(""); }
  check(byTemp("temp").indexOf("wa") === 0, "warmest first, got " + byTemp("temp"));
  check(byTemp("temp-rev").indexOf("aw") === 0, "coolest first, and unread drives still last, got " + byTemp("temp-rev"));
`)
}

func TestDashboardJS_UnreadDrives(t *testing.T) {
	runSpeedLiveScenario(t, true, unreadDrivesJS+`
  function show(drives, standby) {
    var el = new El("div");
    el.innerHTML = NasDashboard.sections.drives({ smart: drives, smart_standby_devices: standby }, {});
    return el;
  }
  function row(d, standby) {
    var el = show([d], standby);
    var summary = el.querySelector(".health-summary").textContent;
    return { text: el.textContent, summary: summary, dot: el.querySelector(".status-dot").className.replace("status-dot ", "") };
  }

  var r = row(awake, []);
  check(r.text.indexOf("38&deg;C") > 0 && r.dot === "running" && r.summary === "1 ok", "read: " + JSON.stringify(r));

  r = row(asleep, ["/dev/sdb"]);
  check(r.text.indexOf("asleep, read 3h ago") > 0 && r.dot === "unknown", "asleep: " + JSON.stringify(r));
  check(r.text.indexOf("59&deg;C") < 0 && r.summary === "1 ok", "an old temperature is no warning: " + JSON.stringify(r));
  check(r.text.indexOf("Drives (1)") >= 0 && r.text.indexOf("No SMART data") < 0, "listed once: " + r.text);

  r = row(quiet, []);
  check(r.text.indexOf("no answer since " + day) > 0 && r.dot === "exited" && r.summary === "1 fail", "silent: " + JSON.stringify(r));
  r = row(gone, []);
  check(r.text.indexOf("gone since " + day) > 0 && r.dot === "exited" && r.summary === "1 fail", "missing: " + JSON.stringify(r));
  r = row(blocked, []);
  check(r.text.indexOf("no access, read 3d ago") > 0 && r.dot === "unknown" && r.summary === "1 warn", "no access: " + JSON.stringify(r));
  r = row(failed, ["/dev/sdf"]);
  check(r.text.indexOf("FAILED") > 0 && r.dot === "exited" && r.summary === "1 fail", "failed and asleep: " + JSON.stringify(r));

  // A drive that was asleep in every scan so far has nothing to show.
  r = show([asleep], ["/dev/sdb", "/dev/sdx"]).textContent;
  check(r.indexOf("Drives (2)") >= 0 && r.indexOf("/dev/sdx") > 0 && r.indexOf("No SMART data") > 0, "never read: " + r);
`)
}

func TestDiskPage_UnreadDrives(t *testing.T) {
	blocks := extractScriptBlocks(DiskDetailPage)
	script, err := json.Marshal(blocks[len(blocks)-1])
	if err != nil {
		t.Fatal(err)
	}
	runSpeedLiveScenario(t, false, repliesJS+unreadDrivesJS+`
  var page = `+string(script)+`;
  global.location = { pathname: "/disk/SN1" };
  // The page escapes text through an element, which the fake DOM mirrors.
  var app = mount(body, "app");
  async function open(disk) {
    replies = { "/api/v1/disks/SN1": { status: 200, body: { current: disk, history: [], findings: [] } }, "/api/v1/drives/": { status: 200, body: [] } };
    (0, eval)(page);
    await new Promise(function(r) { setTimeout(r, 80); });
    return app.textContent;
  }
  var gauge = function() { return !!document.getElementById("healthGauge"); };

  var text = await open(asleep);
  check(text.indexOf("This drive is asleep, so the last scan left it alone.") >= 0, "asleep: " + text);
  check(text.indexOf("Everything below is from its last reading, " + new Date(asleep.read_at).toLocaleString()) >= 0, "with the date: " + text);
  check(gauge() && text.indexOf("PASSED") >= 0 && text.indexOf("Last Value") >= 0, "a sleeping drive keeps its verdict: " + text);

  text = await open(quiet);
  check(text.indexOf("This drive has not answered since " + new Date(since).toLocaleString()) >= 0, "silent: " + text);
  check(text.indexOf("Reason: &lt;b&gt;Input/output error&lt;/b&gt;.") >= 0, "the reason is escaped: " + text);
  check(!gauge() && text.indexOf("PASSED") < 0 && text.indexOf("No answer") >= 0, "no verdict from an old reading: " + text);

  text = await open(gone);
  check(text.indexOf("This drive has been gone since ") >= 0 && text.indexOf("PASSED") < 0 && text.indexOf("Gone") >= 0, "missing: " + text);
  text = await open(blocked);
  check(text.indexOf("NAS Doctor has no access to this drive. Reason: Permission denied.") >= 0 && gauge(), "no access: " + text);
`)
}

func TestStatsPage_UnreadDrives(t *testing.T) {
	blocks := extractScriptBlocks(statsPageHTML)
	script, err := json.Marshal(blocks[len(blocks)-1])
	if err != nil {
		t.Fatal(err)
	}
	runSpeedLiveScenario(t, false, repliesJS+unreadDrivesJS+`
  var page = `+string(script)+`;
  global.localStorage = { getItem: function() { return null; }, setItem: function() {} };
  var app = mount(body, "app");
  async function open(drives) {
    replies = { "/api/v1/snapshot/latest": { status: 200, body: { smart: drives } } };
    (0, eval)(page);
    await new Promise(function(r) { setTimeout(r, 80); });
    return app;
  }
  function boxes() {
    return app.querySelectorAll(".summary-box").map(function(b) { return b.textContent; }).join(", ");
  }
  await open([awake, asleep, quiet]);
  check(boxes().indexOf("38&deg;CAvg Temp") >= 0, "only the drive that was read counts for the average: " + boxes());
  check(boxes().indexOf("1Critical") >= 0, "a silent drive is critical: " + boxes());
  var badges = app.querySelectorAll(".badge").map(function(b) { return b.textContent; });
  check(badges.join(", ") === "no answer since " + day + ", asleep, read 3h ago", "the silent drive comes first: " + badges);
  check(app.textContent.indexOf("59") < 0, "no old temperature: " + app.textContent);
  check(app.textContent.indexOf("NO ANSWER") >= 0, "the silent drive does not pass: " + app.textContent);

  await open([asleep]);
  check(boxes().indexOf("—Avg Temp") >= 0, "nobody knows how warm it is: " + boxes());
`)
}

// The trend table used to say "continue monitoring" about a dead drive.
func TestTrends_SilentDriveHasNone(t *testing.T) {
	db, err := storage.Open(t.TempDir()+"/test.db", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := range 3 {
		dead, fine := internal.SMARTInfo{Device: "/dev/sdb", Serial: "S1"}, internal.SMARTInfo{Device: "/dev/sdc", Serial: "S2"}
		if i == 2 {
			dead.Unread = &internal.UnreadDrive{State: internal.DriveNoAnswer}
		}
		err := db.SaveSnapshot(&internal.Snapshot{ID: string(rune('a' + i)), Timestamp: time.Now().Add(time.Duration(i-3) * time.Hour), SMART: []internal.SMARTInfo{dead, fine}})
		if err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	(&Server{store: db, logger: slog.New(slog.DiscardHandler)}).handleSMARTTrends(rec, httptest.NewRequest("GET", "/api/v1/smart/trends", nil))
	if body := rec.Body.String(); strings.Contains(body, `"S1"`) || !strings.Contains(body, `"S2"`) {
		t.Errorf("want the trend of S2 only, got %s", body)
	}
}

func TestReport_UnreadDrives(t *testing.T) {
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.Local)
	drive := func(device string, unread *internal.UnreadDrive) internal.SMARTInfo {
		return internal.SMARTInfo{Device: device, Model: "WD Red", Serial: "SN" + device, SizeGB: 8000, HealthPassed: true,
			Temperature: 58, ReadAt: now.Add(-26 * time.Hour), Unread: unread}
	}
	row := func(d internal.SMARTInfo) string {
		html := GenerateReport(&internal.Snapshot{Timestamp: now, SMART: []internal.SMARTInfo{d}}, ReportSparklines{})
		_, html, _ = strings.Cut(html, "<td>"+d.Device)
		html, _, _ = strings.Cut(html, "</tr>")
		return html
	}

	if r := row(drive("/dev/sda", nil)); !strings.Contains(r, "58") || strings.Contains(r, "last read") {
		t.Errorf("a drive from this scan: %s", r)
	}
	r := row(drive("/dev/sdb", &internal.UnreadDrive{State: internal.DriveAsleep}))
	if !strings.Contains(r, "PASSED") || !strings.Contains(r, "last read 3 Jan 08:00") || strings.Contains(r, "58") {
		t.Errorf("a sleeping drive needs the date of its reading, and no old temperature: %s", r)
	}
	r = row(drive("/dev/sdc", &internal.UnreadDrive{State: internal.DriveNoAnswer, Since: now}))
	if !strings.Contains(r, `val-bad"><strong>NO ANSWER`) || strings.Contains(r, "PASSED") {
		t.Errorf("a silent drive did not pass: %s", r)
	}
}
