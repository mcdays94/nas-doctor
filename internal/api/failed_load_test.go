package api

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// A page that reads a failed request as an empty reply calls a server
// healthy that it knows nothing about. The JS tests skip without node.

// repliesJS lets a scenario decide what each request gets. An address
// without a reply answers 404, and status 0 means nothing answered.
const repliesJS = `
  var replies = {};
  global.fetch = function(url) {
    var r = { status: 404, body: { error: "not found" } };
    Object.keys(replies).forEach(function(prefix) { if (url.indexOf(prefix) === 0) r = replies[prefix]; });
    if (!r.status) return Promise.reject(new Error("no network"));
    return Promise.resolve({ ok: r.status < 400, status: r.status, json: function() {
      return r.body === undefined ? Promise.reject(new Error("not JSON")) : Promise.resolve(r.body);
    } });
  };
  // What the fake DOM lacks for a notice and for the drive page.
  El.prototype.addEventListener = El.prototype.remove = function() {};
  El.prototype.insertBefore = function(c) { c.parentNode = this; this.childNodes.unshift(c); return c; };
  Object.defineProperty(El.prototype, "lastChild", { get: function() { return this.childNodes[this.childNodes.length - 1] || null; } });
  function notice() {
    var n = html.querySelector(".nas-load-notice");
    return n && n.style.display !== "none" ? n : null;
  }
  function settled() { return new Promise(function(r) { setTimeout(r, 330); }); }
  function fails(p) { return p.then(function() { return null; }, function(e) { return e; }); }
`

func TestNasLoad_TellsWhenDataIsOldOrMissing(t *testing.T) {
	runSpeedLiveScenario(t, false, repliesJS+`
  replies = { "/a": { status: 200, body: [1, 2] }, "/b": { status: 500, body: { error: "database is locked" } } };
  check((await NasLoad.json("/a?hours=1")).length === 2, "a good reply comes through");
  await settled();
  check(!notice(), "nothing failed, so there is no notice");

  var err = await fails(NasLoad.json("/b"));
  check(err && err.status === 500 && err.message === "database is locked", "an error status rejects with the server's reason, got " + err);
  await settled();
  check(notice() && notice().firstChild.textContent === "Some of this page could not be loaded.", "never loaded: " + (notice() && notice().firstChild.textContent));

  replies["/b"] = { status: 200, body: {} };
  await NasLoad.json("/b");
  await settled();
  check(!notice(), "the notice goes once everything loads");

  // Another range of the same data counts as the same thing.
  replies["/a"] = { status: 0 };
  check(await fails(NasLoad.json("/a?hours=24")), "no answer rejects");
  await settled();
  check(/^Could not refresh\. You are looking at data from \S+/.test(notice().firstChild.textContent), "loaded before: " + notice().firstChild.textContent);
  var retried = 0;
  NasLoad.onRetry(function() { retried++; });
  replies["/b"] = { status: 502 };
  err = await fails(NasLoad.json("/b"));
  check(err && err.message === "HTTP 502", "an error page that is not JSON still rejects, got " + err);
  await settled();
  check(notice().lastChild.textContent === "Try again", "got " + notice().lastChild.textContent);
  notice().lastChild.onclick();
  check(retried === 1, "Try again runs the page's own loader");

  replies["/b"] = { status: 401, body: { error: "unauthorized" } };
  await fails(NasLoad.json("/b"));
  await settled();
  check(/^You are signed out\./.test(notice().firstChild.textContent), "signed out: " + notice().firstChild.textContent);
  check(notice().lastChild.textContent === "Sign in", "got " + notice().lastChild.textContent);

  replies = {};
  check((await NasLoad.json("/c", { missing: true })) === null, "nothing there yet is not a failure");
  check((await fails(NasLoad.json("/c"))).status === 404, "other 404s are");
`)
}

func TestDashboardJS_HealthyNeedsAFinishedScan(t *testing.T) {
	runSpeedLiveScenario(t, true, repliesJS+`
  var util = NasDashboard.util, sec = NasDashboard.sections, polling = NasDashboard.polling;
  function health(st) { var h = util.health(st); return h.level + ": " + h.label; }
  check(health(null) === "unknown: Unknown", "no status: " + health(null));
  check(health({ scan_running: true }) === "unknown: First scan running", "first scan: " + health({ scan_running: true }));
  check(health({}) === "unknown: Not scanned yet", "no scan: " + health({}));
  check(health({ overall_health: "critical", scan_running: true }) === "critical: Critical", "a later scan keeps the last result");

  check(sec.findings(null, null).indexOf("The findings could not be loaded.") > 0, "no status, no findings");
  check(sec.findings(null, { last_scan: "2026-12-31T10:00:00Z" }).indexOf("The findings could not be loaded.") > 0, "a scan whose findings are missing");
  check(sec.findings(null, { scan_running: true }).indexOf("The first scan is running.") > 0, "first scan");
  check(sec.findings(null, {}).indexOf("Not scanned yet.") > 0, "no scan");
  check(sec.findings({ findings: [] }, { last_scan: "2026-12-31T10:00:00Z" }).indexOf("found no problems") > 0, "a clean scan says so");
  check(sec.backup(null, {}) === "", "no scan, so no claim about backups");

  // A load that fails later on keeps what the page had.
  replies = {
    "/api/v1/status": { status: 200, body: { overall_health: "critical", last_scan: "2026-12-31T10:00:00Z" } },
    "/api/v1/snapshot/latest": { status: 200, body: { findings: [{ title: "SMART Health FAILED", severity: "critical" }] } }
  };
  await polling.loadAll();
  replies = { "/api/v1/status": { status: 500 }, "/api/v1/snapshot/latest": { status: 0 } };
  await polling.loadAll();
  check(polling.statusData() && polling.statusData().overall_health === "critical", "the last status stays");
  check(polling.snapshotData() && polling.snapshotData().findings.length === 1, "the last findings stay");

  // The next poll picks everything up again, even without a new scan.
  replies = {
    "/api/v1/status": { status: 200, body: { overall_health: "healthy", last_scan: "2026-12-31T10:00:00Z" } },
    "/api/v1/snapshot/latest": { status: 200, body: { findings: [] } }
  };
  polling._pollStatus();
  await tick();
  check(polling.snapshotData().findings.length === 0, "the next poll loads what failed");
`)
}

// The first scan's findings have to show up without a reload.
func TestDashboardJS_FirstScanLoadsByItself(t *testing.T) {
	runSpeedLiveScenario(t, true, repliesJS+`
  var polling = NasDashboard.polling;
  replies = { "/api/v1/status": { status: 200, body: { scan_running: true } } };
  await polling.loadAll();
  check(polling.snapshotData() === null, "no snapshot before the first scan");
  await settled();
  check(!notice(), "and that is not a failure");
  replies = {
    "/api/v1/status": { status: 200, body: { overall_health: "warning", last_scan: "2027-01-01T10:00:00Z" } },
    "/api/v1/snapshot/latest": { status: 200, body: { findings: [{ title: "x" }] } }
  };
  polling._pollStatus();
  await tick();
  check(polling.snapshotData() && polling.snapshotData().findings.length === 1, "the finished scan loads at the next poll");
`)
}

// A drive that is asleep, unplugged or not answering is missing from the
// snapshot. Its page used to call it "Unknown Drive", PASSED, 0°C.
func TestDiskPage_MissingDriveShowsItsLastReading(t *testing.T) {
	blocks := extractScriptBlocks(DiskDetailPage)
	script, err := json.Marshal(blocks[len(blocks)-1])
	if err != nil {
		t.Fatal(err)
	}
	runSpeedLiveScenario(t, false, repliesJS+`
  var page = `+string(script)+`;
  global.location = { pathname: "/disk/ABC123" };
  var app = mount(body, "app");
  async function open(disk) {
    replies = { "/api/v1/disks/ABC123": { status: 200, body: disk }, "/api/v1/drives/": { status: 200, body: [] } };
    (0, eval)(page);
    await new Promise(function(r) { setTimeout(r, 80); });
    return app.textContent;
  }
  function reading(over) {
    return Object.assign({ timestamp: "2026-12-31T10:00:00Z", temperature: 41, reallocated: 3, pending: 0, udma_crc: 0,
      command_timeout: 0, power_on_hours: 40000, health_passed: true }, over);
  }
  var old = reading({ temperature: 20 });
  var text = await open({ current: null, history: [old, reading()], findings: [] });
  check(text.indexOf("Drive ABC123") >= 0 && text.indexOf("Unknown Drive") < 0, "the title names the drive");
  check(text.indexOf("This drive was not in the last scan.") >= 0, "the page says why");
  check(text.indexOf("PASSED") < 0 && !document.getElementById("healthGauge"), "no verdict for a drive that was not read");
  check(text.indexOf("41&deg;C") >= 0 && text.indexOf("Last Value") >= 0, "the newest reading shows as the last one");

  text = await open({ current: null, history: [reading({ health_passed: false })], findings: [] });
  check(text.indexOf("FAILED") >= 0, "a drive that failed its last reading still says so");

  text = await open({ current: null, history: [], findings: [] });
  check(text.indexOf("No readings of drive ABC123 so far.") >= 0, "a drive nobody has seen: " + text);

  text = await open({ current: { serial: "ABC123", model: "WD Red", temperature_c: 30, health_passed: true }, history: [], findings: [] });
  check(text.indexOf("PASSED") >= 0 && document.getElementById("healthGauge"), "a drive from the last scan keeps its verdict");
  check(text.indexOf("not in the last scan") < 0, "without the note");
`)
}

// Every page has to load its data through NasLoad. Reading the body of a
// plain fetch turns an error reply into "0 critical".
func TestPages_LoadDataThroughNasLoad(t *testing.T) {
	plain := regexp.MustCompile(`fetch\("(/api/v1/[a-z/-]+)[^;]{0,80}?\.json\(\)`)
	for name, page := range allPageTemplates() {
		if name == "settings.html" || name == "login.html" {
			continue // these handle failures themselves
		}
		if !strings.Contains(page, `<script src="/js/charts.js"></script>`) {
			t.Errorf("%s does not include charts.js, which has NasLoad", name)
		}
		for _, m := range plain.FindAllStringSubmatch(page, -1) {
			switch m[1] {
			case "/api/v1/status", "/api/v1/settings":
				// The tab title and the theme: a failure leaves the default.
			default:
				t.Errorf("%s reads %s without checking that it loaded; use NasLoad.json", name, m[1])
			}
		}
	}
}
