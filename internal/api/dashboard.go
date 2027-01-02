package api

// DashboardJS is a shared vanilla JavaScript module that provides the dashboard
// rendering engine for NAS Doctor. It extracts the duplicated inline JavaScript
// from the two dashboard theme templates (midnight, clean) into a single
// reusable module served at /js/dashboard.js.
//
// It exposes a global NasDashboard object with:
//   - NasDashboard.util.*      — shared utility functions (esc, fmtBytes, etc.)
//   - NasDashboard.polling.*   — status polling and snapshot fetching
//   - NasDashboard.sections.*  — per-section HTML renderers
//   - NasDashboard.init(cfg)   — initializer that wires everything together
//
// Each theme template only needs to include this script and call NasDashboard.init()
// with a theme config object. The theme template retains its own HTML structure and CSS.
var DashboardJS = `
(function(){
"use strict";

/* ================================================================
   NasDashboard — Shared dashboard rendering engine
   ================================================================ */

/* ── Utilities ─────────────────────────────────────────────────── */
var util = {};

/* Escapes text for element content and for attribute values in either
   quote style. Sections put text the host reports into attributes, such
   as a process's command line in title="...". An unescaped quote there
   would end the value and let the text add attributes of its own. */
util.esc = function(s) {
  if (!s && s !== 0) return "";
  return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;").replace(/'/g, "&#39;");
};

util.fmtBytes = function(b) {
  if (!b || b <= 0) return "0 B";
  var units = ["B", "KB", "MB", "GB", "TB"];
  var i = 0;
  while (b >= 1024 && i < units.length - 1) { b /= 1024; i++; }
  return b.toFixed(i === 0 ? 0 : 1) + " " + units[i];
};

util.fmtUptime = function(s) {
  if (!s) return "N/A";
  if (typeof s === "string") return s;
  var days = Math.floor(s / 86400);
  var hours = Math.floor((s % 86400) / 3600);
  if (days > 0) return days + "d " + hours + "h";
  var mins = Math.floor((s % 3600) / 60);
  return hours + "h " + mins + "m";
};

util.fmtPercent = function(n) {
  if (n == null) return "0%";
  return n.toFixed(1) + "%";
};

util.fmtGB = function(gb) {
  if (!gb) return "0 GB";
  if (gb >= 1000) return (gb / 1000).toFixed(1) + " TB";
  return gb.toFixed(0) + " GB";
};

util.fetchJSON = function(url) {
  return fetch(url).then(function(r) {
    if (!r.ok) throw new Error(r.status + " " + r.statusText);
    return r.json();
  });
};

/* Issue #290 (Slice A of #261): relative-time helper used by the
   speed-test card's "Last test: X ago" caption. Returns one of:
     "just now"       — under 5s
     "Ns ago"         — under 1 minute
     "Nm ago"         — under 1 hour
     "Nh ago"         — under 1 day
     "Nd ago"         — under 30 days
     ">1mo ago"       — anything older
     ""               — invalid / missing input (caption suppressed)

   Mirrors the formatting bucketing used by the dashboard's
   refresh-ago indicator (see the setInterval block at the bottom of
   this file) so visual cadence stays consistent across the page.
   Accepts ISO-8601 / RFC3339 strings or millisecond Date values. */
util.relativeTimeAgo = function(when) {
  if (!when) return "";
  var ms;
  if (typeof when === "number") {
    ms = when;
  } else {
    ms = new Date(when).getTime();
  }
  if (!ms || isNaN(ms)) return "";
  var secs = Math.round((Date.now() - ms) / 1000);
  if (secs < 0) secs = 0;
  if (secs < 5) return "just now";
  if (secs < 60) return secs + "s ago";
  if (secs < 3600) return Math.floor(secs / 60) + "m ago";
  if (secs < 86400) return Math.floor(secs / 3600) + "h ago";
  var days = Math.floor(secs / 86400);
  if (days < 30) return days + "d ago";
  return ">1mo ago";
};

util.colorForPct = function(pct) {
  if (pct >= 90) return "var(--red)";
  if (pct >= 75) return "var(--amber)";
  return "var(--green)";
};

util.classForPct = function(pct) {
  if (pct >= 90) return "text-red";
  if (pct >= 75) return "text-amber";
  return "text-green";
};

/* Issue #269 — colour mapping for CPU and mainboard temperature
   gauges in the dashboard header. Thresholds:
       <  60 deg C : green   (cool)
     60-75 deg C : amber   (warm)
       >  75 deg C : red     (hot)
   Reuses the existing text-red/text-amber/text-green classes that
   are inlined in BOTH theme templates (midnight.html L240 and
   clean.html L283-285). No new CSS class added — theme-template
   parity is automatic. */
util.classForTemp = function(degC) {
  if (degC > 75) return "text-red";
  if (degC >= 60) return "text-amber";
  return "text-green";
};

util.severityClass = function(sev) {
  if (sev === "critical") return "td-crit";
  if (sev === "warning") return "td-warn";
  if (sev === "info") return "text-brand";
  return "td-healthy";
};

/* Maps a service-check type string (http / tcp / dns / ping / smb /
   nfs / speed / traceroute) to its CSS pill class. Must stay in sync
   with serviceTypePillClass in settings.html and pillClass in
   service_checks.html. The cross-file agreement is enforced by
   TestServiceCheckPillHelpers_AgreeAcrossTemplates. */
util.pillClass = function(t) {
  var type = (t || "").toLowerCase();
  if (type === "http") return "pill-http";
  if (type === "tcp") return "pill-tcp";
  if (type === "dns") return "pill-dns";
  if (type === "ping") return "pill-ping";
  if (type === "smb") return "pill-smb";
  if (type === "nfs") return "pill-nfs";
  if (type === "speed") return "pill-speed";
  if (type === "traceroute") return "pill-trace";
  return "pill-http";
};

/* What the health pill says. Only a finished scan can call a server
   healthy. Before the first one, and when the status can't be loaded, the
   level is "unknown". */
util.health = function(st) {
  var level = st && st.overall_health;
  if (level) return { level: level, label: level.charAt(0).toUpperCase() + level.slice(1) };
  if (st && st.scan_running) return { level: "unknown", label: "First scan running" };
  if (st && !st.last_scan) return { level: "unknown", label: "Not scanned yet" };
  return { level: "unknown", label: "Unknown" };
};

/* Issue #227 — render a prominent warning banner when the server
   reports that /data is not a real bind-mount. The server sets
   data_ephemeral=true on /api/v1/status when /data shares a device
   id with /, which means the SQLite DB lives on the container's
   overlay fs and is silently wiped on every container recreation.

   The banner's CSS hook (class=ephemeral-data-banner plus the
   data-ephemeral-banner data-attribute) is referenced by a paired
   test (TestThemeTemplates_StyleEphemeralBanner) that enforces both
   dashboard theme templates inline matching CSS rules. Dashboard
   theme templates do NOT link /css/shared.css, so the rule MUST be
   inlined in each theme — AGENTS.md calls this the two-axis test
   pattern. */
util.ephemeralDataBanner = function(st) {
  if (!st || !st.data_ephemeral) return "";
  var h = "";
  h += '<div class="ephemeral-data-banner fade-in" data-ephemeral-banner role="alert">';
  h += '<strong>&#9888; /data is not a persistent bind-mount.</strong> ';
  h += 'History, settings, and the SQLite database will be lost on every container recreation. ';
  h += 'Map a host path (e.g. <code>/mnt/user/appdata/nas-doctor</code>) to <code>/data</code> in your container configuration. ';
  h += '<a href="https://github.com/mcdays94/nas-doctor#quick-start" target="_blank" rel="noopener">See the README for bind-mount setup &rarr;</a>';
  h += '</div>';
  return h;
};

/* Sign-in notice. /api/v1/status sets access_notice=true on an install
   whose API key predates sign-in: the key still guards only the status
   API, exactly as before, and the dashboard stays open. Upgrading changes
   nothing for such an install, so this is how its owner learns that the
   option exists. Shown until dismissed; the choice is stored server-side.

   Like the banner above, the CSS (class=access-notice-banner) is inlined
   in both theme templates; TestThemeTemplates_StyleAccessNotice pins it. */
util.accessNoticeBanner = function(st) {
  if (!st || !st.access_notice) return "";
  var h = "";
  h += '<div class="access-notice-banner fade-in" data-access-notice role="status">';
  h += '<div><strong>Sign-in is now available.</strong> ';
  h += 'Nothing has changed for this NAS Doctor: its API key is still only asked of scripts and other instances reading the status API, ';
  h += 'and the dashboard and Settings are open to anyone who can reach this address. ';
  h += 'You can choose to ask for the key everywhere.</div>';
  h += '<div class="access-notice-actions">';
  h += '<a href="/settings#card-apikey">Review in Settings</a>';
  h += '<button type="button" onclick="NasDashboard.util.dismissAccessNotice(this)">Dismiss</button>';
  h += '</div></div>';
  return h;
};

util.dismissAccessNotice = function(btn) {
  if (_statusData) _statusData.access_notice = false;
  var el = btn;
  while (el && !(el.getAttribute && el.getAttribute("data-access-notice") !== null)) el = el.parentNode;
  if (el && el.parentNode) el.parentNode.removeChild(el);
  fetch("/api/v1/access/dismiss-notice", { method: "POST", headers: { "X-Requested-With": "nas-doctor" } }).catch(function() {});
};

/* ── Polling ───────────────────────────────────────────────────── */
var polling = {};
var _pollTimer = null;
var _statusData = null;
var _snapshotData = null;
var _scanInProgress = false;
var _lastScanTime = null;
var _wasScanRunning = false;
var _loadFailed = false;
var _lastFetchTime = 0;
var _chartRange = 1;
var _renderFn = null;
var _onRenderComplete = null;
var POLL_MS = 60000;
var SCAN_POLL_MS = 15000;

polling.statusData = function() { return _statusData; };
polling.snapshotData = function() { return _snapshotData; };
polling.scanInProgress = function() { return _scanInProgress; };
polling.chartRange = function() { return _chartRange; };
polling.setChartRange = function(h) { _chartRange = h; };
polling.lastFetchTime = function() { return _lastFetchTime; };

/* NasLoad lives in charts.js and tells the reader when a load fails. */
function loadStatus() {
  return (window.NasLoad ? NasLoad.json : util.fetchJSON)("/api/v1/status");
}
function loadSnapshot() {
  return (window.NasLoad ? NasLoad.json : util.fetchJSON)("/api/v1/snapshot/latest", { missing: true })
    .then(function(snap) { _snapshotData = snap; });
}

/* Takes in a status reply, and polls faster while a scan runs. Returns true
   when a scan started or stopped. */
function takeStatus(d) {
  var running = !!d.scan_running;
  var toggled = running !== _wasScanRunning;
  _statusData = d;
  _lastScanTime = d.last_scan || null;
  _wasScanRunning = _scanInProgress = running;
  if (toggled && _pollTimer) polling._startPoll();
  return toggled;
}

polling._pollStatus = function() {
  _lastFetchTime = Date.now();
  if (_loadFailed) { polling.loadAll(true); return; }
  loadStatus().then(function(d) {
    /* No snapshot yet: the first scan has just finished. */
    var newScan = d.last_scan && (d.last_scan !== _lastScanTime || !_snapshotData);
    var toggled = takeStatus(d);
    if (newScan) return loadSnapshot().then(function() { if (_renderFn) _renderFn(); });
    if (toggled && _renderFn) _renderFn();
  }).catch(function() { _loadFailed = true; });
};

polling._startPoll = function() {
  if (_pollTimer) clearInterval(_pollTimer);
  var ms = _wasScanRunning ? SCAN_POLL_MS : POLL_MS;
  _pollTimer = setInterval(polling._pollStatus, ms);
};

/* What fails to load keeps its last value: old numbers with a notice beat
   no numbers, which look like a healthy server. quiet leaves the page alone
   when nothing new came in. */
polling.loadAll = function(quiet) {
  var ok = function() { return true; }, failed = function() { return false; };
  return Promise.all([
    loadStatus().then(takeStatus).then(ok, failed),
    loadSnapshot().then(ok, failed)
  ]).then(function(loaded) {
    _loadFailed = !(loaded[0] && loaded[1]);
    if (_renderFn && (!quiet || loaded[0] || loaded[1])) _renderFn();
    _lastFetchTime = Date.now();
    var dot = document.getElementById("refresh-dot");
    if (dot) {
      dot.classList.remove("pulse");
      void dot.offsetWidth;
      dot.classList.add("pulse");
    }
  });
};

polling.triggerScan = function() {
  if (_scanInProgress) return;
  _scanInProgress = true;
  if (_renderFn) _renderFn();
  fetch("/api/v1/scan", { method: "POST", headers: { "X-Requested-With": "nas-doctor" } })
    .then(function(r) { return r.json(); })
    .then(function() {
      setTimeout(function() {
        _scanInProgress = false;
        polling.loadAll();
      }, 5000);
    })
    .catch(function() {
      _scanInProgress = false;
      if (_renderFn) _renderFn();
    });
};

polling.saveChartRange = function(hours) {
  _chartRange = hours;
  fetch("/api/v1/settings/chart-range", { method: "PUT", headers: {"Content-Type":"application/json"}, body: JSON.stringify({hours: hours}) }).catch(function() {});
};

/* ── Section Renderers ─────────────────────────────────────────── */
var sections = {};

/* Helper: render a container metrics card */
sections._renderContainerCard = function(cm, idx) {
  var esc = util.esc;
  var fmtBytes = util.fmtBytes;
  var h = '';
  var cpuClass = cm.cpu_percent > 200 ? 'td-crit' : cm.cpu_percent > 80 ? 'td-warn' : 'td-healthy';
  var memClass = cm.mem_percent > 95 ? 'td-crit' : cm.mem_percent > 80 ? 'td-warn' : 'td-healthy';
  h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;margin-bottom:6px">';
  h += '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">';
  h += '<span style="font-weight:600;font-size:13px;color:var(--text-primary)">' + esc(cm.name) + '</span>';
  h += '<span style="font-size:11px;color:var(--text-quaternary);max-width:140px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">' + esc(cm.image) + '</span>';
  h += '</div>';
  h += '<div style="display:flex;gap:16px;font-size:12px;color:var(--text-tertiary);flex-wrap:wrap;margin-bottom:8px">';
  h += '<span class="' + cpuClass + '">CPU: <strong>' + (cm.cpu_percent || 0).toFixed(1) + '%</strong></span>';
  h += '<span class="' + memClass + '">Mem: <strong>' + (cm.mem_mb || 0).toFixed(0) + ' MB (' + (cm.mem_percent || 0).toFixed(1) + '%)</strong></span>';
  if (cm.net_in_bytes > 0 || cm.net_out_bytes > 0) h += '<span>Net: <strong style="color:var(--text-primary)">' + fmtBytes(cm.net_in_bytes) + ' / ' + fmtBytes(cm.net_out_bytes) + '</strong></span>';
  if (cm.block_read_bytes > 0 || cm.block_write_bytes > 0) h += '<span>Disk: <strong style="color:var(--text-primary)">' + fmtBytes(cm.block_read_bytes) + ' / ' + fmtBytes(cm.block_write_bytes) + '</strong></span>';
  h += '</div>';
  h += '<canvas id="cmetrics-chart-' + idx + '" data-container="' + esc(cm.name) + '" style="width:100%;height:60px"></canvas>';
  h += '</div>';
  return h;
};

/* Helper: render range buttons for chart sections */
sections._rangeButtons = function(cls, onclickFn, chartRange) {
  var h = '<div class="' + cls + '-range-btns" style="display:flex;gap:4px">';
  var ranges = [{h:1,l:"1H"},{h:24,l:"1D"},{h:168,l:"1W"}];
  for (var i = 0; i < ranges.length; i++) {
    var rr = ranges[i];
    var active = chartRange === rr.h;
    h += '<button class="' + cls + '-range-btn' + (active ? ' active' : '') + '" data-hours="' + rr.h + '" onclick="' + onclickFn + '(' + rr.h + ',true)" style="font-size:10px;padding:2px 8px;border-radius:4px;border:1px solid var(--border);background:' + (active ? 'var(--bg-elevated)' : 'transparent') + ';color:' + (active ? 'var(--text-secondary)' : 'var(--text-tertiary)') + ';cursor:pointer">' + rr.l + '</button>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Findings ───────────────────────────────────────── */
sections.findings = function(sn, st) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="findings">';
  var findings = sn ? (sn.findings || []) : [];
  h += '<div class="section-title">Findings' + (sn ? ' (' + findings.length + ')' : '') + '</div>';
  if (!sn) {
    var why = "Not scanned yet. Run a scan to check this server.";
    if (!st || st.last_scan) why = "The findings could not be loaded.";
    else if (st.scan_running) why = "The first scan is running. What it finds will show up here.";
    h += '<div class="empty">' + why + '</div>';
  } else if (findings.length === 0) {
    h += '<div class="empty"><div class="empty-icon">&#9989;</div>The last scan found no problems.</div>';
  } else {
    var dismissed = (st && st.dismissed_findings) ? st.dismissed_findings : [];
    var visibleFindings = findings.filter(function(f) { return dismissed.indexOf(f.title) === -1; });
    var sortPref = (window.NasSort ? NasSort.getPrefs().findings : null) || "severity";
    if (window.NasSort) NasSort.sortFindings(visibleFindings, sortPref);
    else visibleFindings.sort(function(a, b) { return ({ critical:1,warning:2,info:3,ok:4 }[a.severity]||9) - ({ critical:1,warning:2,info:3,ok:4 }[b.severity]||9); });

    var sevCounts = { critical: 0, warning: 0, info: 0 };
    for (var fc = 0; fc < visibleFindings.length; fc++) { var sv = visibleFindings[fc].severity; if (sevCounts[sv] !== undefined) sevCounts[sv]++; }
    var activeFilters = window._findingSevFilters || {};
    var hasFilter = activeFilters.critical || activeFilters.warning || activeFilters.info;
    h += '<div style="display:flex;align-items:center;gap:6px;margin-bottom:8px;flex-wrap:wrap">';
    function sevBadge(sev, count, color, bg) {
      if (count === 0) return '';
      var isActive = activeFilters[sev];
      var style = 'font-size:10px;font-weight:600;padding:2px 8px;border-radius:4px;cursor:pointer;transition:all 0.12s;border:1px solid transparent;';
      if (isActive) style += 'color:#fff;background:' + color + ';border-color:' + color + ';';
      else style += 'color:' + color + ';background:' + bg + ';';
      return '<span style="' + style + '" onclick="window._toggleSevFilter(\'' + sev + '\')">' + count + ' ' + sev + '</span>';
    }
    h += sevBadge('critical', sevCounts.critical, 'var(--red)', 'var(--red-bg)');
    h += sevBadge('warning', sevCounts.warning, 'var(--amber)', 'var(--amber-bg)');
    h += sevBadge('info', sevCounts.info, 'var(--accent)', 'rgba(94,106,210,0.1)');
    if (hasFilter) h += '<span style="font-size:10px;color:var(--text-quaternary);cursor:pointer;padding:2px 6px" onclick="window._clearSevFilters()">&times; Clear</span>';
    h += '<div id="findings-sort-mount" style="margin-left:auto"></div>';
    h += '</div>';
    if (hasFilter) {
      visibleFindings = visibleFindings.filter(function(f) { return activeFilters[f.severity]; });
    }
    h += '<div class="findings-list">';
    for (var fi = 0; fi < visibleFindings.length; fi++) {
      var f = visibleFindings[fi];
      var sev = esc(f.severity);
      h += '<div class="finding finding-' + sev + '" onclick="window._toggleFinding(this)">';
      h += '<div style="display:flex;align-items:center;gap:6px;margin-bottom:2px">';
      h += '<span class="sev-dot sev-dot-' + sev + '"></span>';
      h += '<span class="finding-tag sev-' + sev + '">' + sev + '</span>';
      h += '<span class="finding-title">' + esc(f.title) + '</span>';
      h += '</div>';
      h += '<div class="finding-expandable">';
      h += '<div class="finding-details">';
      h += '<div class="finding-desc">' + esc(f.description) + '</div>';
      if (f.evidence && f.evidence.length > 0) {
        h += '<div class="finding-detail-row"><div class="finding-detail-label">Evidence</div><div class="finding-detail-value"><ul class="finding-evidence-list">';
        for (var ei = 0; ei < f.evidence.length; ei++) {
          h += '<li>' + esc(f.evidence[ei]) + '</li>';
        }
        h += '</ul></div></div>';
      }
      if (f.action) h += '<div class="finding-detail-row"><div class="finding-detail-label">Action</div><div class="finding-detail-value val-accent">' + esc(f.action) + '</div></div>';
      if (f.impact) h += '<div class="finding-detail-row"><div class="finding-detail-label">Impact</div><div class="finding-detail-value val-italic">' + esc(f.impact) + '</div></div>';
      h += '<div class="finding-meta">';
      if (f.detected_at) h += '<span><strong>Detected:</strong> ' + new Date(f.detected_at).toLocaleString() + '</span>';
      if (f.priority) h += '<span><strong>Priority:</strong> ' + esc(f.priority) + '</span>';
      if (f.cost) h += '<span><strong>Cost:</strong> ' + esc(f.cost) + '</span>';
      if (f.category) h += '<span><strong>Category:</strong> ' + esc(f.category) + '</span>';
      /* JSON.stringify makes the title a JS string literal for the
         onclick, and esc() makes that literal safe in the attribute. */
      h += '<span style="margin-left:auto"><a href="#" onclick="event.stopPropagation();window._dismissFinding(' + esc(JSON.stringify(f.title || '')) + ');return false" style="font-size:11px;color:var(--text-quaternary);text-decoration:none">Dismiss</a></span>';
      h += '</div>';
      h += '</div>';
      h += '</div>';
      h += '</div>';
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Drives ─────────────────────────────────────────── */
sections.drives = function(sn, st) {
  var esc = util.esc;
  var colorForPct = util.colorForPct;
  var h = '';
  h += '<div class="section-block" data-section="drives">';
  var smart = sn ? (sn.smart || []) : [];
  var disks = sn ? (sn.disks || []) : [];
  /* Issue #324: drives that were in standby during the most recent SMART
     scan are reported in snap.smart_standby_devices. Those that were read
     before are in snap.smart too, with their last reading. Render the rest
     as placeholder rows below the active drives so the user sees the full
     drive count and an explanation of why no SMART data is shown. */
  var standbyDevices = sn ? (sn.smart_standby_devices || []).filter(function(dev) {
    return !smart.some(function(d) { return d.device === dev; });
  }) : [];
  if (smart.length > 0 || disks.length > 0 || standbyDevices.length > 0) {
    h += '<div>';
    var healthOk = 0, healthWarn = 0, healthCrit = 0;
    for (var hc = 0; hc < smart.length; hc++) {
      var hd = smart[hc];
      if (!hd.health_passed || NasDrive.silent(hd)) healthCrit++;
      else if (hd.data_available === false || (hd.unread && hd.unread.state === "no_access")) healthWarn++;
      else if ((!hd.unread && (hd.temperature_c || 0) >= 50) || hd.reallocated_sectors > 0 || hd.pending_sectors > 0) healthWarn++;
      else healthOk++;
    }
    h += '<div class="section-title" style="display:flex;align-items:center;gap:12px">Drives (' + ((smart.length + standbyDevices.length) || disks.length) + ')';
    h += '<span class="health-summary" style="display:inline-flex;gap:8px;font-size:11px;color:var(--text-quaternary);font-weight:400;text-transform:none;letter-spacing:0">';
    if (healthOk > 0) h += '<span style="display:flex;align-items:center;gap:3px"><span style="width:6px;height:6px;border-radius:50%;background:var(--green)"></span>' + healthOk + ' ok</span>';
    if (healthWarn > 0) h += '<span style="display:flex;align-items:center;gap:3px"><span style="width:6px;height:6px;border-radius:50%;background:var(--amber)"></span>' + healthWarn + ' warn</span>';
    if (healthCrit > 0) h += '<span style="display:flex;align-items:center;gap:3px"><span style="width:6px;height:6px;border-radius:50%;background:var(--red)"></span>' + healthCrit + ' fail</span>';
    h += '</span></div>';

    var driveSortPref = (window.NasSort ? NasSort.getPrefs().drives : null) || "device";
    if (window.NasSort) NasSort.sortDrives(smart, driveSortPref);
    h += '<div id="drives-sort-mount" style="margin-bottom:8px"></div>';

    var slotToDrive = {};
    if (smart && smart.length) {
      for (var si2 = 0; si2 < smart.length; si2++) {
        var sd = smart[si2];
        if (sd.array_slot) slotToDrive[sd.array_slot] = sd;
      }
    }
    var deviceToStorage = {};
    for (var dm = 0; dm < disks.length; dm++) {
      var dmp = disks[dm].mount_point || "";
      if (dmp.indexOf("/mnt/disk") === 0) {
        var sn2 = dmp.replace("/mnt/disk", "");
        var sdx = slotToDrive["disk" + sn2];
        if (sdx) deviceToStorage[sdx.device] = disks[dm];
      } else if (dmp.indexOf("/mnt/cache") === 0 && slotToDrive["cache"]) {
        deviceToStorage[slotToDrive["cache"].device] = disks[dm];
      } else if (dmp.indexOf("/volume") === 0) {
        for (var sx = 0; sx < smart.length; sx++) {
          if (!deviceToStorage[smart[sx].device] && Math.abs((smart[sx].size_gb || 0) - (disks[dm].total_gb || 0)) < 100) {
            deviceToStorage[smart[sx].device] = disks[dm];
            break;
          }
        }
      }
    }

    var mergedView = (st && st.sections && st.sections.merged_drives);

    if (smart.length > 0) {
      for (var si = 0; si < smart.length; si++) {
        var s = smart[si];
        var noData = s.data_available === false;
        var unread = NasDrive.state(s); /* its numbers are from its last reading */
        var healthDot = noData ? "unknown" : (s.health_passed ? "running" : "exited");
        if (unread) healthDot = unread.tone === "crit" || !s.health_passed ? "exited" : "unknown";
        var noTemp = noData || unread;
        var tempClass = noTemp ? "td-unknown" : ((s.temperature_c || 0) >= 55 ? "td-crit" : (s.temperature_c || 0) >= 45 ? "td-warn" : "td-healthy");
        var sizeStr = s.size_gb >= 1000 ? (s.size_gb / 1000).toFixed(1) + ' TB' : (s.size_gb || 0).toFixed(0) + ' GB';
        var ageStr = noData ? '\u2014' : (s.power_on_hours > 8766 ? (s.power_on_hours / 8766).toFixed(1) + 'y' : (s.power_on_hours || 0).toLocaleString() + 'h');
        var slotLabel = s.array_slot || '';

        h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:10px 12px;margin-bottom:6px;cursor:pointer" data-href="' + esc('/disk/' + encodeURIComponent(s.serial || '')) + '" onclick="window.location=this.dataset.href">';
        h += '<div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">';
        h += '<span class="status-dot ' + healthDot + '"></span>';
        h += '<span style="font-weight:600;font-size:13px;min-width:55px">' + esc(s.device) + '</span>';
        if (slotLabel) h += '<span style="font-size:11px;color:var(--text-quaternary);background:var(--bg-elevated);padding:1px 6px;border-radius:4px">' + esc(slotLabel) + '</span>';
        h += '<span style="font-size:12px;color:var(--text-tertiary);flex:1;min-width:48px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">' + esc(s.model) + '</span>';
        h += '<span style="font-size:12px;color:var(--text-tertiary)">' + sizeStr + '</span>';
        h += '<span class="' + tempClass + '" style="font-size:12px;font-weight:600">' + (noTemp ? '\u2014' : ((s.temperature_c || 0) + '&deg;C')) + '</span>';
        h += '<span style="font-size:11px;color:var(--text-quaternary)">' + ageStr + '</span>';
        h += '<canvas id="spark-temp-' + si + '" width="60" height="20" style="flex-shrink:0"></canvas>';
        if (unread) {
          var unreadColor = unread.tone === "crit" ? 'color:var(--red);background:rgba(220,38,38,0.1)' :
            unread.tone === "warn" ? 'color:var(--amber);background:rgba(217,119,6,0.1)' :
            'color:var(--text-tertiary);background:var(--bg-elevated)';
          h += '<span style="font-size:10px;font-weight:600;' + unreadColor + ';padding:1px 6px;border-radius:9999px">' + unread.tag + '</span>';
        }
        if (noData) h += '<span style="font-size:10px;font-weight:600;color:var(--amber);background:rgba(217,119,6,0.1);padding:1px 6px;border-radius:9999px">NO DATA</span>';
        else if (!s.health_passed) h += '<span style="font-size:10px;font-weight:600;color:var(--red);background:rgba(220,38,38,0.1);padding:1px 6px;border-radius:9999px">FAILED</span>';
        if (s.reallocated_sectors > 0) h += '<span style="font-size:10px;color:var(--amber);background:rgba(217,119,6,0.1);padding:1px 6px;border-radius:9999px">' + s.reallocated_sectors + ' realloc</span>';
        if (s.pending_sectors > 0) h += '<span style="font-size:10px;color:var(--red);background:rgba(220,38,38,0.1);padding:1px 6px;border-radius:9999px">' + s.pending_sectors + ' pending</span>';
        if (s.udma_crc_errors > 0) h += '<span style="font-size:10px;color:var(--amber);background:rgba(217,119,6,0.1);padding:1px 6px;border-radius:9999px">' + s.udma_crc_errors + ' CRC</span>';
        h += '</div>';

        if (mergedView && deviceToStorage[s.device]) {
          var mdk = deviceToStorage[s.device];
          var mpct = mdk.used_percent || 0;
          h += '<div style="margin-top:6px;display:flex;align-items:center;gap:8px">';
          h += '<div style="flex:1"><div class="disk-bar-bg" style="height:4px"><div class="disk-bar-fill" style="height:4px;width:' + mpct.toFixed(1) + '%;background:' + colorForPct(mpct) + '"></div></div></div>';
          h += '<span style="font-size:11px;color:var(--text-quaternary);white-space:nowrap">' + (mdk.used_gb || 0).toFixed(0) + '/' + (mdk.total_gb || 0).toFixed(0) + ' GB (' + mpct.toFixed(0) + '%)</span>';
          h += '</div>';
        }

        h += '</div>';
      }
    }

    /* Issue #324: render placeholder rows for drives currently in standby.
       Below the active-drive rows but above the storage list, since
       standby drives are physical drives without SMART data, not storage
       mount points. Visually de-emphasised (opacity, no temp/sparkline)
       so users can scan past them when triaging real-drive issues. */
    for (var stbI = 0; stbI < standbyDevices.length; stbI++) {
      var stbDev = standbyDevices[stbI];
      h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:10px 12px;margin-bottom:6px;opacity:0.65">';
      h += '<div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">';
      h += '<span class="status-dot unknown"></span>';
      h += '<span style="font-weight:600;font-size:13px;min-width:55px">' + esc(stbDev) + '</span>';
      h += '<span style="font-size:11px;color:var(--text-quaternary);background:var(--bg-elevated);padding:1px 6px;border-radius:4px">standby</span>';
      h += '<span style="font-size:12px;color:var(--text-tertiary);flex:1">No SMART data: drive is in standby and <a href="/settings#card-advanced" style="color:var(--accent)">Wake drives for SMART check</a> is off.</span>';
      h += '</div>';
      h += '</div>';
    }

    var usedInMerge = {};
    if (mergedView) {
      for (var mk in deviceToStorage) { usedInMerge[deviceToStorage[mk].mount_point] = true; }
    }
    var unmatchedDisks = disks.filter(function(d) { return !mergedView || !usedInMerge[d.mount_point]; });
    if (unmatchedDisks.length > 0) {
      h += '<div style="margin-top:10px;font-size:11px;color:var(--text-quaternary);text-transform:uppercase;letter-spacing:0.5px;margin-bottom:4px">Storage</div>';
      for (var di = 0; di < unmatchedDisks.length; di++) {
        var dk = unmatchedDisks[di];
        var pct = dk.used_percent || 0;
        var storageLabel = esc(dk.label || dk.mount_point);
        var mp = dk.mount_point || "";
        if (mp.indexOf("/mnt/disk") === 0) {
          var slotNum = mp.replace("/mnt/disk", "");
          var slotDrive = slotToDrive["disk" + slotNum];
          if (slotDrive) storageLabel = esc(slotDrive.device || "") + " \u2014 " + esc(slotDrive.model || "");
        } else if (mp.indexOf("/mnt/cache") === 0 && slotToDrive["cache"]) {
          var cacheDrive = slotToDrive["cache"];
          storageLabel = esc(cacheDrive.device || "") + " \u2014 " + esc(cacheDrive.model || "");
        }
        h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:8px 12px;margin-bottom:4px">';
        h += '<div style="display:flex;justify-content:space-between;font-size:12px;margin-bottom:2px">';
        h += '<span style="font-weight:500">' + storageLabel + '</span>';
        h += '<span style="color:var(--text-tertiary)">' + (dk.used_gb || 0).toFixed(0) + ' / ' + (dk.total_gb || 0).toFixed(0) + ' GB (' + pct.toFixed(0) + '%)</span>';
        h += '</div>';
        h += '<div class="disk-bar-bg" style="height:4px"><div class="disk-bar-fill" style="height:4px;width:' + pct.toFixed(1) + '%;background:' + colorForPct(pct) + '"></div></div>';
        h += '</div>';
      }
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Docker ─────────────────────────────────────────── */
sections.docker = function(sn, st) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="docker">';
  var docker = sn ? sn.docker : null;
  var mergedContainers = (st && st.sections && st.sections.merged_containers);
  if (docker && docker.available && docker.containers && docker.containers.length > 0) {
    var containers = docker.containers;
    var runningCsMerged = containers.filter(function(c) { return c.state === "running"; });
    var stoppedCs = containers.filter(function(c) { return c.state !== "running"; });
    /* Header count string — when hidden_count > 0 show "(N shown, M hidden)"
       so the user knows the Advanced-settings filter is in effect (#204). */
    var hiddenCount = (docker.hidden_count || 0);
    var countStr = hiddenCount > 0
      ? (containers.length + ' shown, ' + hiddenCount + ' hidden')
      : String(containers.length);
    h += '<div>';
    if (mergedContainers && runningCsMerged.length > 0) {
      h += '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between">Docker Containers (' + countStr + ')';
      h += sections._rangeButtons("cmetrics", "loadContainerChart", _chartRange);
      h += '</div>';
      for (var cmi = 0; cmi < runningCsMerged.length; cmi++) {
        h += sections._renderContainerCard(runningCsMerged[cmi], cmi);
      }
      if (stoppedCs.length > 0) {
        h += '<div style="font-size:11px;color:var(--text-quaternary);margin-top:8px">' + stoppedCs.length + ' stopped: ';
        h += stoppedCs.map(function(c) { return esc(c.name); }).join(', ');
        h += '</div>';
      }
    } else {
      h += '<div class="section-title">Docker Containers (' + countStr + ')</div>';
      h += '<div class="table-wrap">';
      h += '<table><thead><tr>';
      h += '<th>Name</th><th>Image</th><th>Status</th><th>CPU</th><th>Memory</th><th>Uptime</th>';
      h += '</tr></thead><tbody>';
      for (var ci = 0; ci < containers.length; ci++) {
        var c = containers[ci];
        var stateClass = c.state === "running" ? "running" : (c.state === "paused" ? "paused" : "exited");
        h += '<tr>';
        h += '<td><span class="status-dot ' + stateClass + '"></span>' + esc(c.name) + '</td>';
        h += '<td style="color:var(--text-quaternary);max-width:140px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">' + esc(c.image) + '</td>';
        h += '<td>' + esc(c.status) + '</td>';
        h += '<td>' + (c.cpu_percent || 0).toFixed(1) + '%</td>';
        h += '<td>' + (c.mem_mb || 0).toFixed(0) + ' MB (' + (c.mem_percent || 0).toFixed(1) + '%)</td>';
        h += '<td>' + esc(c.uptime || "N/A") + '</td>';
        h += '</tr>';
      }
      h += '</tbody></table></div>';
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Container Metrics (standalone) ─────────────────── */
sections.containerMetrics = function(sn, st) {
  var h = '';
  h += '<div class="section-block" data-section="container_metrics">';
  var mergedContainers = (st && st.sections && st.sections.merged_containers);
  if (!mergedContainers) {
    var dockerInfo = sn ? sn.docker : null;
    if (dockerInfo && dockerInfo.available && dockerInfo.containers) {
      var runningCs = dockerInfo.containers.filter(function(c) { return c.state === "running"; });
      if (runningCs.length > 0) {
        h += '<div>';
        h += '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between">Container Metrics (' + runningCs.length + ')';
        h += sections._rangeButtons("cmetrics", "loadContainerChart", _chartRange);
        h += '</div>';
        for (var cmi2 = 0; cmi2 < runningCs.length; cmi2++) {
          h += sections._renderContainerCard(runningCs[cmi2], cmi2);
        }
        h += '</div>';
      }
    }
  }
  h += '</div>';
  return h;
};

/* ── Section: ZFS ────────────────────────────────────────────── */
sections.zfs = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="zfs">';
  var zfs = sn ? sn.zfs : null;
  if (zfs && zfs.available && zfs.pools && zfs.pools.length > 0) {
    h += '<div>';
    h += '<div class="section-title">ZFS Pools</div>';
    for (var zi = 0; zi < zfs.pools.length; zi++) {
      var zp = zfs.pools[zi];
      var poolStateClass = zp.state === "ONLINE" ? "td-healthy" : zp.state === "DEGRADED" ? "td-warn" : "td-crit";
      h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;margin-bottom:8px">';
      h += '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:8px">';
      h += '<span style="font-weight:600;font-size:13px;color:var(--text-primary)">' + esc(zp.name) + '</span>';
      h += '<span class="' + poolStateClass + '" style="font-weight:600;font-size:11px;text-transform:uppercase">' + esc(zp.state) + '</span>';
      h += '</div>';
      h += '<div style="font-size:12px;color:var(--text-tertiary);margin-bottom:6px">';
      h += esc((zp.used_gb || 0).toFixed(0)) + ' / ' + esc((zp.total_gb || 0).toFixed(0)) + ' GB (' + (zp.used_percent || 0).toFixed(0) + '%) &middot; Frag: ' + (zp.fragmentation_percent || 0) + '%';
      h += '</div>';
      if (zp.scan_type && zp.scan_type !== "none") {
        h += '<div style="font-size:11px;color:var(--text-quaternary)">Last ' + esc(zp.scan_type) + ': ' + (zp.scan_errors || 0) + ' errors</div>';
      }
      if (zp.vdevs && zp.vdevs.length > 0) {
        h += '<div style="margin-top:8px;font-size:11px;font-family:monospace;color:var(--text-tertiary)">';
        for (var vi = 0; vi < zp.vdevs.length; vi++) {
          var vd = zp.vdevs[vi];
          var vdClass = vd.state === "ONLINE" ? "td-healthy" : vd.state === "DEGRADED" ? "td-warn" : "td-crit";
          h += '<div>' + esc(vd.name) + ' <span class="' + vdClass + '">' + esc(vd.state) + '</span></div>';
          if (vd.children) {
            for (var vci = 0; vci < vd.children.length; vci++) {
              var ch = vd.children[vci];
              var chClass = ch.state === "ONLINE" ? "td-healthy" : ch.state === "DEGRADED" ? "td-warn" : "td-crit";
              h += '<div style="padding-left:16px">' + esc(ch.name) + ' <span class="' + chClass + '">' + esc(ch.state) + '</span></div>';
            }
          }
        }
        h += '</div>';
      }
      h += '</div>';
    }
    if (zfs.arc) {
      h += '<div style="font-size:11px;color:var(--text-quaternary);margin-top:6px">ARC: ' + (zfs.arc.size_mb / 1024).toFixed(1) + ' GB / ' + (zfs.arc.max_size_mb / 1024).toFixed(1) + ' GB &middot; Hit rate: ' + (zfs.arc.hit_rate_percent || 0).toFixed(1) + '%</div>';
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: GPU ────────────────────────────────────────────── */
sections.gpu = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="gpu">';
  var gpuInfo = sn ? sn.gpu : null;
  if (gpuInfo && gpuInfo.available && gpuInfo.gpus && gpuInfo.gpus.length > 0) {
    h += '<div>';
    h += '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between">GPU' + (gpuInfo.gpus.length > 1 ? 's (' + gpuInfo.gpus.length + ')' : '');
    h += sections._rangeButtons("gpu", "loadGPUChart", _chartRange);
    h += '</div>';
    for (var gi = 0; gi < gpuInfo.gpus.length; gi++) {
      var g = gpuInfo.gpus[gi];
      var gName = g.name || (g.vendor + ' GPU ' + g.index);
      var tempClass = g.temperature_c >= 95 ? 'td-crit' : g.temperature_c >= 85 ? 'td-warn' : 'td-healthy';
      h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;margin-bottom:6px">';
      h += '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">';
      h += '<span style="font-weight:600;font-size:13px;color:var(--text-primary)">' + esc(gName) + '</span>';
      h += '<span style="font-size:11px;color:var(--text-quaternary);text-transform:uppercase">' + esc(g.vendor) + (g.driver ? ' \u00b7 ' + esc(g.driver) : '') + '</span>';
      h += '</div>';
      h += '<div style="display:flex;gap:16px;font-size:12px;color:var(--text-tertiary);flex-wrap:wrap;margin-bottom:8px">';
      h += '<span>GPU: <strong style="color:var(--text-primary)">' + (g.usage_percent || 0).toFixed(0) + '%</strong></span>';
      h += '<span class="' + tempClass + '">Temp: <strong>' + (g.temperature_c || 0) + '\u00b0C</strong></span>';
      if (g.mem_total_mb > 0) h += '<span>VRAM: <strong style="color:var(--text-primary)">' + (g.mem_used_mb || 0).toFixed(0) + ' / ' + (g.mem_total_mb || 0).toFixed(0) + ' MB</strong></span>';
      if (g.power_watts > 0) h += '<span>Power: <strong style="color:var(--text-primary)">' + (g.power_watts || 0).toFixed(0) + 'W' + (g.power_max_watts > 0 ? ' / ' + (g.power_max_watts).toFixed(0) + 'W' : '') + '</strong></span>';
      if (g.fan_percent > 0) h += '<span>Fan: ' + (g.fan_percent || 0).toFixed(0) + '%</span>';
      if (g.encoder_percent > 0 || g.decoder_percent > 0) h += '<span>Enc/Dec: ' + (g.encoder_percent || 0).toFixed(0) + '% / ' + (g.decoder_percent || 0).toFixed(0) + '%</span>';
      h += '</div>';
      h += '<canvas id="gpu-chart-' + gi + '" style="width:100%;height:60px"></canvas>';
      h += '</div>';
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: UPS ────────────────────────────────────────────── */
sections.ups = function(sn) {
  var esc = util.esc;
  /* Smartphone-style SVG battery glyph. Outline rect + terminal nub
     on the right + proportional fill rect. Colour-coded per issue
     #235: >50% green, 20-50% amber, <20% red. When charging (on AC,
     i.e. on_battery === false) an amber lightning-bolt is overlaid
     on top of the fill. All styles inline — theme templates
     midnight.html and clean.html do NOT link shared.css, so any
     class-based rule would silently not apply on the dashboard. */
  var batteryIcon = function(pct, charging) {
    var p = Math.max(0, Math.min(100, Number(pct) || 0));
    var fillColor = (p > 50) ? 'var(--green)' : (p >= 20 ? 'var(--amber)' : 'var(--red)');
    // Outline is 21 wide (x=0.5..21.5); inner fill region is 18 wide
    // (x=2..20). 100% pct maps to 18px -- scale factor is 0.18.
    var fillW = (p * 0.18).toFixed(2);
    var svg = '';
    svg += '<svg width="24" height="12" viewBox="0 0 24 12" style="vertical-align:middle;margin-right:4px" aria-hidden="true">';
    svg += '<rect x="0.5" y="0.5" width="21" height="11" rx="1.5" fill="none" stroke="currentColor" stroke-width="1"/>';
    svg += '<rect x="22" y="3.5" width="2" height="5" rx="0.5" fill="currentColor"/>';
    svg += '<rect x="2" y="2" width="' + fillW + '" height="8" fill="' + fillColor + '"/>';
    if (charging) {
      // Simple lightning-bolt glyph centred inside the outline.
      svg += '<path d="M12 2 L8 7 L11 7 L10 10 L14 5 L11 5 Z" fill="rgba(251,191,36,0.95)" stroke="rgba(0,0,0,0.4)" stroke-width="0.3"/>';
    }
    svg += '</svg>';
    return svg;
  };
  var h = '';
  h += '<div class="section-block" data-section="ups">';
  var ups = sn ? sn.ups : null;
  if (ups && ups.available) {
    h += '<div>';
    h += '<div class="section-title">UPS / Power</div>';
    var upsStateClass = ups.on_battery ? "td-crit" : "td-healthy";
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px">';
    h += '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">';
    h += '<span style="font-weight:600;font-size:13px;color:var(--text-primary)">' + esc(ups.name || ups.model) + '</span>';
    h += '<span class="' + upsStateClass + '" style="font-weight:600;font-size:11px;text-transform:uppercase">' + esc(ups.status_human) + '</span>';
    h += '</div>';
    h += '<div style="display:flex;gap:16px;font-size:12px;color:var(--text-tertiary);flex-wrap:wrap">';
    h += '<span style="display:inline-flex;align-items:center">' + batteryIcon(ups.battery_percent || 0, !ups.on_battery) + 'Battery: <strong style="color:var(--text-primary);margin-left:3px">' + (ups.battery_percent || 0).toFixed(0) + '%</strong></span>';
    h += '<span>Load: <strong style="color:var(--text-primary)">' + (ups.load_percent || 0).toFixed(0) + '%</strong></span>';
    h += '<span>Runtime: <strong style="color:var(--text-primary)">' + (ups.runtime_minutes || 0).toFixed(0) + ' min</strong></span>';
    if (ups.wattage_watts > 0) h += '<span>Power: <strong style="color:var(--text-primary)">' + (ups.wattage_watts || 0).toFixed(0) + 'W / ' + (ups.nominal_watts || 0).toFixed(0) + 'W</strong></span>';
    if (ups.input_voltage > 0) h += '<span>Input: ' + (ups.input_voltage || 0).toFixed(0) + 'V</span>';
    h += '</div>';
    if (ups.last_transfer) h += '<div style="font-size:11px;color:var(--text-quaternary);margin-top:4px">Last transfer: ' + esc(ups.last_transfer) + '</div>';
    h += '</div>';
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Backup ─────────────────────────────────────────── */
sections.backup = function(sn, st) {
  var esc = util.esc;
  var fmtBytes = util.fmtBytes;
  var h = '';
  h += '<div class="section-block" data-section="backup">';
  var backup = sn ? sn.backup : null;
  /* Awaiting-first-scan detection (issue #328). When the user has
     configured external Borg or Duplicacy repos via Settings →
     Backup Monitors, but the first scan post-deploy hasn't landed
     yet, the existing empty-state copy ("No backup provider
     detected or configured") reads as a failure. Detect this
     window via st.backup_monitor.{borg_count,duplicacy_count}
     (set server-side in handleStatus from
     settings.BackupMonitor.{Borg,Duplicacy}) and render a distinct
     "Initial scan pending" placeholder. */
  var borgConfigured = (st && st.backup_monitor && st.backup_monitor.borg_count) || 0;
  var duplicacyConfigured = (st && st.backup_monitor && st.backup_monitor.duplicacy_count) || 0;
  var anyConfigured = (borgConfigured + duplicacyConfigured) > 0;
  /* Without a scan there is no telling whether backups are monitored. */
  if (!sn && !anyConfigured) return '';
  /* Duplicacy reason → severity mapping (PRD #310 §4 / issue #314).
     Mirrors the dashboard widget contract for the new per-provider
     reason set. ok=success, no_snapshots_yet=info, stale=warning,
     everything else=error. Kept inline so the dashboard JS stays
     self-contained — the runner-side classifier produces these
     exact codes. */
  var dupSeverity = function(reason) {
    if (reason === 'ok') return 'ok';
    if (reason === 'no_snapshots_yet') return 'info';
    if (reason === 'stale') return 'warning';
    return 'error';
  };
  var jobsList = (backup && backup.available && backup.jobs) ? backup.jobs : [];
  var dupList  = (backup && backup.duplicacy) ? backup.duplicacy : [];
  var totalRows = jobsList.length + dupList.length;
  if (backup && backup.available && totalRows > 0) {
    h += '<div>';
    h += '<div class="section-title">Backup Jobs (' + totalRows + ')</div>';
    for (var bi = 0; bi < jobsList.length; bi++) {
      var bj = jobsList[bi];
      var isError = !!bj.error;
      var statusClass = isError ? 'td-crit' : (bj.status === 'ok' ? 'td-healthy' : bj.status === 'warning' ? 'td-warn' : 'td-crit');
      var provLabel = bj.provider.toUpperCase();
      /* Card background: error state gets a subtle red-tinted
         border so operators can see the at-a-glance distinction
         between healthy and failed probes without parsing status
         text. Uses --red fallback so themes without the variable
         still get a visible cue. Issue #279 user stories 12/13/14. */
      var cardBorder = isError ? '1px solid var(--red,#dc2626)' : '1px solid var(--border)';
      var displayName = bj.label || bj.name;
      h += '<div class="backup-card' + (isError ? ' backup-card-error' : '') + '" style="background:var(--bg-panel);border:' + cardBorder + ';border-radius:calc(var(--radius)*1.5);padding:12px;margin-bottom:6px">';
      h += '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">';
      h += '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">';
      h += '<span style="font-weight:600;font-size:13px;color:var(--text-primary)">' + esc(displayName) + '</span>';
      h += '<span style="font-size:10px;padding:2px 6px;border-radius:4px;background:var(--bg-elevated);color:var(--text-tertiary)">' + provLabel + '</span>';
      /* "Configured" pill distinguishes explicitly-configured
         external repos from auto-detected ones (issue #279 user
         story 16/17 + PRD UX decision). Only rendered when
         bj.configured === true. */
      if (bj.configured) {
        h += '<span style="font-size:10px;padding:2px 6px;border-radius:4px;background:var(--accent,#3b82f6);color:#fff">CONFIGURED</span>';
      }
      h += '</div>';
      var statusText = isError ? (bj.error_reason ? bj.error_reason.toUpperCase().replace(/_/g, ' ') : 'FAILED') : bj.status.toUpperCase();
      h += '<span class="' + statusClass + '" style="font-size:12px;font-weight:600">' + esc(statusText) + '</span>';
      h += '</div>';
      if (isError) {
        /* Error-card body: the specific reason is the primary
           signal; repo path as secondary metadata so the user
           can cross-reference against their settings. */
        h += '<div style="font-size:12px;color:var(--text-tertiary);line-height:1.5">';
        h += '<div style="color:var(--red,#dc2626);font-weight:500;margin-bottom:4px">' + esc(bj.error || 'Probe failed') + '</div>';
        if (bj.repository) {
          h += '<div style="font-family:var(--font-mono,monospace);font-size:11px;color:var(--text-quaternary);word-break:break-all">' + esc(bj.repository) + '</div>';
        }
        h += '</div>';
      } else {
        h += '<div style="display:flex;gap:16px;font-size:12px;color:var(--text-tertiary);flex-wrap:wrap">';
        if (bj.snapshot_count) h += '<span>Snapshots: <strong style="color:var(--text-primary)">' + bj.snapshot_count + '</strong></span>';
        if (bj.size_bytes > 0) h += '<span>Size: <strong style="color:var(--text-primary)">' + fmtBytes(bj.size_bytes) + '</strong></span>';
        if (bj.last_success) { var age = Math.round((Date.now() - new Date(bj.last_success).getTime()) / 3600000); h += '<span>Last: <strong style="color:var(--text-primary)">' + (age < 1 ? '<1h ago' : age + 'h ago') + '</strong></span>'; }
        if (bj.encrypted) h += '<span style="color:var(--text-quaternary)">Encrypted</span>';
        h += '</div>';
      }
      h += '</div>';
    }
    /* Duplicacy rows — rendered with the same per-row visual rhythm
       as Borg, but driven by the per-provider DuplicacyJobState
       shape (reason_code + currently_running + kind). Issue #314 /
       PRD #310 V1c.

       The rendering mirrors the Borg row's structure on purpose
       so operators see one coherent "Backup Jobs (N)" section
       rather than two visually-different lists. The Kind tag
       ("DUPLICACY:CLI-REPO" or "DUPLICACY:WEB-CACHE") + the
       per-provider reason pill is what distinguishes a Duplicacy
       row from a Borg row at a glance. */
    for (var di = 0; di < dupList.length; di++) {
      var de = dupList[di];
      var dupReason = de.reason_code || 'unknown';
      var dupSev = dupSeverity(dupReason);
      var dupIsError = (dupSev === 'error');
      var dupStatusClass = dupSev === 'ok' ? 'td-healthy' : dupSev === 'warning' || dupSev === 'info' ? 'td-warn' : 'td-crit';
      var dupCardBorder = dupIsError ? '1px solid var(--red,#dc2626)' : '1px solid var(--border)';
      var dupDisplayName = de.label || (de.path ? (de.path.split('/').filter(function(x){return x;}).pop() || de.path) : 'Duplicacy');
      var dupKindTag = ('DUPLICACY' + (de.kind ? ':' + de.kind.toUpperCase() : '')).replace(/_/g, '-');
      h += '<div class="backup-card backup-card-duplicacy' + (dupIsError ? ' backup-card-error' : '') + '" data-provider="duplicacy" style="background:var(--bg-panel);border:' + dupCardBorder + ';border-radius:calc(var(--radius)*1.5);padding:12px;margin-bottom:6px">';
      h += '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px">';
      h += '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">';
      h += '<span style="font-weight:600;font-size:13px;color:var(--text-primary)">' + esc(dupDisplayName) + '</span>';
      /* Kind tag — purpose-built CSS class so themes can theme it
         independently from the existing Borg provider chip. Locked
         by the 3-source theme-parity test. */
      h += '<span class="duplicacy-kind-tag" style="font-size:10px;padding:2px 6px;border-radius:4px;background:rgba(168,85,247,0.15);color:#c084fc;font-weight:600;letter-spacing:0.5px">' + esc(dupKindTag) + '</span>';
      /* "Configured" pill — every Duplicacy entry is by definition
         user-configured (we don't auto-detect Duplicacy repos), so
         render the pill unconditionally to match Borg's pattern. */
      h += '<span style="font-size:10px;padding:2px 6px;border-radius:4px;background:var(--accent,#3b82f6);color:#fff">CONFIGURED</span>';
      /* currently_running aux flag (PRD #310 user story 13). Renders
         orthogonally to the reason pill so a stuck-lock + stale repo
         can show both signals at once. */
      if (de.currently_running) {
        h += '<span class="duplicacy-running-badge" style="font-size:10px;padding:2px 6px;border-radius:4px;background:rgba(34,211,238,0.15);color:#22d3ee;font-weight:600;letter-spacing:0.5px">RUNNING</span>';
      }
      h += '</div>';
      var dupStatusText = dupReason.toUpperCase().replace(/_/g, ' ');
      h += '<span class="' + dupStatusClass + '" style="font-size:12px;font-weight:600">' + esc(dupStatusText) + '</span>';
      h += '</div>';
      if (dupIsError) {
        /* Error-card body: the reason text + path. No "error message"
           string from the runner — Duplicacy runs disk-read and the
           reason code itself is the actionable signal (e.g.
           PATH NOT FOUND vs STORAGE ID NOT FOUND). */
        h += '<div style="font-size:12px;color:var(--text-tertiary);line-height:1.5">';
        var dupReasonHuman = dupStatusText.charAt(0) + dupStatusText.slice(1).toLowerCase();
        h += '<div style="color:var(--red,#dc2626);font-weight:500;margin-bottom:4px">' + esc(dupReasonHuman) + '</div>';
        if (de.path) {
          var dupPathDisplay = de.path + (de.storage_id ? ' / ' + de.storage_id : '');
          h += '<div style="font-family:var(--font-mono,monospace);font-size:11px;color:var(--text-quaternary);word-break:break-all">' + esc(dupPathDisplay) + '</div>';
        }
        h += '</div>';
      } else {
        h += '<div style="display:flex;gap:16px;font-size:12px;color:var(--text-tertiary);flex-wrap:wrap">';
        if (de.snapshot_count) h += '<span>Snapshots: <strong style="color:var(--text-primary)">' + de.snapshot_count + '</strong></span>';
        if (de.latest_backup_size_bytes > 0) h += '<span>Size: <strong style="color:var(--text-primary)">' + fmtBytes(de.latest_backup_size_bytes) + '</strong></span>';
        if (de.latest_backup_at) { var dupAge = Math.round((Date.now() - new Date(de.latest_backup_at).getTime()) / 3600000); h += '<span>Last: <strong style="color:var(--text-primary)">' + (dupAge < 1 ? '<1h ago' : dupAge + 'h ago') + '</strong></span>'; }
        if (de.latest_snapshot_id && de.latest_snapshot_revision) h += '<span style="color:var(--text-quaternary)">' + esc(de.latest_snapshot_id) + ' @ rev ' + de.latest_snapshot_revision + '</span>';
        h += '</div>';
      }
      h += '</div>';
    }
    h += '</div>';
  } else if (anyConfigured) {
    /* Awaiting-first-scan placeholder (#328). Visually distinct from a
       failure: no red, no error pill, uses the same neutral panel
       background as the empty state. The SYNCING badge mirrors the
       Borg/Duplicacy "CONFIGURED" pill family so users see the
       relationship between the placeholder and the configured-repos
       state. */
    var configuredParts = [];
    if (borgConfigured > 0) configuredParts.push(borgConfigured + ' Borg repo' + (borgConfigured === 1 ? '' : 's'));
    if (duplicacyConfigured > 0) configuredParts.push(duplicacyConfigured + ' Duplicacy repo' + (duplicacyConfigured === 1 ? '' : 's'));
    var configuredSummary = configuredParts.join(' + ');
    h += '<div>';
    h += '<div class="section-title">Initial scan pending</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:14px;font-size:12px;color:var(--text-tertiary);line-height:1.5">';
    h += '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px">';
    h += '<span style="font-size:10px;padding:2px 6px;border-radius:4px;background:rgba(34,211,238,0.15);color:#22d3ee;font-weight:600;letter-spacing:0.5px">SYNCING</span>';
    h += '<span style="color:var(--text-secondary)">' + esc(configuredSummary) + ' configured</span>';
    h += '</div>';
    h += 'First scan in progress. This message will disappear once the initial probe completes — typically within a few seconds. Configure additional repos in <a href="/settings#backup-monitors" style="color:var(--brand)">Settings &rarr; Backup Monitors</a>.';
    h += '</div></div>';
  } else {
    h += '<div>';
    h += '<div class="section-title">Backup Monitoring</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:14px;font-size:12px;color:var(--text-tertiary);line-height:1.5">';
    h += 'No backup provider detected or configured. NAS Doctor <strong>bundles the Borg CLI</strong> and auto-detects local Borg repos. For externally-managed Borg setups (e.g. Unraid User Scripts), configure the repo path in <a href="/settings#backup-monitors" style="color:var(--brand)">Settings &rarr; Backup Monitors &rarr; Borg</a>. For <strong>Duplicacy</strong> repos (CLI or saspus/duplicacy-web layouts), configure the path in <a href="/settings#backup-monitors" style="color:var(--brand)">Settings &rarr; Backup Monitors &rarr; Duplicacy</a> — disk-read, no extra binary required. For <strong>Restic</strong>, <strong>Proxmox Backup Server</strong>, or <strong>Duplicati</strong> monitoring, install those CLIs via a custom Dockerfile or sibling container.';
    h += '<br><br><span style="font-size:11px;color:var(--text-quaternary)">You can hide this section in <a href="/settings#card-sections" style="color:var(--brand)">Settings → Dashboard Sections</a> if it does not apply to you.</span>';
    h += '</div></div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Network ────────────────────────────────────────── */
sections.network = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="network">';
  var net = sn ? sn.network : null;
  if (net && net.interfaces && net.interfaces.length > 0) {
    h += '<div>';
    h += '<div class="section-title">Network</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);overflow-x:auto">';
    h += '<table style="width:100%;font-size:12px;border-collapse:collapse">';
    h += '<tr style="color:var(--text-quaternary);font-size:10px;text-transform:uppercase;letter-spacing:0.5px">';
    h += '<th style="text-align:left;padding:8px 12px;border-bottom:1px solid var(--border)">Interface</th>';
    h += '<th style="text-align:left;padding:8px 12px;border-bottom:1px solid var(--border)">State</th>';
    h += '<th style="text-align:left;padding:8px 12px;border-bottom:1px solid var(--border)">Speed</th>';
    h += '<th style="text-align:left;padding:8px 12px;border-bottom:1px solid var(--border)">MTU</th>';
    h += '<th style="text-align:left;padding:8px 12px;border-bottom:1px solid var(--border)">IP</th></tr>';
    for (var ni = 0; ni < net.interfaces.length; ni++) {
      var iface = net.interfaces[ni];
      var stateColor = iface.state === "UP" ? "td-healthy" : "td-warn";
      h += '<tr><td style="padding:6px 12px;border-bottom:1px solid var(--border)">' + esc(iface.name) + '</td>';
      h += '<td style="padding:6px 12px;border-bottom:1px solid var(--border)" class="' + stateColor + '">' + esc(iface.state) + '</td>';
      h += '<td style="padding:6px 12px;border-bottom:1px solid var(--border)">' + esc(iface.speed || "\u2014") + '</td>';
      h += '<td style="padding:6px 12px;border-bottom:1px solid var(--border)">' + (iface.mtu || 0) + '</td>';
      h += '<td style="padding:6px 12px;border-bottom:1px solid var(--border)">' + esc(iface.ipv4 || "\u2014") + '</td></tr>';
    }
    h += '</table>';
    h += '</div>';
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Speed Test ─────────────────────────────────────── */
sections.speedtest = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="speedtest">';
  var spd = sn ? sn.speed_test : null;
  /* Gray panel wrapper to match other dashboard sections (UPS, Docker
     table-wrap, etc). Without this the speed-test tile has no card
     background and looks visually detached from every other section. */
  var panelStyle = 'background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px';
  /* Live panel: an empty element that speedtestLive fills with the
     shared NasSpeedLive panel (phase stepper, readouts and a live
     download/upload chart) while a test runs and after it ends. It
     replaced the PRD #283 gauge-and-sparkline strip. Every branch below
     emits it, because Run now works in all of them. The content marked
     data-speedtest-summary hides while the panel is open. */
  var livePanel = '<div id="speedtest-live" hidden></div>';
  /* Run-now button is part of the section title row. The button is
     ALWAYS rendered (even on the disabled-empty-state branch) so user
     story 7 holds — Disabled-cron does not block the manual button. */
  var runButton = '<button type="button" id="speedtest-run-now" data-action="speedtest-run-now" '
    + 'style="margin-left:8px;padding:4px 10px;background:var(--bg-elevated);border:1px solid var(--border);'
    + 'border-radius:6px;color:var(--text-secondary);font-size:11px;cursor:pointer">Run now</button>';
  var plainTitle = '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between">'
    + '<span>Speed Test' + runButton + '</span></div>';
  if (spd && spd.available && spd.latest) {
    var r = spd.latest;
    h += '<div>';
    /* gap:12px ensures the Run-now button and the 1H/1D/1W range
       buttons stay separated even on narrow column widths where
       justify-content:space-between's distribution collapses to
       zero. v0.9.11 UAT bug — without gap the buttons rendered
       touching on the 3-column dashboard layout. */
    h += '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap">';
    h +=   '<span>Speed Test' + runButton + '</span>';
    h +=   sections._rangeButtons("st", "loadSpeedTestChart", _chartRange);
    h += '</div>';
    h += '<div style="' + panelStyle + '">';
    h += livePanel;
    h += '<div data-speedtest-summary>';
    h += '<div style="display:flex;gap:16px;font-size:13px;color:var(--text-tertiary);flex-wrap:wrap;margin-bottom:12px">';
    h += '<span>Download: <strong style="color:var(--text-primary);font-size:15px">' + r.download_mbps.toFixed(0) + ' Mbps</strong></span>';
    h += '<span>Upload: <strong style="color:var(--text-primary);font-size:15px">' + r.upload_mbps.toFixed(0) + ' Mbps</strong></span>';
    h += '<span>Latency: <strong style="color:var(--text-primary)">' + r.latency_ms.toFixed(1) + ' ms</strong></span>';
    if (r.jitter_ms) h += '<span>Jitter: <strong style="color:var(--text-primary)">' + r.jitter_ms.toFixed(1) + ' ms</strong></span>';
    h += '</div>';
    h += '<div style="font-size:11px;color:var(--text-quaternary);margin-bottom:8px">';
    if (r.server_name) h += 'Server: ' + esc(r.server_name) + ' &middot; ';
    if (r.isp) h += 'ISP: ' + esc(r.isp);
    /* PRD #283 / issue #284: small "via {engine}" caption. Informational
       not promotional — let users see which engine produced the latest
       sample and contextualise the historical chart's pre/post-switchover
       split. Closed engine set: "speedtest_go" -> "speedtest-go", any
       other -> "Ookla CLI". */
    if (r.engine) {
      var engineLabel = r.engine === 'speedtest_go' ? 'speedtest-go' : 'Ookla CLI';
      h += (r.server_name || r.isp) ? ' &middot; ' : '';
      h += '<span data-speedtest-engine="' + esc(r.engine) + '">via ' + esc(engineLabel) + '</span>';
    }
    /* Issue #290 (Slice A of #261): "Last test: X ago" caption. Sits
       on the same metadata line as the engine annotation when both
       fit, providing a freshness cue when the dashboard is rendering
       a row hydrated from speedtest_history (no in-memory live state)
       — typically right after a container restart. Gated on
       r.timestamp so pre-#290 rows lacking the field don't render an
       empty caption. The caption is suppressed entirely when
       util.relativeTimeAgo can't parse the timestamp. */
    if (r.timestamp) {
      var ago = util.relativeTimeAgo(r.timestamp);
      if (ago) {
        h += (r.server_name || r.isp || r.engine) ? ' &middot; ' : '';
        h += '<span data-speedtest-last-test="' + esc(r.timestamp) + '">Last test: ' + esc(ago) + '</span>';
      }
    }
    h += '</div>';
    h += '</div>'; /* close summary */
    /* While the live panel is open, syncCard() sets this apart from
       the run's own chart with a rule and a label. */
    h += '<div data-speedtest-history>';
    h += '<div data-speedtest-history-label style="margin-bottom:4px;font-size:10px;letter-spacing:0.05em;text-transform:uppercase;color:var(--text-quaternary)" hidden>History</div>';
    h += '<canvas id="speedtest-chart" style="width:100%;height:80px"></canvas>';
    h += '<div id="speedtest-chart-note" style="margin-top:4px;font-size:11px;color:var(--text-quaternary)" hidden></div>';
    h += '</div>';
    h += '</div>'; /* close panel */
    h += '</div>';
  } else if (spd && spd.last_attempt && spd.last_attempt.status === 'disabled') {
    /* PRD #283 / issue #285 user story 8: Disabled empty-state copy.
       Make it explicit that the Run-now button still works for one-off
       tests even though the cron loop is off. */
    h += '<div>';
    h += plainTitle;
    h += '<div style="' + panelStyle + ';font-size:13px;color:var(--text-tertiary)" data-speedtest-disabled="true">';
    h +=   livePanel;
    h +=   '<div data-speedtest-summary>Scheduled speed tests are disabled. Use Run now for a one-off test.</div>';
    h += '</div>';
    h += '</div>';
  } else if (spd && spd.last_attempt && spd.last_attempt.status === 'pending') {
    // Fresh-install gap: scheduler has kicked off the first-ever speed
    // test but Ookla hasn't returned yet (~30-60s window). Render the
    // running state so the user knows the feature is actually doing
    // something, rather than silently rendering an empty tile. The
    // dashboard attaches the live panel to that test once it renders.
    h += '<div>';
    h += plainTitle;
    h += '<div style="' + panelStyle + ';font-size:13px;color:var(--text-tertiary)">';
    h +=   livePanel;
    h +=   '<div data-speedtest-summary style="font-style:italic">Running initial speed test&hellip;</div>';
    h += '</div>';
    h += '</div>';
  } else {
    /* No latest result + no attempt state. Still render the panel +
       Run button so the user can kick off the first test. */
    h += '<div>';
    h += plainTitle;
    h += '<div style="' + panelStyle + ';font-size:13px;color:var(--text-tertiary)">';
    h +=   livePanel;
    h +=   '<div data-speedtest-summary>' + (!sn && _loadFailed ? 'The results could not be loaded.' : 'No speed test results yet.') + '</div>';
    h += '</div>';
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Service Checks ─────────────────────────────────── */
sections.serviceChecks = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="services">';
  var svcChecks = sn ? (sn.service_checks || []) : [];
  if (svcChecks && svcChecks.length > 0) {
    h += '<div>';
    h += '<div class="section-title">Service Checks (' + svcChecks.length + ')</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);overflow:hidden">';
    h += '<table style="width:100%;font-size:12px;border-collapse:collapse">';
    h += '<tr style="color:var(--text-quaternary);font-size:10px;text-transform:uppercase;letter-spacing:0.5px">';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Name</th>';
    h += '<th style="text-align:center;padding:6px 8px;border-bottom:1px solid var(--border)">Health</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Type</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Status</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Latency</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Failures</th>';
    h += '</tr>';
    for (var svi = 0; svi < svcChecks.length; svi++) {
      var sc = svcChecks[svi];
      var scStatus = (sc.status || '').toLowerCase();
      var scClass = scStatus === 'up' ? 'td-healthy' : 'td-crit';
      var fails = sc.consecutive_failures || 0;
      var dots = ''; for (var di = 0; di < 8; di++) { var isRed = di >= (8 - fails); dots += '<span style="display:inline-block;width:4px;height:12px;border-radius:1px;margin-right:1px;background:' + (isRed ? 'var(--red)' : 'var(--green)') + '"></span>'; }
      h += '<tr style="cursor:pointer" data-sc-filter="' + esc(sc.name || '') + '">';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)"><div style="font-weight:500">' + esc(sc.name || 'Service') + '</div><div style="font-size:11px;color:var(--text-quaternary)">' + esc(sc.target || '') + '</div></td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);text-align:center"><div style="display:inline-flex;align-items:center;gap:0">' + dots + '</div></td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)"><span class="pill ' + util.pillClass(sc.type) + '">' + esc((sc.type || '').toUpperCase()) + '</span></td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)" class="' + scClass + '">' + esc(sc.status || 'unknown') + '</td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)">' + ((sc.response_ms != null) ? (sc.response_ms + ' ms') : '\u2014') + '</td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)">' + (sc.consecutive_failures || 0) + ' / ' + (sc.failure_threshold || 1) + '</td>';
      h += '</tr>';
    }
    h += '</table>';
    h += '</div>';
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Tunnels ────────────────────────────────────────── */
sections.tunnels = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="tunnels">';
  var tunnels = sn ? sn.tunnels : null;
  var hasCloudflared = tunnels && tunnels.cloudflared;
  // Issue #243: Tailscale block must render whenever the collector
  // reported Installed=true, even if Self is nil (Unreachable /
  // NeedsLogin / Stopped). Gating on tailscale.self silently dropped
  // the helpful hint field the collector already emits for the
  // common Unraid-without-socket-mount case.
  var hasTailscale = tunnels && tunnels.tailscale && tunnels.tailscale.installed;
  if (hasCloudflared || hasTailscale) {
    h += '<div>';
    h += '<div class="section-title">Tunnels</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px">';
    if (tunnels.cloudflared && tunnels.cloudflared.tunnels && tunnels.cloudflared.tunnels.length > 0) {
      h += '<div style="font-size:11px;color:var(--text-quaternary);margin-bottom:6px;text-transform:uppercase;letter-spacing:0.5px">Cloudflared ' + esc(tunnels.cloudflared.version || '') + '</div>';
      for (var ti = 0; ti < tunnels.cloudflared.tunnels.length; ti++) {
        var ct = tunnels.cloudflared.tunnels[ti];
        var ctColor = ct.status === 'healthy' ? 'var(--green)' : ct.status === 'degraded' ? 'var(--amber)' : 'var(--red)';
        h += '<div style="display:flex;align-items:center;gap:8px;padding:6px 0;border-bottom:1px solid var(--border)">';
        h += '<span style="width:8px;height:8px;border-radius:50%;background:' + ctColor + ';flex-shrink:0"></span>';
        h += '<span style="font-weight:600;font-size:13px">' + esc(ct.name) + '</span>';
        h += '<span style="font-size:11px;color:var(--text-tertiary)">' + ct.connections + ' conn</span>';
        if (ct.routes && ct.routes.length > 0) h += '<span style="font-size:11px;color:var(--text-quaternary)">' + esc(ct.routes.join(', ')) + '</span>';
        h += '</div>';
      }
    }
    if (hasTailscale) {
      var ts = tunnels.tailscale;
      // Backend-state chip: only shown when != Running. Covers
      // Unreachable, NeedsLogin, Stopped — anything the operator
      // should see at a glance.
      var stateChip = '';
      if (ts.backend_state && ts.backend_state !== 'Running') {
        var chipColor = ts.backend_state === 'Unreachable' || ts.backend_state === 'Stopped' ? 'var(--red)' : 'var(--amber)';
        stateChip = ' <span style="font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(217,119,6,0.15);color:' + chipColor + ';text-transform:none;letter-spacing:0">' + esc(ts.backend_state) + '</span>';
      }
      h += '<div style="font-size:11px;color:var(--text-quaternary);margin:12px 0 6px;text-transform:uppercase;letter-spacing:0.5px">Tailscale ' + esc(ts.version || '') + (ts.tailnet_name ? ' &middot; ' + esc(ts.tailnet_name) : '') + stateChip + '</div>';
      if (ts.self) {
        // Happy path — unchanged peer graph render.
        var allNodes = [ts.self].concat(ts.peers || []);
        for (var ni = 0; ni < allNodes.length; ni++) {
          var nd = allNodes[ni];
          var ndColor = nd.online ? 'var(--green)' : 'var(--text-quaternary)';
          h += '<div style="display:flex;align-items:center;gap:8px;padding:5px 0;border-bottom:1px solid var(--border);font-size:12px">';
          h += '<span style="width:8px;height:8px;border-radius:50%;background:' + ndColor + ';flex-shrink:0"></span>';
          h += '<span style="font-weight:600;min-width:80px">' + esc(nd.name) + '</span>';
          h += '<span style="font-family:var(--font-mono);font-size:11px;color:var(--text-tertiary);min-width:90px">' + esc(nd.ip || '') + '</span>';
          h += '<span style="font-size:11px;color:var(--text-quaternary)">' + esc(nd.os || '') + '</span>';
          if (ni === 0) h += '<span style="font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(94,106,210,0.15);color:var(--accent)">self</span>';
          if (nd.exit_node) h += '<span style="font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(217,119,6,0.15);color:var(--amber)">exit node</span>';
          h += '</div>';
        }
      } else if (ts.hint) {
        // Hint path — daemon unreachable or detection partial.
        // Render the collector-supplied hint so the operator gets
        // actionable guidance instead of an empty card.
        h += '<div style="display:flex;align-items:flex-start;gap:8px;padding:8px 0;font-size:12px;color:var(--text-tertiary);line-height:1.45">';
        h += '<span style="width:8px;height:8px;border-radius:50%;background:var(--amber);flex-shrink:0;margin-top:5px"></span>';
        h += '<span>' + esc(ts.hint) + '</span>';
        h += '</div>';
      } else {
        // Empty path — installed but nothing to show and no hint.
        // Minimal row so the operator sees detection ran.
        h += '<div style="display:flex;align-items:center;gap:8px;padding:5px 0;font-size:12px;color:var(--text-tertiary)">';
        h += '<span style="width:8px;height:8px;border-radius:50%;background:var(--text-quaternary);flex-shrink:0"></span>';
        h += '<span>Tailscale installed, no peers reported.</span>';
        h += '</div>';
      }
    }
    h += '</div>';
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Proxmox ────────────────────────────────────────── */
sections.proxmox = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="proxmox">';
  var pve = sn ? sn.proxmox : null;
  if (pve) {
    h += '<div>';
    var pveTitle = pve.alias ? esc(pve.alias) : 'Proxmox VE';
    h += '<div class="section-title">' + pveTitle + (pve.cluster_name ? ' &middot; ' + esc(pve.cluster_name) : '') + (pve.version ? ' <span style="font-size:11px;color:var(--text-quaternary);font-weight:400">v' + esc(pve.version) + '</span>' : '') + '</div>';
    if (pve.error) {
      h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;color:var(--red);font-size:12px">' + esc(pve.error) + '</div>';
    } else if (!pve.connected) {
      h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;color:var(--text-tertiary);font-size:12px">Not connected. Configure API credentials in Settings.</div>';
    } else {
      if (pve.nodes && pve.nodes.length > 0) {
        h += '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:12px">';
        for (var ni = 0; ni < pve.nodes.length; ni++) {
          var nd = pve.nodes[ni];
          var ndOnline = nd.status === 'online';
          var memPct = nd.mem_total > 0 ? (nd.mem_used / nd.mem_total * 100) : 0;
          var uptStr = nd.uptime > 86400 ? Math.floor(nd.uptime/86400) + 'd' : Math.floor(nd.uptime/3600) + 'h';
          h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:10px 14px;flex:1;min-width:200px">';
          h += '<div style="display:flex;align-items:center;gap:6px;margin-bottom:6px">';
          h += '<span style="width:8px;height:8px;border-radius:50%;background:' + (ndOnline ? 'var(--green)' : 'var(--red)') + '"></span>';
          h += '<span style="font-weight:600;font-size:13px">' + esc(nd.name) + '</span>';
          h += '<span style="font-size:11px;color:var(--text-quaternary);margin-left:auto">' + uptStr + '</span>';
          h += '</div>';
          h += '<div style="display:flex;gap:12px;font-size:11px;color:var(--text-tertiary)">';
          h += '<span>CPU ' + (nd.cpu_usage * 100).toFixed(0) + '%</span>';
          h += '<span>Mem ' + memPct.toFixed(0) + '%</span>';
          h += '<span>' + nd.cpu_cores + ' cores</span>';
          h += '</div>';
          if (nd.cpu_model) h += '<div style="font-size:10px;color:var(--text-quaternary);margin-top:4px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">' + esc(nd.cpu_model) + '</div>';
          h += '</div>';
        }
        h += '</div>';
      }
      if (pve.guests && pve.guests.length > 0) {
        h += '<div style="font-size:11px;color:var(--text-quaternary);text-transform:uppercase;letter-spacing:0.5px;margin-bottom:6px">Guests (' + pve.guests.length + ')</div>';
        h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);overflow:hidden">';
        h += '<table style="width:100%;font-size:12px;border-collapse:collapse">';
        h += '<tr style="color:var(--text-quaternary);font-size:10px;text-transform:uppercase;letter-spacing:0.5px">';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">ID</th>';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Name</th>';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Type</th>';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Node</th>';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Status</th>';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">CPU</th>';
        h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Memory</th>';
        h += '</tr>';
        for (var gi = 0; gi < pve.guests.length; gi++) {
          var g = pve.guests[gi];
          var gRunning = g.status === 'running';
          var gMemPct = g.mem_max > 0 ? (g.mem_used / g.mem_max * 100).toFixed(0) + '%' : '\u2014';
          var gMemStr = g.mem_max > 0 ? (g.mem_max / 1073741824).toFixed(1) + ' GB' : '\u2014';
          var gType = g.type === 'qemu' ? 'VM' : 'LXC';
          h += '<tr>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);font-family:var(--font-mono);font-size:11px">' + g.vmid + '</td>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);font-weight:500">' + esc(g.name) + '</td>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)"><span style="font-size:10px;padding:1px 6px;border-radius:999px;background:' + (g.type === 'qemu' ? 'rgba(94,106,210,0.12);color:var(--accent)' : 'rgba(245,158,11,0.12);color:var(--amber)') + '">' + gType + '</span></td>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);font-size:11px;color:var(--text-tertiary)">' + esc(g.node) + '</td>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)"><span style="color:' + (gRunning ? 'var(--green)' : 'var(--text-quaternary)') + ';font-weight:600">' + esc(g.status) + '</span></td>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);font-size:11px">' + (gRunning ? (g.cpu_usage * 100).toFixed(0) + '%' : '\u2014') + '</td>';
          h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);font-size:11px">' + (gRunning ? gMemPct + ' / ' + gMemStr : gMemStr) + '</td>';
          h += '</tr>';
        }
        h += '</table></div>';
      }
      if (pve.storage && pve.storage.length > 0) {
        h += '<div style="font-size:11px;color:var(--text-quaternary);text-transform:uppercase;letter-spacing:0.5px;margin:12px 0 6px">Storage Pools (' + pve.storage.length + ')</div>';
        h += '<div style="display:grid;grid-template-columns:repeat(auto-fill,minmax(200px,1fr));gap:6px">';
        for (var si = 0; si < pve.storage.length; si++) {
          var pst = pve.storage[si];
          var stPct = pst.used_pct || 0;
          var stColor = stPct >= 90 ? 'var(--red)' : stPct >= 75 ? 'var(--amber)' : 'var(--green)';
          var stTotal = pst.total > 1099511627776 ? (pst.total / 1099511627776).toFixed(1) + ' TB' : (pst.total / 1073741824).toFixed(0) + ' GB';
          h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:var(--radius);padding:8px 10px">';
          h += '<div style="display:flex;justify-content:space-between;font-size:12px;margin-bottom:4px"><span style="font-weight:500">' + esc(pst.storage) + '</span><span style="color:var(--text-quaternary);font-size:10px">' + esc(pst.node) + ' &middot; ' + esc(pst.type) + '</span></div>';
          h += '<div style="height:4px;background:var(--border);border-radius:2px;overflow:hidden"><div style="height:100%;width:' + stPct.toFixed(1) + '%;background:' + stColor + ';border-radius:2px"></div></div>';
          h += '<div style="display:flex;justify-content:space-between;font-size:10px;color:var(--text-quaternary);margin-top:3px"><span>' + stPct.toFixed(0) + '% used</span><span>' + stTotal + '</span></div>';
          h += '</div>';
        }
        h += '</div>';
      }
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Kubernetes ─────────────────────────────────────── */
sections.kubernetes = function(sn) {
  var esc = util.esc;
  function k8sEphemeralText(n) {
    var t = 'Ephemeral storage ' + util.fmtBytes(n.disk_total);
    if (n.disk_allocatable > 0) t += ' &middot; ' + util.fmtBytes(n.disk_allocatable) + ' allocatable';
    return t;
  }
  var h = '';
  var k8s = sn ? sn.kubernetes : null;
  var k8sConnected = k8s && k8s.connected && !k8s.error;
  var k8sTitle = k8s ? (k8s.alias ? esc(k8s.alias) : 'K8s') : 'K8s';
  var k8sBadge = (k8s && k8s.platform ? ' <span style="font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(94,106,210,0.12);color:var(--accent)">' + esc(k8s.platform) + '</span>' : '');

  // K8s Nodes
  h += '<div class="section-block" data-section="k8s_nodes">';
  if (k8sConnected && k8s.nodes && k8s.nodes.length > 0) {
    h += '<div>';
    h += '<div class="section-title">' + k8sTitle + ' Nodes' + k8sBadge + (k8s.version ? ' <span style="font-size:11px;color:var(--text-quaternary);font-weight:400">' + esc(k8s.version) + '</span>' : '') + '</div>';
    h += '<div style="display:flex;gap:8px;flex-wrap:wrap">';
    for (var ki = 0; ki < k8s.nodes.length; ki++) {
      var kn = k8s.nodes[ki]; var knReady = kn.status === 'Ready';
      h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:10px 14px;flex:1;min-width:200px">';
      h += '<div style="display:flex;align-items:center;gap:6px;margin-bottom:6px"><span style="width:8px;height:8px;border-radius:50%;background:' + (knReady ? 'var(--green)' : 'var(--red)') + '"></span><span style="font-weight:600;font-size:13px">' + esc(kn.name) + '</span>';
      if (kn.roles) h += '<span style="font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(94,106,210,0.1);color:var(--accent)">' + esc(kn.roles) + '</span>';
      h += '</div>';
      h += '<div style="font-size:11px;color:var(--text-tertiary)">' + kn.cpu_cores + ' cores &middot; ' + (kn.mem_total > 0 ? (kn.mem_total/1073741824).toFixed(0) + ' GB RAM' : '?') + ' &middot; ' + kn.pod_count + '/' + kn.pod_capacity + ' pods</div>';
      // Ephemeral storage is capacity and allocatable from the node spec, not
      // usage, so it's shown as plain text rather than a fill bar (#244).
      if (kn.disk_total > 0) h += '<div style="font-size:10px;color:var(--text-quaternary);margin-top:4px">' + k8sEphemeralText(kn) + '</div>';
      if (kn.conditions && kn.conditions.length > 0) h += '<div style="font-size:10px;color:var(--amber);margin-top:4px">' + esc(kn.conditions.join(', ')) + '</div>';
      h += '</div>';
    }
    h += '</div></div>';
  } else if (k8s && k8s.error) {
    h += '<div><div class="section-title">' + k8sTitle + ' Nodes</div><div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;color:var(--red);font-size:12px">' + esc(k8s.error) + '</div></div>';
  }
  h += '</div>';

  // K8s Problem Pods
  var _k8sRunning = [], _k8sProblems = [], _k8sByNode = {};
  if (k8sConnected && k8s.pods && k8s.pods.length > 0) {
    _k8sRunning = k8s.pods.filter(function(p){ return p.status === 'Running'; });
    _k8sProblems = k8s.pods.filter(function(p){ return p.status !== 'Running' && p.status !== 'Succeeded'; });
    for (var pi = 0; pi < _k8sRunning.length; pi++) { var nd2 = _k8sRunning[pi].node || 'unassigned'; if (!_k8sByNode[nd2]) _k8sByNode[nd2] = []; _k8sByNode[nd2].push(_k8sRunning[pi]); }
  }

  h += '<div class="section-block" data-section="k8s_problems">';
  if (_k8sProblems.length > 0) {
    h += '<div>';
    h += '<div class="section-title">' + k8sTitle + ' Problem Pods (' + _k8sProblems.length + ')</div>';
    h += '<div style="background:rgba(220,38,38,0.08);border:1px solid rgba(220,38,38,0.2);border-radius:calc(var(--radius)*1.5);padding:8px 12px">';
    for (var pp = 0; pp < _k8sProblems.length; pp++) { var prb = _k8sProblems[pp]; h += '<div style="display:flex;align-items:center;gap:8px;padding:3px 0;font-size:12px"><span style="color:var(--red);font-weight:600">'+esc(prb.status)+'</span><span style="font-weight:500">'+esc(prb.name)+'</span><span style="color:var(--text-quaternary);font-size:11px">'+esc(prb.namespace)+'</span>'+(prb.restarts>0?'<span style="color:var(--amber);font-size:11px">'+prb.restarts+' restarts</span>':'')+'</div>'; }
    h += '</div></div>';
  }
  h += '</div>';

  // K8s per-node workloads
  var _k8sNodeNames = Object.keys(_k8sByNode).sort();
  for (var nni = 0; nni < _k8sNodeNames.length; nni++) {
    var nodeName = _k8sNodeNames[nni]; var nodePods = _k8sByNode[nodeName];
    var nodeInfo = null; for (var fi = 0; fi < (k8s ? k8s.nodes||[] : []).length; fi++) { if (k8s.nodes[fi].name === nodeName) { nodeInfo = k8s.nodes[fi]; break; } }
    h += '<div class="section-block" data-section="k8s_node_' + nni + '">';
    h += '<div>';
    h += '<div class="section-title">' + esc(nodeName) + ' <span style="font-size:11px;color:var(--text-quaternary);font-weight:400">' + nodePods.length + ' pods</span>';
    if (nodeInfo&&nodeInfo.roles) h+=' <span style="font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(94,106,210,0.1);color:var(--accent)">'+esc(nodeInfo.roles)+'</span>';
    h += '</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:10px 12px">';
    if (nodeInfo&&nodeInfo.disk_total>0) h+='<div style="margin-bottom:8px;font-size:10px;color:var(--text-quaternary)">'+k8sEphemeralText(nodeInfo)+'</div>';
    var nsPods = {}; for (var npi = 0; npi < nodePods.length; npi++) { var ns = nodePods[npi].namespace; if (!nsPods[ns]) nsPods[ns] = []; nsPods[ns].push(nodePods[npi]); }
    var nsKeys = Object.keys(nsPods).sort();
    for (var nsk = 0; nsk < nsKeys.length; nsk++) {
      h += '<div style="margin-bottom:6px"><div style="font-size:10px;color:var(--text-quaternary);text-transform:uppercase;letter-spacing:0.3px;margin-bottom:2px">' + esc(nsKeys[nsk]) + '</div>';
      for (var npj = 0; npj < nsPods[nsKeys[nsk]].length; npj++) { var pod = nsPods[nsKeys[nsk]][npj]; h += '<div style="display:flex;align-items:center;gap:6px;padding:2px 0;font-size:11px"><span style="width:6px;height:6px;border-radius:50%;background:var(--green);flex-shrink:0"></span><span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;flex:1">'+esc(pod.name)+'</span><span style="color:var(--text-quaternary);font-size:10px">'+esc(pod.ready)+'</span>'+(pod.restarts>0?'<span style="color:var(--amber);font-size:10px">'+pod.restarts+'r</span>':'')+'</div>'; }
      h += '</div>';
    }
    h += '</div></div>';
    h += '</div>';
  }

  // K8s Deployments
  h += '<div class="section-block" data-section="k8s_deployments">';
  if (k8sConnected && k8s.deployments && k8s.deployments.length > 0) {
    var unhealthyDeps = k8s.deployments.filter(function(d){ return d.unavailable > 0; });
    h += '<div>';
    h += '<div class="section-title">' + k8sTitle + ' Deployments (' + k8s.deployments.length + ')' + (unhealthyDeps.length > 0 ? ' <span style="color:var(--red)">' + unhealthyDeps.length + ' unhealthy</span>' : '') + '</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);overflow:hidden;max-height:250px;overflow-y:auto;scrollbar-width:thin">';
    h += '<table style="width:100%;font-size:12px;border-collapse:collapse"><tr style="color:var(--text-quaternary);font-size:10px;text-transform:uppercase;letter-spacing:0.5px;position:sticky;top:0;background:var(--bg-panel)"><th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Name</th><th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">NS</th><th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Ready</th><th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Strategy</th></tr>';
    for (var di = 0; di < k8s.deployments.length; di++) { var dep = k8s.deployments[di]; var dOk = dep.unavailable === 0 && dep.ready_replicas >= dep.replicas;
      h += '<tr><td style="padding:5px 8px;border-bottom:1px solid var(--border);font-weight:500;color:'+(dOk?'inherit':'var(--red)')+'">'+esc(dep.name)+'</td><td style="padding:5px 8px;border-bottom:1px solid var(--border);font-size:11px;color:var(--text-tertiary)">'+esc(dep.namespace)+'</td><td style="padding:5px 8px;border-bottom:1px solid var(--border);color:'+(dOk?'var(--green)':'var(--red)')+'">'+dep.ready_replicas+'/'+dep.replicas+'</td><td style="padding:5px 8px;border-bottom:1px solid var(--border);font-size:11px;color:var(--text-quaternary)">'+esc(dep.strategy||'')+'</td></tr>';
    }
    h += '</table></div></div>';
  }
  h += '</div>';

  // K8s Events
  h += '<div class="section-block" data-section="k8s_events">';
  if (k8sConnected && k8s.events && k8s.events.length > 0) {
    h += '<div>';
    h += '<div class="section-title">' + k8sTitle + ' Events (' + k8s.events.length + ' warnings)</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:8px;max-height:200px;overflow-y:auto;scrollbar-width:thin">';
    for (var ei = 0; ei < Math.min(k8s.events.length, 15); ei++) { var ev = k8s.events[ei];
      h += '<div style="font-size:11px;padding:4px 0;border-bottom:1px solid var(--border)"><span style="color:var(--amber);font-weight:600">' + esc(ev.reason) + '</span> <span style="color:var(--text-quaternary)">' + esc(ev.object) + '</span> <span style="color:var(--text-tertiary)">' + esc((ev.message || '').substring(0, 100)) + '</span></div>';
    }
    h += '</div></div>';
  }
  h += '</div>';

  return h;
};

/* ── Section: Processes ───────────────────────────────────────── */
sections.processes = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="processes">';
  var procs = (sn && sn.system && sn.system.top_processes) ? sn.system.top_processes : [];
  if (procs.length > 0) {
    var showCount = Math.min(procs.length, 10);
    h += '<div>';
    h += '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between"><span>Top Processes (' + procs.length + ')</span><a href="/stats#process-history" style="font-size:11px;color:var(--text-quaternary);text-decoration:none;font-weight:400;margin-left:16px;white-space:nowrap">View history &rarr;</a></div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);overflow:hidden">';
    h += '<table style="width:100%;font-size:12px;border-collapse:collapse">';
    h += '<tr style="color:var(--text-quaternary);font-size:10px;text-transform:uppercase;letter-spacing:0.5px">';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border);width:28px">#</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Process</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">Container</th>';
    h += '<th style="text-align:right;padding:6px 8px;border-bottom:1px solid var(--border)">CPU%</th>';
    h += '<th style="text-align:right;padding:6px 8px;border-bottom:1px solid var(--border)">Mem%</th>';
    h += '<th style="text-align:left;padding:6px 8px;border-bottom:1px solid var(--border)">User</th>';
    h += '</tr>';
    for (var pi = 0; pi < showCount; pi++) {
      var p = procs[pi];
      var cpuClass = p.cpu_percent >= 50 ? 'td-crit' : p.cpu_percent >= 20 ? 'td-warn' : '';
      var memClass = p.mem_percent >= 50 ? 'td-crit' : p.mem_percent >= 20 ? 'td-warn' : '';
      var containerTag = '';
      if (p.container_name) {
        containerTag = '<span style="display:inline-block;font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(94,106,210,0.15);color:var(--accent);white-space:nowrap">' + esc(p.container_name) + '</span>';
      } else {
        containerTag = '<span style="display:inline-block;font-size:10px;padding:1px 6px;border-radius:999px;background:rgba(128,128,128,0.12);color:var(--text-quaternary);white-space:nowrap">host</span>';
      }
      var cmdDisplay = p.command || '';
      if (cmdDisplay.length > 40) cmdDisplay = cmdDisplay.substring(0, 40) + '\u2026';
      var procName = (p.command || '').split('/').pop().split(' ')[0];
      var statsHref = '/stats?process=' + encodeURIComponent(procName) + '&amp;container=' + encodeURIComponent(p.container_name || '') + '#process-history';
      h += '<tr>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);color:var(--text-quaternary)">' + (pi + 1) + '</td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)"><a href="' + statsHref + '" style="display:block;font-weight:500;max-width:200px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:inherit;text-decoration:none" title="' + esc(p.command || '') + '">' + esc(cmdDisplay) + '</a></td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border)">' + containerTag + '</td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);text-align:right;font-family:var(--font-mono);font-size:11px" class="' + cpuClass + '">' + (p.cpu_percent || 0).toFixed(1) + '</td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);text-align:right;font-family:var(--font-mono);font-size:11px" class="' + memClass + '">' + (p.mem_percent || 0).toFixed(1) + '</td>';
      h += '<td style="padding:5px 8px;border-bottom:1px solid var(--border);color:var(--text-tertiary);font-size:11px">' + esc(p.user || '') + '</td>';
      h += '</tr>';
    }
    h += '</table>';
    h += '</div>';
    if (procs.length > showCount) {
      h += '<div style="text-align:center;padding:6px 0;font-size:11px;color:var(--text-quaternary)">' + (procs.length - showCount) + ' more processes not shown</div>';
    }
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Section: Parity ─────────────────────────────────────────── */
sections.parity = function(sn) {
  var esc = util.esc;
  var h = '';
  h += '<div class="section-block" data-section="parity">';
  var parity = sn ? sn.parity : null;
  if (parity && parity.history && parity.history.length > 0) {
    h += '<div>';
    h += '<div class="section-title" style="display:flex;align-items:center;justify-content:space-between"><span>Parity History</span><a href="/parity" style="font-size:11px;color:var(--text-quaternary);text-decoration:none;font-weight:400;margin-left:16px;white-space:nowrap">View all &rarr;</a></div>';
    h += '<div style="font-size:12px;color:var(--text-tertiary);margin-bottom:8px">Status: ' + esc(parity.status || "idle") + '</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px">';
    h += '<div style="display:flex;gap:8px;overflow-x:auto;padding-bottom:6px;scrollbar-width:thin">';
    var sorted = parity.history.slice().sort(function(a,b){ return (b.date||"").localeCompare(a.date||""); });
    for (var pi = 0; pi < sorted.length; pi++) {
      var pc = sorted[pi];
      var hasErr = pc.errors > 0;
      var dur = pc.duration_seconds > 0 ? (pc.duration_seconds >= 3600 ? Math.floor(pc.duration_seconds/3600)+'h '+Math.round((pc.duration_seconds%3600)/60)+'m' : Math.round(pc.duration_seconds/60)+'m') : '\u2014';
      h += '<a href="/parity" style="text-decoration:none;flex-shrink:0">';
      h += '<div style="background:var(--bg-panel);border:1px solid '+(hasErr?'var(--red)':'var(--border)')+';border-radius:10px;padding:8px 14px;min-width:120px;cursor:pointer;transition:border-color 0.15s">';
      h += '<div style="font-size:12px;font-weight:600;color:var(--text-primary)">' + esc(pc.date) + '</div>';
      h += '<div style="font-size:11px;color:var(--text-tertiary);margin-top:2px">' + dur + ' &middot; ' + (pc.speed_mb_s||0).toFixed(0) + ' MB/s</div>';
      h += '<div style="font-size:11px;margin-top:2px;font-weight:600;color:'+(hasErr?'var(--red)':'var(--green)')+'">'+( hasErr ? pc.errors+' errors' : 'Clean' )+'</div>';
      h += '</div></a>';
    }
    h += '</div>';
    h += '</div>';
    h += '</div>';
  } else if (parity && parity.status) {
    h += '<div>';
    h += '<div class="section-title">Parity</div>';
    h += '<div style="background:var(--bg-panel);border:1px solid var(--border);border-radius:calc(var(--radius)*1.5);padding:12px;font-size:12px;color:var(--text-tertiary)">Status: ' + esc(parity.status) + ' &middot; No parity check history found</div>';
    h += '</div>';
  }
  h += '</div>';
  return h;
};

/* ── Chart Loaders ───────────────────────────────────────────── */
var charts = {};

charts.loadGPU = function(hours, save) {
  if (save) { polling.saveChartRange(hours); charts.loadContainers(hours); charts.loadSpeedTest(hours); }
  var btns = document.querySelectorAll(".gpu-range-btn");
  for (var b = 0; b < btns.length; b++) {
    var btn = btns[b];
    if (parseInt(btn.getAttribute("data-hours")) === hours) {
      btn.style.background = "var(--bg-elevated)"; btn.style.color = "var(--text-secondary)"; btn.classList.add("active");
    } else {
      btn.style.background = "transparent"; btn.style.color = "var(--text-tertiary)"; btn.classList.remove("active");
    }
  }
  fetch("/api/v1/history/gpu?hours=" + hours)
    .then(function(r) { return r.json(); })
    .then(function(points) {
      if (!points || !points.length || !window.NasChart) return;
      var byGPU = {};
      for (var i = 0; i < points.length; i++) { var p = points[i]; if (!byGPU[p.gpu_index]) byGPU[p.gpu_index] = []; byGPU[p.gpu_index].push(p); }
      for (var idx in byGPU) {
        var canvasId = "gpu-chart-" + idx;
        var el = document.getElementById(canvasId);
        if (!el) continue;
        var data = byGPU[idx];
        var usageData = data.map(function(p) { return p.usage_percent; });
        var labels = data.map(function(p) { var d = new Date(p.timestamp); if (hours <= 1) return d.getHours() + ":" + ("0" + d.getMinutes()).slice(-2); if (hours <= 24) return d.getHours() + ":00"; return (d.getMonth()+1) + "/" + d.getDate(); });
        try { NasChart.area(canvasId, { datasets: [{ data: usageData, color: "#8b5cf6", label: "GPU %" }], labels: labels, yMax: 100, fluid: true, height: 60, showDots: false, margins: { top: 4, bottom: 16, left: 30, right: 8 } }); } catch(e) {}
      }
    })
    .catch(function() {});
};

charts.loadContainers = function(hours, save) {
  if (save) { polling.saveChartRange(hours); charts.loadGPU(hours); charts.loadSpeedTest(hours); }
  var btns = document.querySelectorAll(".cmetrics-range-btn");
  for (var b = 0; b < btns.length; b++) {
    var btn = btns[b];
    if (parseInt(btn.getAttribute("data-hours")) === hours) {
      btn.style.background = "var(--bg-elevated)"; btn.style.color = "var(--text-secondary)"; btn.classList.add("active");
    } else {
      btn.style.background = "transparent"; btn.style.color = "var(--text-tertiary)"; btn.classList.remove("active");
    }
  }
  fetch("/api/v1/history/containers?hours=" + hours)
    .then(function(r) { return r.json(); })
    .then(function(points) {
      if (!points || !points.length || !window.NasChart) return;
      var byName = {};
      for (var i = 0; i < points.length; i++) { var p = points[i]; if (!byName[p.name]) byName[p.name] = []; byName[p.name].push(p); }
      var canvases = document.querySelectorAll("[id^='cmetrics-chart-']");
      for (var ci = 0; ci < canvases.length; ci++) {
        var el = canvases[ci];
        var cname = el.getAttribute("data-container");
        if (!cname || !byName[cname]) continue;
        var data = byName[cname];
        var cpuData = data.map(function(p) { return p.cpu_percent; });
        var memData = data.map(function(p) { return p.mem_mb; });
        var labels = data.map(function(p) { var d = new Date(p.timestamp); if (hours <= 1) return d.getHours() + ":" + ("0" + d.getMinutes()).slice(-2); if (hours <= 24) return d.getHours() + ":00"; return (d.getMonth()+1) + "/" + d.getDate(); });
        try { NasChart.area(el.id, { datasets: [{ data: cpuData, color: "#3b82f6", label: "CPU %" }, { data: memData, color: "#8b5cf6", label: "Mem MB" }], labels: labels, fluid: true, height: 60, showDots: false, margins: { top: 4, bottom: 16, left: 30, right: 8 } }); } catch(e) {}
      }
    })
    .catch(function() {});
};

/* ── Live speed test (PRD #283, issues #285, #304 and #346) ────
   speedtestLive owns the EventSource lifecycle for live-progress
   streaming. Wire format matches the Go SSE handler verbatim:
   start -> phase_change -> sample(s) -> result, cancelled or error
   -> end. The card shows the run in the shared NasSpeedLive panel
   from /js/charts.js, the same one the Settings Test button uses:
   a phase stepper, live readouts and a download/upload chart.

   The panel keeps the run in JS. sections.speedtest only emits an
   empty #speedtest-live, and redraw() refills it after every render,
   so a dashboard re-render mid-test doesn't lose the chart. After the
   test the chart and result stay in the card until Close, the next
   test or a page reload.

   Public surface (for tests + external callers):
     window.speedtestLive.attach(testId)  - attach to existing test
     window.speedtestLive.runNow()        - POST /run + attach
     window.speedtestLive.cancel()        - POST /cancel/{id}
     window.speedtestLive.detach()        - close stream + hide panel
     window.speedtestLive.redraw()        - refill the panel after a render
*/
var speedtestLive = (function() {
  var state = {
    es: null,
    testId: null,
    result: null,
    error: '',
    cancelled: false,
    seconds: 0,
    autoAttachedFor: null
  };
  var panel = window.NasSpeedLive ? window.NasSpeedLive.create({
    id: 'speedtest-live',
    compact: true,
    stopLabel: 'Cancel',
    onStop: function() { cancel(); },
    onClose: function() { detach(); }
  }) : null;

  function closeStream() {
    if (state.es) { try { state.es.close(); } catch (e) {} state.es = null; }
  }
  /* The card's figures (or empty-state copy) hide while the panel is
     open: the panel shows the same numbers for the newest test. The
     history chart stays, set apart so it doesn't read as part of the
     run. */
  function syncCard() {
    var open = !!(panel && panel.isOpen());
    var nodes = document.querySelectorAll('[data-speedtest-summary]');
    for (var i = 0; i < nodes.length; i++) nodes[i].hidden = open;
    var hist = document.querySelectorAll('[data-speedtest-history]');
    for (var j = 0; j < hist.length; j++) {
      hist[j].style.borderTop = open ? '1px solid var(--border)' : '';
      hist[j].style.paddingTop = open ? '10px' : '';
      var label = hist[j].querySelector('[data-speedtest-history-label]');
      if (label) label.hidden = !open;
    }
  }
  function setCancelEnabled(enabled, label) {
    /* Cancel button (issue #304) — enabled while a test is in flight,
       disabled when idle/completed. The label flips to "Cancelling..."
       between the click and the SSE cancelled event so the user sees
       immediate feedback even if the server takes a beat to abort. */
    if (panel) panel.setStop(enabled, label);
  }
  function begin(startedAt) {
    state.result = null;
    state.error = '';
    state.cancelled = false;
    state.seconds = 0;
    if (panel) panel.start({ startedAt: startedAt });
    syncCard();
  }

  function onStart(data) {
    state.testId = data.test_id;
    begin(data.started_at);
    /* Issue #304 — Cancel button is enabled the moment a test starts
       streaming; it returns to disabled on end/error/cancelled. */
    setCancelEnabled(true, 'Cancel');
  }
  function onPhaseChange(data) {
    if (panel) panel.phase(data.phase);
  }
  function onSample(data) {
    if (panel) panel.sample(data);
  }
  function onResult(data) {
    state.result = data;
  }
  function onEnd(data) {
    if (data && data.duration_seconds > 0) state.seconds = data.duration_seconds;
    finish();
  }
  function onError(data) {
    state.error = (data && data.message) ? data.message : 'Lost the connection to the speed test.';
    finish();
  }
  /* Issue #304 — server confirmed the cancel; the end event that
     follows settles the panel as stopped. */
  function onCancelled(data) {
    state.cancelled = true;
    setCancelEnabled(false, 'Cancel');
  }

  function finish() {
    closeStream();
    state.testId = null;
    setCancelEnabled(false, 'Cancel');
    if (!panel || !panel.isRunning()) return;
    var r = state.result;
    panel.finish({
      outcome: r ? 'complete' : (state.cancelled ? 'stopped' : 'failed'),
      seconds: state.seconds,
      download: r ? r.download_mbps : null,
      upload: r ? r.upload_mbps : null,
      latency: r ? r.latency_ms : null
    });
    panel.result(resultSummary(r));
    if (r) refreshCard();
  }
  /* The scheduler has saved the result before the stream ends, so a
     fresh snapshot already has it. Rebuild only this card's title row
     and body from it, which brings the figures and history chart up to
     date behind the panel. A full dashboard render would fade every
     section in again and reset the scroll position. The title row's
     drag handle (added by NasDrag) stays. */
  function refreshCard() {
    util.fetchJSON('/api/v1/snapshot/latest').then(function(snap) {
      _snapshotData = snap;
      var card = document.querySelector('.section-block[data-section="speedtest"]');
      var oldTitle = card && card.querySelector('.section-title');
      if (!oldTitle) return;
      var fresh = document.createElement('div');
      fresh.innerHTML = sections.speedtest(snap);
      var newTitle = fresh.querySelector('.section-title');
      if (!newTitle) return;
      var newBody = newTitle.nextElementSibling;
      var titleBox = oldTitle.parentNode.classList.contains('section-title-row') ? oldTitle.parentNode : oldTitle;
      var oldBody = titleBox.nextElementSibling;
      oldTitle.parentNode.replaceChild(newTitle, oldTitle);
      if (oldBody && newBody) oldBody.parentNode.replaceChild(newBody, oldBody);
      redraw();
      charts.loadSpeedTest(_chartRange);
    }).catch(function() {});
  }
  function resultSummary(r) {
    var lines = [];
    if (r) {
      var meta = [];
      if (r.jitter_ms > 0) meta.push('Jitter ' + r.jitter_ms.toFixed(1) + ' ms');
      if (r.server_name) meta.push(r.server_name);
      if (r.isp) meta.push(r.isp);
      if (r.engine) meta.push(r.engine === 'speedtest_go' ? 'speedtest-go' : 'Ookla CLI');
      if (meta.length) lines.push({ text: meta.join(' · ') });
    } else if (!state.cancelled) {
      lines.push({ tone: 'warn', text: state.error || 'The speed test failed.' });
    }
    return { lines: lines };
  }

  function attach(testId) {
    closeStream();
    state.testId = testId;
    if (typeof EventSource === 'undefined') return;
    var es = new EventSource('/api/v1/speedtest/stream/' + testId);
    state.es = es;
    es.addEventListener('start', function(e) { try { onStart(JSON.parse(e.data)); } catch (err) {} });
    es.addEventListener('phase_change', function(e) { try { onPhaseChange(JSON.parse(e.data)); } catch (err) {} });
    es.addEventListener('sample', function(e) { try { onSample(JSON.parse(e.data)); } catch (err) {} });
    es.addEventListener('result', function(e) { try { onResult(JSON.parse(e.data)); } catch (err) {} });
    es.addEventListener('end', function(e) { var d = null; try { d = JSON.parse(e.data); } catch (err) {} onEnd(d); });
    es.addEventListener('cancelled', function(e) { try { onCancelled(JSON.parse(e.data)); } catch (err) { onCancelled({}); } });
    /* The server's error event carries a message; the browser's own
       error event (connection lost) has no data. */
    es.addEventListener('error', function(e) { if (es !== state.es) return; try { onError(e.data ? JSON.parse(e.data) : {}); } catch (err) { onError({}); } });
    if (panel && !panel.isRunning()) begin();
    /* Issue #304 — attach() may be called for a test that is already
       in flight (auto-attach on dashboard load); the Cancel button
       must be live immediately, not wait for the start event. */
    setCancelEnabled(true, 'Cancel');
  }
  /* Issue #304 — fire-and-forget cancel. The SSE stream's cancelled
     event is the authoritative signal that finalises the panel; this
     just sends the request and flips the button to a transient
     "Cancelling..." label so the user sees immediate feedback. */
  function cancel() {
    if (!state.testId) return;
    setCancelEnabled(false, 'Cancelling...');
    fetch('/api/v1/speedtest/cancel/' + state.testId, { method: 'POST', headers: { 'X-Requested-With': 'nas-doctor' } })
      .catch(function() {
        /* If the request itself fails (offline, etc.) re-enable the
           button so the user can retry. The SSE stream's terminal
           event will eventually finalise the state regardless. */
        setCancelEnabled(true, 'Cancel');
      });
  }
  /* The panel opens on the click, before the server answers, and shows
     why when the test can't start. */
  function runNow() {
    if (state.testId && panel && panel.isRunning()) return;
    begin();
    setCancelEnabled(false, 'Cancel');
    fetch('/api/v1/speedtest/run', { method: 'POST', headers: { 'X-Requested-With': 'nas-doctor' } })
      .then(function(r) {
        return r.json().catch(function() { return {}; }).then(function(body) {
          if (!r.ok || !body || !body.test_id) throw new Error((body && body.error) || ('HTTP ' + r.status));
          attach(body.test_id);
        });
      })
      .catch(function(e) {
        state.error = 'Could not start the speed test: ' + ((e && e.message) || 'network error');
        finish();
      });
  }
  function detach() {
    closeStream();
    state.testId = null;
    if (panel) panel.hide();
    syncCard();
  }
  function redraw() {
    if (panel) panel.redraw();
    syncCard();
  }

  // Auto-attach on dashboard load: if the latest snapshot indicates a
  // test is running (LastAttempt.status === "pending"), open the
  // EventSource using the most recent test_id. We don't know the
  // test_id from the snapshot — POST /run is idempotent, so we call
  // it: it returns the in-flight test's id without starting a new
  // one. Only once per pending attempt, though: a later render of the
  // same cached snapshot must not POST again, because by then the test
  // may have finished and the POST would start a new one.
  function autoAttachIfRunning(snapshot) {
    var spd = snapshot && snapshot.speed_test;
    var att = spd && spd.last_attempt;
    if (!att || att.status !== 'pending') return;
    if (state.es || (panel && panel.isRunning())) return;
    var key = att.timestamp || 'pending';
    if (state.autoAttachedFor === key) return;
    state.autoAttachedFor = key;
    runNow();
  }

  // Wire up the Run-now button. Uses event delegation on body so a
  // re-render (which destroys the in-place button) doesn't lose the
  // listener. The panel's own Cancel/Close button calls onStop and
  // onClose above.
  if (typeof document !== 'undefined' && document.body) {
    document.body.addEventListener('click', function(e) {
      var t = e.target;
      if (!t || !t.getAttribute) return;
      if (t.getAttribute('data-action') === 'speedtest-run-now') runNow();
    });
  }

  return { attach: attach, runNow: runNow, cancel: cancel, detach: detach, redraw: redraw, autoAttachIfRunning: autoAttachIfRunning };
})();
window.speedtestLive = speedtestLive;

/* The speed-test history chart follows the dashboard's chart range, but
   tests usually run a few times a day or less, so 1H is often empty or
   holds only the test you just ran. A line needs two points: when the
   chosen window has fewer than two tests the chart widens to the next
   one that has two (24 hours, 7 days, then the API's 30-day cap) and
   says so under the chart. */
var SPEEDTEST_FALLBACK_HOURS = [24, 168, 720];
var _speedTestHistorySeq = 0;
function speedtestWindowLabel(hours) {
  if (hours <= 1) return 'hour';
  if (hours <= 24) return '24 hours';
  if (hours <= 168) return '7 days';
  return '30 days';
}

charts.loadSpeedTest = function(hours, save) {
  if (save) { polling.saveChartRange(hours); charts.loadGPU(hours); charts.loadContainers(hours); }
  var btns = document.querySelectorAll(".st-range-btn");
  for (var b = 0; b < btns.length; b++) {
    var btn = btns[b];
    if (parseInt(btn.getAttribute("data-hours")) === hours) {
      btn.style.background = "var(--bg-elevated)"; btn.style.color = "var(--text-secondary)";
    } else {
      btn.style.background = "transparent"; btn.style.color = "var(--text-tertiary)";
    }
  }
  var windows = [hours];
  for (var w = 0; w < SPEEDTEST_FALLBACK_HOURS.length; w++) {
    if (SPEEDTEST_FALLBACK_HOURS[w] > hours) windows.push(SPEEDTEST_FALLBACK_HOURS[w]);
  }
  var seq = ++_speedTestHistorySeq, askedCount = 0;
  function tryWindow(k) {
    return fetch("/api/v1/history/speedtest?hours=" + windows[k])
      .then(function(r) { return r.json(); })
      .then(function(points) {
        if (seq !== _speedTestHistorySeq) return;
        /* Cancelled tests (#304) are stored as all-zero rows; they
           aren't measurements, so they don't count or plot. */
        points = (points || []).filter(function(p) { return p.download_mbps > 0 || p.upload_mbps > 0; });
        if (k === 0) askedCount = points.length;
        if (points.length < 2 && k + 1 < windows.length) return tryWindow(k + 1);
        charts.drawSpeedTestHistory(points, hours, windows[k], askedCount);
      });
  }
  tryWindow(0).catch(function() {});
};

charts.drawSpeedTestHistory = function(points, asked, shown, askedCount) {
  var canvas = document.getElementById("speedtest-chart");
  var note = document.getElementById("speedtest-chart-note");
  if (!canvas) return;
  if (!points.length) {
    canvas.style.display = "none";
    if (note) { note.textContent = "No speed tests in the last " + speedtestWindowLabel(shown) + "."; note.hidden = false; }
    return;
  }
  canvas.style.display = "";
  if (note) {
    note.textContent = shown === asked ? "" : (askedCount === 1 ? "One test" : "No tests") + " in the last " + speedtestWindowLabel(asked) + ", showing the last " + speedtestWindowLabel(shown) + ".";
    note.hidden = shown === asked;
  }
  if (!window.NasChart) return;
  var dlData = points.map(function(p) { return p.download_mbps; });
  var ulData = points.map(function(p) { return p.upload_mbps; });
  var labels = points.map(function(p) { var d = new Date(p.timestamp); if (shown <= 1) return d.getHours() + ":" + ("0" + d.getMinutes()).slice(-2); if (shown <= 24) return d.getHours() + ":00"; return (d.getMonth()+1) + "/" + d.getDate(); });
  try { NasChart.area("speedtest-chart", { datasets: [{ data: dlData, color: "#3b82f6", label: "Download" }, { data: ulData, color: "#8b5cf6", label: "Upload" }], labels: labels, fluid: true, height: 80, showDots: true, margins: { top: 4, bottom: 16, left: 40, right: 8 } }); } catch(e) {}
};

charts.loadSparklines = function(snapshot) {
  fetch("/api/v1/sparklines")
    .then(function(r) { return r.json(); })
    .then(function(data) {
      if (data.system && data.system.length >= 2 && window.NasChart) {
        var cpuData = data.system.map(function(p) { return p.cpu_usage; });
        var memData = data.system.map(function(p) { return p.mem_percent; });
        var ioData = data.system.map(function(p) { return p.io_wait; });
        try { NasChart.sparkline("spark-cpu", { data: cpuData, color: "#5e6ad2", width: 48, height: 20 }); } catch(e) {}
        try { NasChart.sparkline("spark-mem", { data: memData, color: "#7170ff", width: 48, height: 20 }); } catch(e) {}
        try { NasChart.sparkline("spark-io", { data: ioData, color: "#f59e0b", width: 48, height: 20 }); } catch(e) {}
      }
      if (data.disks && window.NasChart) {
        var smart = snapshot ? (snapshot.smart || []) : [];
        for (var i = 0; i < smart.length; i++) {
          var serial = smart[i].serial || "";
          var diskData = null;
          for (var d = 0; d < data.disks.length; d++) {
            if (data.disks[d].serial === serial) { diskData = data.disks[d]; break; }
          }
          if (diskData && diskData.temps && diskData.temps.length >= 2) {
            var temps = diskData.temps.map(function(p) { return p.temp; });
            var maxT = Math.max.apply(null, temps);
            var color = maxT >= 55 ? "#ef4444" : maxT >= 45 ? "#f59e0b" : "#22c55e";
            try { NasChart.sparkline("spark-temp-" + i, { data: temps, color: color, width: 70, height: 24 }); } catch(e) {}
          }
        }
      }
    })
    .catch(function() {});
  _chartRange = (_statusData && _statusData.chart_range_hours) || 1;
  charts.loadGPU(_chartRange);
  charts.loadContainers(_chartRange);
  charts.loadSpeedTest(_chartRange);
  // The render just replaced the speed-test card's markup; refill its
  // live panel from the run kept in JS (issue #346 follow-up).
  try { speedtestLive.redraw(); } catch(e) {}
  // PRD #283 / issue #285: auto-attach the live panel on dashboard
  // load if a test is in flight (status === 'pending' on the cached
  // snapshot). idempotent /run returns the existing test_id without
  // starting a new run.
  try { speedtestLive.autoAttachIfRunning(snapshot); } catch(e) {}
};

/* ── NasScrollFade ───────────────────────────────────────────── */
var NasScrollFade = {
  _done: [],
  _heights: {},
  _saveTimer: null,
  init: function() {
    for (var i = 0; i < this._done.length; i++) { try { this._done[i](); } catch(e) {} }
    this._done = [];
    this._heights = (_statusData && _statusData.section_heights) ? JSON.parse(JSON.stringify(_statusData.section_heights)) : {};
    var candidates = document.querySelectorAll('.table-wrap, .table-container, [style*="overflow-x:auto"], [style*="overflow-x: auto"]');
    for (var j = 0; j < candidates.length; j++) this._setupH(candidates[j]);
    var blocks = document.querySelectorAll('.section-block');
    for (var k = 0; k < blocks.length; k++) {
      if (blocks[k].offsetHeight > 60) this._setupV(blocks[k]);
    }
  },
  _bg: function(el) {
    for (var n = el; n && n !== document.body; n = n.parentElement) {
      var bg = getComputedStyle(n).backgroundColor;
      if (bg && bg !== 'rgba(0, 0, 0, 0)' && bg !== 'transparent') return bg;
    }
    return getComputedStyle(document.body).backgroundColor || '#0a0a1a';
  },
  _saveHeights: function() {
    var self = this;
    if (self._saveTimer) clearTimeout(self._saveTimer);
    self._saveTimer = setTimeout(function() {
      fetch("/api/v1/settings/section-heights", { method: "PUT", headers: {"Content-Type":"application/json"}, body: JSON.stringify(self._heights) }).catch(function() {});
    }, 500);
  },
  _setupH: function(scrollEl) {
    if (scrollEl._sfH) return; scrollEl._sfH = true;
    var hasBg = getComputedStyle(scrollEl).backgroundColor;
    var container = (hasBg && hasBg !== 'rgba(0, 0, 0, 0)' && hasBg !== 'transparent') ? scrollEl : scrollEl.parentElement;
    var bg = this._bg(container);
    container.style.position = 'relative';
    var fL = document.createElement('div'); fL.className = 'sf sf-h sf-l';
    var fR = document.createElement('div'); fR.className = 'sf sf-h sf-r';
    fL.style.background = 'linear-gradient(to right, ' + bg + ', transparent)';
    fR.style.background = 'linear-gradient(to left, ' + bg + ', transparent)';
    container.appendChild(fL); container.appendChild(fR);
    var update = function() {
      fL.classList.toggle('show', scrollEl.scrollLeft > 2);
      fR.classList.toggle('show', scrollEl.scrollWidth - scrollEl.clientWidth - scrollEl.scrollLeft > 2);
    };
    scrollEl.addEventListener('scroll', update, { passive: true });
    update();
    if (window.ResizeObserver) new ResizeObserver(update).observe(scrollEl);
    this._done.push(function() { fL.remove(); fR.remove(); });
  },
  _setupV: function(block) {
    if (block._sfV) return; block._sfV = true;
    var self = this;
    var key = block.getAttribute('data-section') || ('blk-' + Math.random().toString(36).slice(2, 8));
    var bg = this._bg(block);
    var fB = document.createElement('div'); fB.className = 'sf sf-v sf-b';
    fB.style.background = 'linear-gradient(to top, ' + bg + ', transparent)';
    block.appendChild(fB);
    var handle = document.createElement('div'); handle.className = 'sb-handle';
    block.appendChild(handle);
    if (self._heights[key]) {
      block.classList.add('sb-resized');
      block.style.height = self._heights[key] + 'px';
      block.style.overflow = 'hidden';
    }
    var startY, startH;
    function onMove(e) {
      var dy = (e.touches ? e.touches[0].clientY : e.clientY) - startY;
      block.style.height = Math.max(60, startH + dy) + 'px';
    }
    function onUp() {
      document.removeEventListener('mousemove', onMove);
      document.removeEventListener('mouseup', onUp);
      document.removeEventListener('touchmove', onMove);
      document.removeEventListener('touchend', onUp);
      document.body.style.userSelect = '';
      document.body.style.cursor = '';
      var h = parseInt(block.style.height);
      if (h > 0) { self._heights[key] = h; } else { delete self._heights[key]; }
      self._saveHeights();
      updateFade();
    }
    function onDown(e) {
      e.preventDefault();
      startY = e.touches ? e.touches[0].clientY : e.clientY;
      startH = block.offsetHeight;
      if (!block.classList.contains('sb-resized')) {
        block.classList.add('sb-resized');
        block.style.height = startH + 'px';
        block.style.overflow = 'hidden';
      }
      document.body.style.userSelect = 'none';
      document.body.style.cursor = 'ns-resize';
      document.addEventListener('mousemove', onMove);
      document.addEventListener('mouseup', onUp);
      document.addEventListener('touchmove', onMove, { passive: false });
      document.addEventListener('touchend', onUp);
    }
    handle.addEventListener('mousedown', onDown);
    handle.addEventListener('touchstart', onDown, { passive: false });
    handle.addEventListener('dblclick', function() {
      block.classList.remove('sb-resized');
      block.style.height = ''; block.style.overflow = '';
      delete self._heights[key];
      self._saveHeights();
      updateFade();
    });
    function updateFade() {
      var overflows = block.classList.contains('sb-resized') && block.scrollHeight > block.clientHeight + 4;
      fB.classList.toggle('show', overflows);
      if (overflows) block.style.overflow = 'auto';
    }
    block.addEventListener('scroll', function() { updateFade(); }, { passive: true });
    if (window.ResizeObserver) new ResizeObserver(updateFade).observe(block);
    updateFade();
    this._done.push(function() { fB.remove(); handle.remove(); block.classList.remove('sb-resized'); block.style.height = ''; block.style.overflow = ''; });
  }
};

/* ── Section Distribution ────────────────────────────────────── */
function distributeSections() {
  var staging = document.getElementById("section-staging");
  var colL = document.getElementById("col-left");
  var colR = document.getElementById("col-right");
  if (!staging || !colL || !colR) return;

  var sec = (_statusData && _statusData.sections) ? _statusData.sections : {};
  var numCols = sec.dash_columns || 3;
  if (numCols < 1) numCols = 3;
  var container = document.querySelector(".container");
  var twoCol = document.getElementById("two-col");
  if (numCols >= 3 && container) container.classList.add("dash-wide");
  else if (container) container.classList.remove("dash-wide");
  // The themes size the grid from --dash-cols and drop to one column at
  // 900px and below. An inline grid-template-columns would beat that
  // media query and squeeze every column onto a phone screen.
  if (twoCol) twoCol.style.setProperty("--dash-cols", String(numCols));

  var allCols = [colL, colR];
  for (var ci = 3; ci <= numCols; ci++) {
    var extraCol = document.getElementById("col-" + ci);
    if (extraCol) allCols.push(extraCol);
  }
  var sectionMap = {
    "findings": sec.findings !== false,
    "drives": sec.disk_space !== false || sec.smart !== false,
    "docker": sec.docker !== false,
    "container_metrics": sec.container_metrics !== false,
    "zfs": sec.zfs !== false,
    "gpu": sec.gpu !== false,
    "ups": sec.ups !== false,
    "backup": sec.backup !== false,
    "services": true,
    "processes": sec.processes !== false,
    "network": sec.network !== false,
    "speedtest": sec.speedtest !== false,
    "tunnels": sec.tunnels !== false,
    "proxmox": sec.proxmox !== false,
    "kubernetes": sec.kubernetes !== false,
    "k8s_nodes": sec.kubernetes !== false,
    "k8s_problems": sec.kubernetes !== false,
    "k8s_deployments": sec.kubernetes !== false,
    "k8s_events": sec.kubernetes !== false,
    "parity": sec.parity !== false
  };

  var blocks = staging.querySelectorAll(".section-block");
  if (blocks.length === 0) return;

  var blockMap = {};
  var visibleItems = [];
  for (var i = 0; i < blocks.length; i++) {
    var name = blocks[i].getAttribute("data-section");
    var resolved = sectionMap[name];
    if (resolved === undefined && name && name.indexOf("k8s_node_") === 0) resolved = sec.kubernetes !== false;
    if (resolved === false) continue;
    if (blocks[i].offsetHeight < 10) continue;
    blockMap[name] = blocks[i];
    visibleItems.push({ el: blocks[i], name: name, h: blocks[i].offsetHeight });
  }

  window._serverSectionOrder = (_statusData && _statusData.section_order) || null;

  if (!window.NasDrag || !NasDrag.applySavedOrder(blockMap, visibleItems, allCols)) {
    var colHeights = allCols.map(function() { return 0; });
    for (var j = 0; j < visibleItems.length; j++) {
      var minIdx = 0;
      for (var k = 1; k < colHeights.length; k++) {
        if (colHeights[k] < colHeights[minIdx]) minIdx = k;
      }
      allCols[minIdx].appendChild(visibleItems[j].el);
      colHeights[minIdx] += visibleItems[j].h;
    }
  }

  staging.parentNode.removeChild(staging);

  if (window.NasDrag) NasDrag.init();
  if (window.NasSwipe) NasSwipe.init();
  initSortBars();
  NasScrollFade.init();
  document.addEventListener("click", function(e) {
    var row = e.target.closest("[data-sc-filter]");
    if (row) window.location.href = "/service-checks?filter=" + encodeURIComponent(row.getAttribute("data-sc-filter"));
  });
}

/* ── Sort Bars ───────────────────────────────────────────────── */
function initSortBars() {
  if (!window.NasSort) return;
  var prefs = NasSort.getPrefs();

  var findingsMount = document.getElementById("findings-sort-mount");
  if (findingsMount) {
    NasSort.renderSortBar({
      container: findingsMount,
      options: [
        { key: "severity", label: "Severity" },
        { key: "date", label: "Newest" },
        { key: "category", label: "Category" }
      ],
      active: prefs.findings || "severity",
      onSort: function(key) { prefs.findings = key; NasSort.savePrefs(prefs); polling.loadAll(); }
    });
  }

  var drivesMount = document.getElementById("drives-sort-mount");
  if (drivesMount) {
    NasSort.renderSortBar({
      container: drivesMount,
      options: [
        { key: "device", label: "Device" },
        { key: "temp", label: "Temp" },
        { key: "age", label: "Age" },
        { key: "size", label: "Size" },
        { key: "health", label: "Health" }
      ],
      active: prefs.drives || "device",
      onSort: function(key) { prefs.drives = key; NasSort.savePrefs(prefs); polling.loadAll(); }
    });
  }
}

/* ── Global event bindings ───────────────────────────────────── */
function setupGlobals() {
  // Severity filters
  try { window._findingSevFilters = JSON.parse(localStorage.getItem("nas-doctor-sev-filters")) || {}; } catch(e) { window._findingSevFilters = {}; }
  window._toggleSevFilter = function(sev) {
    window._findingSevFilters[sev] = !window._findingSevFilters[sev];
    if (!window._findingSevFilters[sev]) delete window._findingSevFilters[sev];
    try { localStorage.setItem("nas-doctor-sev-filters", JSON.stringify(window._findingSevFilters)); } catch(e) {}
    if (_renderFn) _renderFn();
  };
  window._clearSevFilters = function() {
    window._findingSevFilters = {};
    try { localStorage.removeItem("nas-doctor-sev-filters"); } catch(e) {}
    if (_renderFn) _renderFn();
  };

  window._dismissFinding = function(title, skipReload) {
    fetch("/api/v1/findings/dismiss", { method: "POST", headers: {"Content-Type":"application/json"}, body: JSON.stringify({title: title}) })
      .then(function() { if (!skipReload) polling.loadAll(); })
      .catch(function() {});
  };

  window._toggleFinding = function(el) {
    var all = document.querySelectorAll(".finding");
    for (var i = 0; i < all.length; i++) {
      if (all[i] !== el) all[i].classList.remove("active");
    }
    el.classList.toggle("active");
  };

  window._triggerScan = function() { polling.triggerScan(); };

  // Global chart loaders (called from onclick attributes in range buttons)
  window.loadGPUChart = function(hours, save) { charts.loadGPU(hours, save); };
  window.loadContainerChart = function(hours, save) { charts.loadContainers(hours, save); };
  window.loadSpeedTestChart = function(hours, save) { charts.loadSpeedTest(hours, save); };

  // Refresh indicator timer — ticks the "X ago" text next to the Last
  // scan timestamp. Elapsed time is computed from the actual scan
  // timestamp (_statusData.last_scan, RFC3339) rather than from
  // page-load / last-poll time; see issue #179. If we counted from
  // _lastFetchTime, opening the page 10 minutes after a scan would
  // show "just now" and a refresh would reset the counter — the
  // exact bug the user reported.
  setInterval(function() {
    var el = document.getElementById("refresh-ago");
    if (!el) return;
    var scanTs = _statusData && _statusData.last_scan;
    if (!scanTs) { el.textContent = ""; return; }
    var scanMs = new Date(scanTs).getTime();
    if (!scanMs || isNaN(scanMs)) { el.textContent = ""; return; }
    var secs = Math.round((Date.now() - scanMs) / 1000);
    if (secs < 0) secs = 0; // clock skew guard
    if (secs < 5) el.textContent = "just now";
    else if (secs < 60) el.textContent = secs + "s ago";
    else if (secs < 3600) el.textContent = Math.floor(secs / 60) + "m ago";
    else if (secs < 86400) el.textContent = Math.floor(secs / 3600) + "h ago";
    else el.textContent = Math.floor(secs / 86400) + "d ago";
  }, 1000);
}

/* ── Public API ──────────────────────────────────────────────── */
window.NasDashboard = {
  util: util,
  polling: polling,
  sections: sections,
  charts: charts,
  NasScrollFade: NasScrollFade,
  distributeSections: distributeSections,
  initSortBars: initSortBars,

  init: function(cfg) {
    cfg = cfg || {};
    setupGlobals();

    // Store the render function
    _renderFn = cfg.render || null;
    _onRenderComplete = cfg.onRenderComplete || null;

    // Load and start polling
    if (window.NasLoad) NasLoad.onRetry(function() { polling.loadAll(); });
    polling.loadAll().then(function() {
      polling._startPoll();
    });
  }
};

})();
`
