package api

import (
	"encoding/json"
	"fmt"
	"html"
	"sort"
	"strings"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// ReportSparklines holds historical data for inline SVG charts in the report.
type ReportSparklines struct {
	System []storage.SystemHistoryPoint
	Disks  []storage.DiskSparklines

	// DriveEventsBySlot maps a resolved slot_key (ArraySlot on Unraid,
	// Serial elsewhere) to the full event timeline for that slot.
	// Populated by handleReport so the Drive Health & SMART Analysis
	// section can render a per-drive Maintenance Log without the
	// report logic needing a storage.Store reference. Issue #130.
	DriveEventsBySlot map[string][]storage.DriveEvent
}

// svgSparkline generates an inline SVG sparkline from float64 values.
func svgSparkline(data []float64, width, height int, color string) string {
	if len(data) < 2 {
		return ""
	}
	mn, mx := data[0], data[0]
	for _, v := range data {
		if v < mn {
			mn = v
		}
		if v > mx {
			mx = v
		}
	}
	if mx == mn {
		mn -= 1
		mx += 1
	}
	rng := mx - mn
	pad := 1.0
	w := float64(width)
	h := float64(height)

	var pts strings.Builder
	var area strings.Builder
	area.WriteString("M")
	for i, v := range data {
		x := pad + float64(i)/float64(len(data)-1)*(w-2*pad)
		y := pad + (1-(v-mn)/rng)*(h-2*pad)
		if i > 0 {
			pts.WriteString(" ")
			area.WriteString(" L")
		}
		pts.WriteString(fmt.Sprintf("%.1f,%.1f", x, y))
		area.WriteString(fmt.Sprintf("%.1f,%.1f", x, y))
	}
	area.WriteString(fmt.Sprintf(" L%.1f,%.0f L%.1f,%.0f Z", pad+(w-2*pad), h, pad, h))

	return fmt.Sprintf(
		`<svg width="%d" height="%d" viewBox="0 0 %d %d" style="display:inline-block;vertical-align:middle">`+
			`<path d="%s" fill="%s" fill-opacity="0.12" stroke="none"/>`+
			`<polyline points="%s" fill="none" stroke="%s" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/>`+
			`</svg>`,
		width, height, width, height,
		area.String(), color,
		pts.String(), color,
	)
}

func svgSparklineFromInts(data []int64, width, height int, color string) string {
	f := make([]float64, len(data))
	for i, v := range data {
		f[i] = float64(v)
	}
	return svgSparkline(f, width, height, color)
}

func tempColor(temp float64) string {
	if temp >= 55 {
		return "#dc2626"
	}
	if temp >= 45 {
		return "#d97706"
	}
	return "#16a34a"
}

// escHTML escapes a string for safe inclusion in HTML.
func escHTML(s string) string {
	return html.EscapeString(s)
}

// severityClass returns the CSS class name for a given severity level.
func severityClass(s internal.Severity) string {
	switch s {
	case internal.SeverityCritical:
		return "sev-critical"
	case internal.SeverityWarning:
		return "sev-warning"
	case internal.SeverityInfo:
		return "sev-info"
	case internal.SeverityOK:
		return "sev-ok"
	default:
		return "sev-info"
	}
}

// severityLabel returns a human-friendly label for a severity.
func severityLabel(s internal.Severity) string {
	switch s {
	case internal.SeverityCritical:
		return "Critical"
	case internal.SeverityWarning:
		return "Warning"
	case internal.SeverityInfo:
		return "Info"
	case internal.SeverityOK:
		return "OK"
	default:
		return "Info"
	}
}

// barColor returns the CSS color for a disk-usage bar fill.
func barColor(pct float64) string {
	if pct > 97 {
		return "#dc2626" // red-600
	}
	if pct > 95 {
		return "#ef4444" // red-500
	}
	if pct > 90 {
		return "#f59e0b" // amber-500
	}
	return "#3b82f6" // blue-500
}

// formatAge converts power-on hours to a human string like "4.5 years".
// fmtHours formats power-on hours compactly: "38K" or "1.2K"
func fmtHours(hours int64) string {
	if hours <= 0 {
		return "0"
	}
	if hours < 1000 {
		return fmt.Sprintf("%d", hours)
	}
	return fmt.Sprintf("%.1fK", float64(hours)/1000)
}

func formatAge(hours int64) string {
	if hours <= 0 {
		return "N/A"
	}
	days := float64(hours) / 24.0
	if days < 1 {
		return fmt.Sprintf("%d hrs", hours)
	}
	if days < 365 {
		return fmt.Sprintf("%.0f days", days)
	}
	years := days / 365.25
	return fmt.Sprintf("%.1f years", years)
}

// formatUptime converts seconds to a human string like "30 days" or "2 hours".
func formatUptime(secs int64) string {
	if secs <= 0 {
		return "N/A"
	}
	days := secs / 86400
	hours := (secs % 86400) / 3600
	mins := (secs % 3600) / 60
	if days > 0 {
		return fmt.Sprintf("%d days, %d hrs", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%d hrs, %d min", hours, mins)
	}
	return fmt.Sprintf("%d min", mins)
}

// fmtDurationSecs converts seconds to a duration string for parity checks.
func fmtDurationSecs(secs int64) string {
	if secs <= 0 {
		return "N/A"
	}
	h := secs / 3600
	m := (secs % 3600) / 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// fmtBytes formats a byte count into a human-readable string.
func fmtBytes(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	f := float64(b)
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", f)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// fmtDurationCompact converts seconds to a compact duration string like "3d 5h".
func fmtDurationCompact(seconds int64) string {
	d := seconds / 86400
	h := (seconds % 86400) / 3600
	if d > 0 {
		return fmt.Sprintf("%dd %dh", d, h)
	}
	m := (seconds % 3600) / 60
	return fmt.Sprintf("%dh %dm", h, m)
}

// valClass returns a CSS class for a value based on thresholds.
func valClass(val float64, warnThresh, badThresh float64) string {
	if val >= badThresh {
		return "val-bad"
	}
	if val >= warnThresh {
		return "val-warn"
	}
	return "val-good"
}

// countSeverity counts findings by severity.
func countSeverity(findings []internal.Finding, sev internal.Severity) int {
	n := 0
	for _, f := range findings {
		if f.Severity == sev {
			n++
		}
	}
	return n
}

// groupFindings returns findings grouped and ordered: critical, warning, info, ok.
func groupFindings(findings []internal.Finding) []internal.Finding {
	sorted := make([]internal.Finding, len(findings))
	copy(sorted, findings)
	order := map[internal.Severity]int{
		internal.SeverityCritical: 0,
		internal.SeverityWarning:  1,
		internal.SeverityInfo:     2,
		internal.SeverityOK:       3,
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return order[sorted[i].Severity] < order[sorted[j].Severity]
	})
	return sorted
}

// healthPassedStr returns "PASSED" or "FAILED".
func healthPassedStr(passed bool) string {
	if passed {
		return "PASSED"
	}
	return "FAILED"
}

// healthClass returns a CSS class for SMART health.
func healthClass(passed bool) string {
	if passed {
		return "val-good"
	}
	return "val-bad"
}

// priorityColor returns the CSS color for an action priority.
func priorityColor(p string) string {
	lower := strings.ToLower(p)
	if strings.Contains(lower, "immediate") {
		return "#dc2626" // red-600
	}
	if strings.Contains(lower, "short") {
		return "#d97706" // amber-600
	}
	if strings.Contains(lower, "medium") {
		return "#2563eb" // blue-600
	}
	return "#475569" // slate-600
}

// arrayStatus derives an overall array status from findings.
func arrayStatus(findings []internal.Finding) string {
	crit := countSeverity(findings, internal.SeverityCritical)
	warn := countSeverity(findings, internal.SeverityWarning)
	if crit > 0 {
		return "Attention Required"
	}
	if warn > 0 {
		return "Warnings Present"
	}
	return "Healthy"
}

// GenerateReport takes a Snapshot and returns a self-contained HTML string
// suitable for browser viewing and Chrome print-to-PDF.
func GenerateReport(snap *internal.Snapshot, sparklines ...ReportSparklines) string {
	if snap == nil {
		return "<!DOCTYPE html><html><body><p>No snapshot data available.</p></body></html>"
	}
	var sparks ReportSparklines
	if len(sparklines) > 0 {
		sparks = sparklines[0]
	}

	var b strings.Builder

	// ── HTML head + CSS ──────────────────────────────────────────────
	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n")
	b.WriteString("<meta charset=\"UTF-8\">\n")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1.0\">\n")
	b.WriteString("<title>Diagnostic Report — " + escHTML(snap.System.Hostname) + "</title>\n")
	b.WriteString("<link rel=\"preconnect\" href=\"https://fonts.googleapis.com\">\n")
	b.WriteString("<link rel=\"preconnect\" href=\"https://fonts.gstatic.com\" crossorigin>\n")
	b.WriteString("<link href=\"https://fonts.googleapis.com/css2?family=Inter:wght@300;400;500;600;700;800&display=swap\" rel=\"stylesheet\">\n")
	b.WriteString("<style>\n")
	writeCSS(&b)
	b.WriteString("</style>\n")
	b.WriteString("</head>\n<body>\n")

	// Toolbar
	b.WriteString("<div class=\"report-toolbar\">\n")
	b.WriteString("  <div class=\"report-toolbar-left\">\n")
	b.WriteString("    <a href=\"/\" class=\"btn-back\">&larr; Dashboard</a>\n")
	b.WriteString("    <span class=\"report-toolbar-title\">Diagnostic Report</span>\n")
	b.WriteString(fmt.Sprintf("    <span class=\"report-toolbar-sub\">%s &mdash; %s</span>\n", escHTML(snap.System.Hostname), escHTML(snap.Timestamp.Format("2 Jan 2006 15:04"))))
	b.WriteString("  </div>\n")
	b.WriteString("  <button class=\"btn-print\" onclick=\"window.print()\">&#x1F5B6; Print / Save PDF</button>\n")
	b.WriteString("</div>\n")

	// A4 page wrapper for screen preview
	b.WriteString("<div class=\"page-container\">\n")

	// ── Cover Page ───────────────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeCoverPage(&b, snap)
	b.WriteString("</div>\n")

	// ── Table of Contents ────────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeTOC(&b, snap)
	b.WriteString("</div>\n")

	// ── System Overview ──────────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeSystemOverview(&b, snap, sparks)
	b.WriteString("</div>\n")

	// ── Findings ─────────────────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeFindings(&b, snap)
	b.WriteString("</div>\n")

	// ── Drive Health & SMART ─────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeSMART(&b, snap, sparks)
	b.WriteString("</div>\n")

	// ── Docker & Application Analysis ────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeDocker(&b, snap)
	b.WriteString("</div>\n")

	// ── ZFS Pools ───────────────────────────────────────────────────
	if snap.ZFS != nil && snap.ZFS.Available && len(snap.ZFS.Pools) > 0 {
		b.WriteString("<div class=\"page\">\n")
		writeZFS(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── UPS / Power ─────────────────────────────────────────────────
	if snap.UPS != nil && snap.UPS.Available {
		b.WriteString("<div class=\"page\">\n")
		writeUPS(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Network Detail ──────────────────────────────────────────────
	if snap.Network.Interfaces != nil && len(snap.Network.Interfaces) > 0 {
		b.WriteString("<div class=\"page\">\n")
		writeNetwork(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Service Checks ──────────────────────────────────────────────
	if len(snap.Services) > 0 {
		b.WriteString("<div class=\"page\">\n")
		writeServiceChecks(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── GPU Monitoring ──────────────────────────────────────────────
	if snap.GPU != nil && snap.GPU.Available && len(snap.GPU.GPUs) > 0 {
		b.WriteString("<div class=\"page\">\n")
		writeGPU(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Backup Monitoring ───────────────────────────────────────────
	if snap.Backup != nil && snap.Backup.Available && len(snap.Backup.Jobs) > 0 {
		b.WriteString("<div class=\"page\">\n")
		writeBackup(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Speed Test ──────────────────────────────────────────────────
	if snap.SpeedTest != nil && snap.SpeedTest.Available && snap.SpeedTest.Latest != nil {
		b.WriteString("<div class=\"page\">\n")
		writeSpeedTest(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Proxmox VE ─────────────────────────────────────────────────
	if snap.Proxmox != nil && snap.Proxmox.Connected {
		b.WriteString("<div class=\"page\">\n")
		writeProxmox(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Kubernetes ──────────────────────────────────────────────────
	if snap.Kubernetes != nil && snap.Kubernetes.Connected {
		b.WriteString("<div class=\"page\">\n")
		writeKubernetes(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Tunnels (Cloudflared + Tailscale) ────────────────────────────
	if snap.Tunnels != nil && (snap.Tunnels.Cloudflared != nil || snap.Tunnels.Tailscale != nil) {
		b.WriteString("<div class=\"page\">\n")
		writeTunnels(&b, snap)
		b.WriteString("</div>\n")
	}

	// ── Parity Analysis ──────────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeParity(&b, snap)
	b.WriteString("</div>\n")

	// ── Recommended Actions ──────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeActions(&b, snap)
	b.WriteString("</div>\n")

	// ── Footer ───────────────────────────────────────────────────────
	b.WriteString("<div class=\"page\">\n")
	writeFooter(&b, snap)
	b.WriteString("</div>\n")

	b.WriteString("</div>\n") // close .page-container
	b.WriteString("</body>\n</html>")
	return b.String()
}

// ─────────────────────────────────────────────────────────────────────
// CSS
// ─────────────────────────────────────────────────────────────────────

func writeCSS(b *strings.Builder) {
	b.WriteString("@import url('https://fonts.googleapis.com/css2?family=Inter:wght@300;400;500;600;700;800&display=swap');\n")
	b.WriteString("@page { size: A4; margin: 0; }\n")
	b.WriteString("*, *::before, *::after { box-sizing: border-box; margin: 0; padding: 0; }\n")

	// CF Workers Design System palette
	b.WriteString(":root {\n")
	b.WriteString("  --cf-orange: #FF4801;\n")
	b.WriteString("  --cf-orange-hover: #FF7038;\n")
	b.WriteString("  --cf-orange-light: rgba(255, 72, 1, 0.08);\n")
	b.WriteString("  --cf-text: #521000;\n")
	b.WriteString("  --cf-text-muted: rgba(82, 16, 0, 0.7);\n")
	b.WriteString("  --cf-text-subtle: rgba(82, 16, 0, 0.4);\n")
	b.WriteString("  --cf-bg: #FFFBF5;\n")
	b.WriteString("  --cf-bg-card: #FFFDFB;\n")
	b.WriteString("  --cf-bg-hover: #FEF7ED;\n")
	b.WriteString("  --cf-border: #EBD5C1;\n")
	b.WriteString("  --cf-border-light: rgba(235, 213, 193, 0.5);\n")
	b.WriteString("  --red: #dc2626; --amber: #d97706; --green: #16a34a; --blue: #0072f5;\n")
	b.WriteString("}\n")

	// Body — CF Workers warm background
	b.WriteString("body { font-family: 'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif; font-size: 9.5pt; color: var(--cf-text); background: #e8e0d8; line-height: 1.6; -webkit-font-smoothing: antialiased; }\n")

	// ── A4 page preview (screen only) ──
	b.WriteString(".page-container { display: flex; flex-direction: column; align-items: center; padding: 40px 0; gap: 40px; }\n")
	b.WriteString(".page { background: var(--cf-bg); width: 210mm; min-height: 297mm; padding: 28mm 24mm; box-shadow: 0 2px 20px rgba(82,16,0,0.12), 0 0 0 1px rgba(82,16,0,0.06); border-radius: 2px; position: relative; }\n")

	// Page numbers (print)
	b.WriteString("@page { @bottom-center { font-family: 'Inter', sans-serif; font-size: 7.5pt; color: var(--cf-text-subtle); content: 'Page ' counter(page) ' of ' counter(pages); } }\n")

	// Dashed separator utility (CF Workers signature)
	b.WriteString(".dashed-sep { height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 12px 1px; background-repeat: repeat-x; }\n")

	// ── Cover page ──
	b.WriteString(".cover { padding: 0; }\n")
	b.WriteString(".cover-badge { display: inline-block; font-size: 8pt; font-weight: 600; text-transform: uppercase; letter-spacing: 1.5px; background: var(--cf-orange); color: #fff; padding: 5px 16px; border-radius: 9999px; margin-bottom: 28px; }\n")
	b.WriteString(".cover h1 { font-size: 32pt; font-weight: 500; line-height: 1.15; color: var(--cf-text); margin-bottom: 12px; white-space: pre-line; letter-spacing: -0.02em; }\n")
	b.WriteString(".cover-subtitle { font-size: 11pt; font-weight: 400; color: var(--cf-text-muted); margin-bottom: 40px; line-height: 1.6; }\n")
	// Dashed top border on meta grid
	b.WriteString(".cover-meta { display: grid; grid-template-columns: 1fr 1fr 1fr; gap: 18px 40px; padding-top: 28px; margin-bottom: 48px; position: relative; }\n")
	b.WriteString(".cover-meta::before { content: ''; position: absolute; top: 0; left: 0; right: 0; height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 12px 1px; background-repeat: repeat-x; }\n")
	b.WriteString(".cover-meta-label { font-size: 7pt; font-weight: 600; text-transform: uppercase; letter-spacing: 0.05em; color: var(--cf-text-subtle); margin-bottom: 4px; }\n")
	b.WriteString(".cover-meta-value { font-size: 10.5pt; font-weight: 500; color: var(--cf-text); }\n")

	// Cover summary box — CF Workers card with border + corner brackets
	b.WriteString(".cover-summary { padding: 20px 24px; border-radius: 8px; margin-top: 24px; border: 1px solid var(--cf-border); background: var(--cf-bg-card); position: relative; }\n")
	// Corner brackets on summary box
	b.WriteString(".cover-summary::before, .cover-summary::after { content: ''; position: absolute; width: 8px; height: 8px; border-radius: 1.5px; background: var(--cf-bg); border: 1px solid var(--cf-border); }\n")
	b.WriteString(".cover-summary::before { top: -4px; right: -4px; }\n")
	b.WriteString(".cover-summary::after { bottom: -4px; right: -4px; }\n")
	b.WriteString(".cover-summary-critical { border-left: 3px solid var(--red); }\n")
	b.WriteString(".cover-summary-warning { border-left: 3px solid var(--amber); }\n")
	b.WriteString(".cover-summary-healthy { border-left: 3px solid var(--green); }\n")
	b.WriteString(".cover-summary-critical h3 { color: var(--red); }\n")
	b.WriteString(".cover-summary-warning h3 { color: var(--amber); }\n")
	b.WriteString(".cover-summary-healthy h3 { color: var(--green); }\n")
	b.WriteString(".cover-summary h3 { font-size: 11pt; font-weight: 500; margin-bottom: 10px; }\n")
	b.WriteString(".cover-summary ul { list-style: none; padding-left: 0; font-size: 9.5pt; line-height: 1.7; }\n")
	b.WriteString(".cover-summary li { margin-bottom: 4px; padding-left: 16px; position: relative; color: var(--cf-text-muted); }\n")
	b.WriteString(".cover-summary-critical li::before { content: ''; position: absolute; left: 0; top: 8px; width: 6px; height: 6px; border-radius: 50%; background: var(--red); }\n")
	b.WriteString(".cover-summary-warning li::before { content: ''; position: absolute; left: 0; top: 8px; width: 6px; height: 6px; border-radius: 50%; background: var(--amber); }\n")
	b.WriteString(".cover-summary-healthy li::before { content: ''; position: absolute; left: 0; top: 8px; width: 6px; height: 6px; border-radius: 50%; background: var(--green); }\n")

	// ── Section headings — dashed bottom border ──
	b.WriteString("h2.section-heading { font-size: 18pt; font-weight: 500; color: var(--cf-text); padding-bottom: 14px; margin: 0 0 24px; page-break-after: avoid; letter-spacing: -0.02em; position: relative; }\n")
	b.WriteString("h2.section-heading::after { content: ''; position: absolute; bottom: 0; left: 0; right: 0; height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 12px 1px; background-repeat: repeat-x; }\n")
	b.WriteString("h2.section-heading .section-num { color: var(--cf-text); margin-right: 6px; font-weight: 500; }\n")
	// Severity badges — CF Workers rounded pill, no left-border slit
	b.WriteString("h2.section-heading .sev-badge { font-size: 7.5pt; font-weight: 600; text-transform: uppercase; padding: 3px 12px; border-radius: 9999px; margin-left: 14px; vertical-align: middle; letter-spacing: 0.04em; border: 1px solid; }\n")
	b.WriteString(".sev-badge.sev-critical { background: rgba(220,38,38,0.08); color: var(--red); border-color: rgba(220,38,38,0.2); }\n")
	b.WriteString(".sev-badge.sev-warning { background: rgba(217,119,6,0.08); color: var(--amber); border-color: rgba(217,119,6,0.2); }\n")
	b.WriteString(".sev-badge.sev-info { background: rgba(0,114,245,0.08); color: var(--blue); border-color: rgba(0,114,245,0.2); }\n")
	b.WriteString(".sev-badge.sev-ok { background: rgba(22,163,74,0.08); color: var(--green); border-color: rgba(22,163,74,0.2); }\n")

	// Sub-headings
	b.WriteString("h3.sub-heading { font-size: 12pt; font-weight: 500; color: var(--cf-text); margin: 24px 0 14px; }\n")

	// ── Tables — CF Workers: border, light warm header, rounded, fit to page ──
	b.WriteString(".table-wrap { margin-bottom: 24px; border-radius: 8px; overflow: hidden; border: 1px solid var(--cf-border); }\n")
	b.WriteString("table { width: 100%; border-collapse: collapse; font-size: 8.5pt; table-layout: fixed; word-wrap: break-word; }\n")
	b.WriteString("thead th { background: var(--cf-bg-hover); color: var(--cf-text-muted); font-size: 7pt; font-weight: 500; text-transform: uppercase; letter-spacing: 0.05em; padding: 8px 10px; text-align: left; border-bottom: 1px solid var(--cf-border); overflow: hidden; text-overflow: ellipsis; }\n")
	b.WriteString("thead th:not(:last-child) { border-right: 1px solid var(--cf-border-light); }\n")
	b.WriteString("tbody td { padding: 8px 10px; border-bottom: 1px solid var(--cf-border-light); font-size: 8.5pt; color: var(--cf-text-muted); overflow: hidden; text-overflow: ellipsis; }\n")
	b.WriteString("tbody td:not(:last-child) { border-right: 1px solid var(--cf-border-light); }\n")
	b.WriteString("tbody tr:last-child td { border-bottom: none; }\n")
	b.WriteString(".td-truncate { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }\n")

	// ── Finding cards — CF Workers card: warm bg, full border, corner brackets, NO left-border slit ──
	b.WriteString(".finding-card { border-radius: 8px; padding: 18px 22px; margin-bottom: 16px; page-break-inside: avoid; background: var(--cf-bg-card); border: 1px solid var(--cf-border); position: relative; }\n")
	// Corner brackets (CF Workers signature)
	b.WriteString(".finding-card::before, .finding-card::after { content: ''; position: absolute; width: 8px; height: 8px; border-radius: 1.5px; background: var(--cf-bg); border: 1px solid var(--cf-border); }\n")
	b.WriteString(".finding-card::before { top: -4px; right: -4px; }\n")
	b.WriteString(".finding-card::after { bottom: -4px; right: -4px; }\n")
	b.WriteString(".finding-header { display: flex; align-items: center; gap: 10px; margin-bottom: 8px; }\n")
	b.WriteString(".finding-title { font-size: 11pt; font-weight: 500; color: var(--cf-text); flex: 1; }\n")
	b.WriteString(".finding-desc { font-size: 9.5pt; color: var(--cf-text-muted); margin-bottom: 12px; line-height: 1.6; }\n")
	b.WriteString(".finding-evidence { font-size: 8.5pt; color: var(--cf-text-subtle); margin-bottom: 10px; }\n")
	b.WriteString(".finding-evidence ul { padding-left: 18px; }\n")
	b.WriteString(".finding-evidence li { margin-bottom: 3px; }\n")
	b.WriteString(".finding-action { font-size: 9pt; font-weight: 500; color: var(--cf-text-muted); padding-top: 10px; position: relative; }\n")
	b.WriteString(".finding-action::before { content: ''; position: absolute; top: 0; left: 0; right: 0; height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 10px 1px; background-repeat: repeat-x; }\n")

	// ── Stats grid — CF Workers card style ──
	b.WriteString(".stats-grid { display: grid; grid-template-columns: 1fr 1fr 1fr 1fr; gap: 12px; margin-bottom: 28px; }\n")
	b.WriteString(".stat-card { background: var(--cf-bg-card); border-radius: 10px; padding: 18px 16px; text-align: center; border: 1px solid var(--cf-border); }\n")
	b.WriteString(".stat-value { font-size: 20pt; font-weight: 500; line-height: 1.2; color: var(--cf-text); }\n")
	b.WriteString(".stat-label { font-size: 7pt; font-weight: 500; text-transform: uppercase; letter-spacing: 0.05em; color: var(--cf-text-subtle); margin-top: 6px; }\n")

	// Log blocks (dark code blocks like CF Workers)
	b.WriteString(".log-block { background: #1a1209; color: #e0d4c8; border-radius: 12px; padding: 14px 16px; font-family: 'SF Mono', 'Cascadia Code', 'Fira Code', monospace; font-size: 7.5pt; line-height: 1.8; overflow-x: auto; margin-bottom: 18px; border: 1px solid rgba(235,213,193,0.15); }\n")
	b.WriteString(".log-block .log-error { color: #fca5a5; }\n")
	b.WriteString(".log-block .log-warning { color: #fde68a; }\n")

	// ── Bar charts — rounded pill bars ──
	b.WriteString(".bar-chart { margin-bottom: 24px; }\n")
	b.WriteString(".bar-row { display: flex; align-items: center; margin-bottom: 8px; }\n")
	b.WriteString(".bar-label { width: 100px; font-size: 8.5pt; font-weight: 500; color: var(--cf-text); flex-shrink: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }\n")
	b.WriteString(".bar-track { flex: 1; height: 8px; background: var(--cf-border-light); border-radius: 9999px; overflow: hidden; }\n")
	b.WriteString(".bar-fill { height: 100%; border-radius: 9999px; }\n")
	b.WriteString(".bar-value { width: 50px; font-size: 8.5pt; font-weight: 500; text-align: right; color: var(--cf-text-muted); flex-shrink: 0; margin-left: 10px; }\n")

	// Value color classes
	b.WriteString(".val-bad { color: var(--red); font-weight: 600; }\n")
	b.WriteString(".val-warn { color: var(--amber); font-weight: 500; }\n")
	b.WriteString(".val-good { color: var(--green); font-weight: 500; }\n")

	// ── TOC — dashed separators ──
	b.WriteString(".toc { padding: 0; }\n")
	b.WriteString(".toc h2 { font-size: 22pt; font-weight: 500; color: var(--cf-text); margin-bottom: 28px; padding-bottom: 14px; position: relative; }\n")
	b.WriteString(".toc h2::after { content: ''; position: absolute; bottom: 0; left: 0; right: 0; height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 12px 1px; background-repeat: repeat-x; }\n")
	b.WriteString(".toc-list { list-style: none; padding: 0; }\n")
	b.WriteString(".toc-item { display: flex; align-items: center; padding: 14px 0; font-size: 10.5pt; position: relative; }\n")
	b.WriteString(".toc-item + .toc-item::before { content: ''; position: absolute; top: 0; left: 0; right: 0; height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 12px 1px; background-repeat: repeat-x; }\n")
	b.WriteString(".toc-num { font-weight: 500; color: var(--cf-text); width: 30px; flex-shrink: 0; }\n")
	b.WriteString(".toc-title { flex: 1; font-weight: 500; color: var(--cf-text-muted); }\n")
	b.WriteString(".toc-badge { margin-left: 10px; }\n")

	// Section
	b.WriteString(".section { }\n")

	// Action table priority
	b.WriteString(".priority-cell { font-weight: 500; }\n")

	// Callout box (CF Workers blockquote style)
	b.WriteString(".callout { background: rgba(255,72,1,0.04); border-left: 3px solid var(--cf-orange); border-radius: 0 8px 8px 0; padding: 14px 18px; margin: 16px 0; font-size: 9pt; color: var(--cf-text); line-height: 1.6; }\n")

	// ── Toolbar (screen only) ──
	b.WriteString(".report-toolbar { position: fixed; top: 0; left: 0; right: 0; z-index: 100; background: var(--cf-bg); border-bottom: 1px solid var(--cf-border); padding: 10px 24px; display: flex; align-items: center; justify-content: space-between; }\n")
	b.WriteString(".report-toolbar-left { display: flex; align-items: center; gap: 12px; }\n")
	b.WriteString(".report-toolbar-title { font-size: 14px; font-weight: 500; color: var(--cf-text); }\n")
	b.WriteString(".report-toolbar-sub { font-size: 12px; color: var(--cf-text-subtle); }\n")
	b.WriteString(".report-toolbar .btn-print { display: inline-flex; align-items: center; gap: 6px; padding: 8px 20px; background: var(--cf-orange); color: #fff; border: none; border-radius: 9999px; font-family: inherit; font-size: 13px; font-weight: 500; cursor: pointer; transition: background 0.15s; }\n")
	b.WriteString(".report-toolbar .btn-print:hover { background: var(--cf-orange-hover); }\n")
	b.WriteString(".report-toolbar .btn-back { display: inline-flex; align-items: center; gap: 4px; padding: 8px 16px; background: transparent; color: var(--cf-text-muted); border: 1px solid var(--cf-border); border-radius: 9999px; font-family: inherit; font-size: 13px; font-weight: 500; cursor: pointer; text-decoration: none; transition: all 0.15s; }\n")
	b.WriteString(".report-toolbar .btn-back:hover { border-style: dashed; color: var(--cf-text); background: var(--cf-bg-hover); }\n")
	b.WriteString(".page-container { padding-top: 70px; }\n") // offset for fixed toolbar

	// ── Narrow screens — the A4 preview is wider than a phone, and
	// centring it put its left edge out of reach ──
	b.WriteString("@media screen and (max-width: 800px) {\n")
	b.WriteString("  .page-container { padding: 56px 0 0; gap: 12px; }\n")
	b.WriteString("  .page { width: 100%; min-height: 0; padding: 32px 20px; }\n")
	b.WriteString("  .cover h1 { overflow-wrap: anywhere; }\n")
	b.WriteString("  .cover-meta, .stats-grid { grid-template-columns: 1fr 1fr; }\n")
	b.WriteString("  .cover-meta { gap: 18px 24px; }\n")
	b.WriteString("  .sparks svg { max-width: 100%; }\n")
	b.WriteString("  .table-wrap { overflow-x: auto; }\n")
	b.WriteString("  .table-wrap table { min-width: 560px; }\n")
	b.WriteString("  .report-toolbar { padding: 8px 16px; }\n")
	b.WriteString("  .report-toolbar-title, .report-toolbar-sub { display: none; }\n")
	b.WriteString("  .report-toolbar .btn-back, .report-toolbar .btn-print { white-space: nowrap; }\n")
	b.WriteString("}\n")

	// ── Print rules — reproduce the on-screen A4 preview exactly ──
	// @page margin is 0 — the .page div handles all spacing.
	// Every background forced with !important so the PDF looks identical.
	b.WriteString("@media print {\n")
	b.WriteString("  html, body { background: var(--cf-bg) !important; -webkit-print-color-adjust: exact !important; print-color-adjust: exact !important; color: var(--cf-text) !important; margin: 0; padding: 0; }\n")
	b.WriteString("  .report-toolbar { display: none !important; }\n")
	b.WriteString("  .page-container { padding: 0; gap: 0; display: block; background: transparent !important; }\n")
	// .page keeps its padding so content has proper margins on paper
	b.WriteString("  .page { width: auto; min-height: auto; box-shadow: none !important; border-radius: 0; background: var(--cf-bg) !important; padding: 20mm 22mm; page-break-after: always; }\n")
	b.WriteString("  .page:last-child { page-break-after: auto; }\n")
	// Force all component backgrounds
	b.WriteString("  .finding-card { break-inside: avoid; background: var(--cf-bg-card) !important; border: 1px solid var(--cf-border) !important; }\n")
	b.WriteString("  .table-wrap { break-inside: avoid; border: 1px solid var(--cf-border) !important; }\n")
	b.WriteString("  .stats-grid { break-inside: avoid; }\n")
	b.WriteString("  .stat-card { background: var(--cf-bg-card) !important; border: 1px solid var(--cf-border) !important; }\n")
	b.WriteString("  .cover-summary { background: var(--cf-bg-card) !important; border: 1px solid var(--cf-border) !important; }\n")
	b.WriteString("  .cover-badge { background: var(--cf-orange) !important; color: #fff !important; }\n")
	b.WriteString("  thead th { background: var(--cf-bg-hover) !important; color: var(--cf-text-muted) !important; }\n")
	b.WriteString("  .bar-track { background: var(--cf-border-light) !important; }\n")
	b.WriteString("  .sev-badge { border: 1px solid !important; }\n")
	b.WriteString("  .sev-badge.sev-critical { background: rgba(220,38,38,0.08) !important; color: var(--red) !important; }\n")
	b.WriteString("  .sev-badge.sev-warning { background: rgba(217,119,6,0.08) !important; color: var(--amber) !important; }\n")
	b.WriteString("  .sev-badge.sev-info { background: rgba(0,114,245,0.08) !important; color: var(--blue) !important; }\n")
	b.WriteString("  .sev-badge.sev-ok { background: rgba(22,163,74,0.08) !important; color: var(--green) !important; }\n")
	// Dashed separators must be visible in print
	b.WriteString("  h2.section-heading::after, .cover-meta::before, .toc h2::after, .toc-item + .toc-item::before, .finding-action::before { background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%) !important; }\n")
	// Corner brackets visible
	b.WriteString("  .finding-card::before, .finding-card::after, .cover-summary::before, .cover-summary::after { background: var(--cf-bg) !important; border: 1px solid var(--cf-border) !important; }\n")
	b.WriteString("}\n")
}

// ─────────────────────────────────────────────────────────────────────
// Cover Page
// ─────────────────────────────────────────────────────────────────────

func writeCoverPage(b *strings.Builder, snap *internal.Snapshot) {
	ts := snap.Timestamp.Format("2 January 2006")
	hostname := escHTML(snap.System.Hostname)
	if hostname == "" {
		hostname = "Unknown Host"
	}

	// Derive a subtitle from findings
	subtitle := "Automated diagnostic scan and health analysis."
	critCount := countSeverity(snap.Findings, internal.SeverityCritical)
	warnCount := countSeverity(snap.Findings, internal.SeverityWarning)
	if critCount > 0 || warnCount > 0 {
		subtitle = fmt.Sprintf("Diagnostic scan identified %d critical and %d warning findings requiring attention.", critCount, warnCount)
	}

	b.WriteString("<div class=\"cover\">\n")
	b.WriteString("  <div class=\"cover-badge\">Diagnostic Report</div>\n")
	b.WriteString(fmt.Sprintf("  <h1>%s\nHealth Analysis</h1>\n", hostname))
	b.WriteString(fmt.Sprintf("  <div class=\"cover-subtitle\">%s</div>\n", escHTML(subtitle)))

	// Metadata grid
	hw := escHTML(snap.System.CPUModel)
	if snap.System.CPUCores > 0 {
		hw += fmt.Sprintf(" (%d cores)", snap.System.CPUCores)
	}
	osInfo := escHTML(snap.System.OS)
	if snap.System.Platform != "" {
		osInfo += " / " + escHTML(snap.System.Platform)
	}
	if snap.System.PlatformVer != "" {
		osInfo += " " + escHTML(snap.System.PlatformVer)
	}

	b.WriteString("  <div class=\"cover-meta\">\n")
	writeCoverMetaItem(b, "Server", hostname)
	writeCoverMetaItem(b, "Date", escHTML(ts))
	writeCoverMetaItem(b, "Uptime", escHTML(formatUptime(snap.System.UptimeSecs)))
	writeCoverMetaItem(b, "Hardware", hw)
	writeCoverMetaItem(b, "OS / Platform", osInfo)
	writeCoverMetaItem(b, "Array Status", escHTML(arrayStatus(snap.Findings)))
	b.WriteString("  </div>\n")

	// Summary box
	critFindings := []internal.Finding{}
	warnFindings := []internal.Finding{}
	for _, f := range snap.Findings {
		if f.Severity == internal.SeverityCritical {
			critFindings = append(critFindings, f)
		} else if f.Severity == internal.SeverityWarning {
			warnFindings = append(warnFindings, f)
		}
	}

	if len(critFindings) > 0 {
		b.WriteString("  <div class=\"cover-summary cover-summary-critical\">\n")
		b.WriteString(fmt.Sprintf("    <h3>%d Critical Finding(s) Detected</h3>\n", len(critFindings)))
		b.WriteString("    <ul>\n")
		for _, f := range critFindings {
			b.WriteString(fmt.Sprintf("      <li>%s</li>\n", escHTML(f.Title)))
		}
		b.WriteString("    </ul>\n")
		b.WriteString("  </div>\n")
	} else if len(warnFindings) > 0 {
		b.WriteString("  <div class=\"cover-summary cover-summary-warning\">\n")
		b.WriteString(fmt.Sprintf("    <h3>%d Warning(s) Detected</h3>\n", len(warnFindings)))
		b.WriteString("    <ul>\n")
		for _, f := range warnFindings {
			b.WriteString(fmt.Sprintf("      <li>%s</li>\n", escHTML(f.Title)))
		}
		b.WriteString("    </ul>\n")
		b.WriteString("  </div>\n")
	} else {
		b.WriteString("  <div class=\"cover-summary cover-summary-healthy\">\n")
		b.WriteString("    <h3>System Healthy</h3>\n")
		b.WriteString("    <ul><li>No critical issues or warnings detected. All systems operating normally.</li></ul>\n")
		b.WriteString("  </div>\n")
	}

	b.WriteString("</div>\n")
}

func writeCoverMetaItem(b *strings.Builder, label, value string) {
	b.WriteString("    <div class=\"cover-meta-item\">\n")
	b.WriteString(fmt.Sprintf("      <div class=\"cover-meta-label\">%s</div>\n", escHTML(label)))
	b.WriteString(fmt.Sprintf("      <div class=\"cover-meta-value\">%s</div>\n", value))
	b.WriteString("    </div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Table of Contents
// ─────────────────────────────────────────────────────────────────────

func writeTOC(b *strings.Builder, snap *internal.Snapshot) {
	type tocEntry struct {
		Num      int
		Title    string
		Severity internal.Severity
		Show     bool
	}

	// Determine highest severity across findings
	highestSev := internal.SeverityOK
	for _, f := range snap.Findings {
		if f.Severity == internal.SeverityCritical {
			highestSev = internal.SeverityCritical
			break
		}
		if f.Severity == internal.SeverityWarning && highestSev != internal.SeverityCritical {
			highestSev = internal.SeverityWarning
		}
	}

	entries := []tocEntry{}
	n := 1
	add := func(title string, sev internal.Severity, show bool) {
		entries = append(entries, tocEntry{n, title, sev, show})
		n++
	}
	add("System Overview", internal.SeverityOK, true)
	add("Findings", highestSev, len(snap.Findings) > 0)
	add("Drive Health & SMART Analysis", internal.SeverityOK, len(snap.SMART) > 0)
	add("Docker & Application Analysis", internal.SeverityOK, snap.Docker.Available)
	add("GPU Monitoring", internal.SeverityOK, snap.GPU != nil && snap.GPU.Available && len(snap.GPU.GPUs) > 0)
	add("Backup Monitoring", internal.SeverityOK, snap.Backup != nil && snap.Backup.Available && len(snap.Backup.Jobs) > 0)
	add("Network Speed Test", internal.SeverityOK, snap.SpeedTest != nil && snap.SpeedTest.Available && snap.SpeedTest.Latest != nil)
	add("ZFS Pool Analysis", internal.SeverityOK, snap.ZFS != nil && snap.ZFS.Available && len(snap.ZFS.Pools) > 0)
	add("UPS / Power", internal.SeverityOK, snap.UPS != nil && snap.UPS.Available)
	add("Network Interfaces", internal.SeverityOK, len(snap.Network.Interfaces) > 0)
	add("Service Checks", internal.SeverityOK, len(snap.Services) > 0)
	add("Proxmox VE", internal.SeverityOK, snap.Proxmox != nil && snap.Proxmox.Connected)
	add("Kubernetes", internal.SeverityOK, snap.Kubernetes != nil && snap.Kubernetes.Connected)
	add("Tunnels & VPN", internal.SeverityOK, snap.Tunnels != nil)
	add("Parity Analysis", internal.SeverityOK, snap.Parity != nil && len(snap.Parity.History) > 0)
	add("Recommended Actions", internal.SeverityOK, len(snap.Findings) > 0)

	b.WriteString("<div class=\"toc\">\n")
	b.WriteString("  <h2>Contents</h2>\n")
	b.WriteString("  <ol class=\"toc-list\">\n")
	for _, e := range entries {
		if !e.Show {
			continue
		}
		b.WriteString("    <li class=\"toc-item\">\n")
		b.WriteString(fmt.Sprintf("      <span class=\"toc-num\">%d</span>\n", e.Num))
		b.WriteString(fmt.Sprintf("      <span class=\"toc-title\">%s</span>\n", escHTML(e.Title)))
		if e.Severity != internal.SeverityOK {
			b.WriteString(fmt.Sprintf("      <span class=\"toc-badge\"><span class=\"sev-badge %s\">%s</span></span>\n",
				severityClass(e.Severity), escHTML(severityLabel(e.Severity))))
		}
		b.WriteString("    </li>\n")
	}
	b.WriteString("  </ol>\n")
	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// System Overview
// ─────────────────────────────────────────────────────────────────────

func writeSystemOverview(b *strings.Builder, snap *internal.Snapshot, sparks ReportSparklines) {
	sys := snap.System

	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">1</span>System Overview</h2>\n")

	// Stats grid
	b.WriteString("  <div class=\"stats-grid\">\n")
	writeStatCard(b, fmt.Sprintf("%d", sys.CPUCores), "CPU Cores", "")
	writeStatCard(b, fmt.Sprintf("%.1f%%", sys.MemPercent), "Memory Usage", valClass(sys.MemPercent, 80, 95))
	writeStatCard(b, fmt.Sprintf("%.1f%%", sys.IOWait), "I/O Wait", valClass(sys.IOWait, 10, 30))
	writeStatCard(b, formatUptime(sys.UptimeSecs), "Uptime", "")
	b.WriteString("  </div>\n")

	// System metric sparklines
	if len(sparks.System) >= 2 {
		cpuData := make([]float64, len(sparks.System))
		memData := make([]float64, len(sparks.System))
		ioData := make([]float64, len(sparks.System))
		for i, p := range sparks.System {
			cpuData[i] = p.CPUUsage
			memData[i] = p.MemPercent
			ioData[i] = p.IOWait
		}
		b.WriteString("  <div class=\"sparks\" style=\"display:flex;gap:16px;margin-bottom:16px;flex-wrap:wrap\">\n")
		b.WriteString("    <div style=\"flex:1;min-width:140px\">\n")
		b.WriteString("      <div style=\"font-size:8pt;color:var(--cf-text-muted);margin-bottom:2px\">CPU History</div>\n")
		b.WriteString("      " + svgSparkline(cpuData, 200, 40, "#0072f5") + "\n")
		b.WriteString("    </div>\n")
		b.WriteString("    <div style=\"flex:1;min-width:140px\">\n")
		b.WriteString("      <div style=\"font-size:8pt;color:var(--cf-text-muted);margin-bottom:2px\">Memory History</div>\n")
		b.WriteString("      " + svgSparkline(memData, 200, 40, "#7c3aed") + "\n")
		b.WriteString("    </div>\n")
		b.WriteString("    <div style=\"flex:1;min-width:140px\">\n")
		b.WriteString("      <div style=\"font-size:8pt;color:var(--cf-text-muted);margin-bottom:2px\">I/O Wait History</div>\n")
		b.WriteString("      " + svgSparkline(ioData, 200, 40, "#d97706") + "\n")
		b.WriteString("    </div>\n")
		b.WriteString("  </div>\n")
	}

	// System components table
	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Component</th><th>Detail</th><th>Status</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")

	cpuStatus := "Normal"
	cpuClass := "val-good"
	if sys.CPUUsage > 90 {
		cpuStatus = "High"
		cpuClass = "val-bad"
	} else if sys.CPUUsage > 70 {
		cpuStatus = "Elevated"
		cpuClass = "val-warn"
	}
	writeComponentRow(b, "CPU", fmt.Sprintf("%s — %.1f%% usage", escHTML(sys.CPUModel), sys.CPUUsage), cpuStatus, cpuClass)

	memDetail := fmt.Sprintf("%d MB / %d MB (%.1f%%)", sys.MemUsedMB, sys.MemTotalMB, sys.MemPercent)
	memStatus := "Normal"
	memClass := "val-good"
	if sys.MemPercent > 95 {
		memStatus = "Critical"
		memClass = "val-bad"
	} else if sys.MemPercent > 80 {
		memStatus = "Elevated"
		memClass = "val-warn"
	}
	writeComponentRow(b, "Memory", memDetail, memStatus, memClass)

	loadDetail := fmt.Sprintf("1m: %.2f / 5m: %.2f / 15m: %.2f", sys.LoadAvg1, sys.LoadAvg5, sys.LoadAvg15)
	loadStatus := "Normal"
	loadClass := "val-good"
	loadThresh := float64(sys.CPUCores)
	if loadThresh == 0 {
		loadThresh = 1
	}
	if sys.LoadAvg1 > loadThresh*2 {
		loadStatus = "Critical"
		loadClass = "val-bad"
	} else if sys.LoadAvg1 > loadThresh {
		loadStatus = "Elevated"
		loadClass = "val-warn"
	}
	writeComponentRow(b, "Load Average", loadDetail, loadStatus, loadClass)

	ioStatus := "Normal"
	ioClass := "val-good"
	if sys.IOWait > 30 {
		ioStatus = "Critical"
		ioClass = "val-bad"
	} else if sys.IOWait > 10 {
		ioStatus = "Elevated"
		ioClass = "val-warn"
	}
	writeComponentRow(b, "I/O Wait", fmt.Sprintf("%.1f%%", sys.IOWait), ioStatus, ioClass)

	// Network interfaces
	netDetail := ""
	for i, iface := range snap.Network.Interfaces {
		if i > 0 {
			netDetail += ", "
		}
		netDetail += escHTML(iface.Name)
		if iface.Speed != "" {
			netDetail += " (" + escHTML(iface.Speed) + ")"
		}
	}
	if netDetail == "" {
		netDetail = "No interfaces detected"
	}
	writeComponentRow(b, "Network", netDetail, "Connected", "val-good")

	writeComponentRow(b, "Uptime", formatUptime(sys.UptimeSecs), "", "")
	writeComponentRow(b, "OS", escHTML(sys.OS)+" "+escHTML(sys.Kernel), "", "")
	if sys.Motherboard != "" {
		writeComponentRow(b, "Motherboard", escHTML(sys.Motherboard), "", "")
	}

	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")

	// Disk space bar chart
	if len(snap.Disks) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\">Disk Space Utilisation</h3>\n")
		b.WriteString("  <div class=\"bar-chart\">\n")
		for _, d := range snap.Disks {
			label := escHTML(d.Label)
			if label == "" {
				label = escHTML(d.MountPoint)
			}
			if label == "" {
				label = escHTML(d.Device)
			}
			color := barColor(d.UsedPct)
			pctStr := fmt.Sprintf("%.1f%%", d.UsedPct)
			widthPct := d.UsedPct
			if widthPct > 100 {
				widthPct = 100
			}
			b.WriteString("    <div class=\"bar-row\">\n")
			b.WriteString(fmt.Sprintf("      <span class=\"bar-label\">%s</span>\n", label))
			b.WriteString(fmt.Sprintf("      <div class=\"bar-track\"><div class=\"bar-fill\" style=\"width: %.1f%%; background: %s;\"></div></div>\n", widthPct, color))
			b.WriteString(fmt.Sprintf("      <span class=\"bar-value\">%s</span>\n", pctStr))
			b.WriteString("    </div>\n")
		}
		b.WriteString("  </div>\n")
	}

	b.WriteString("</div>\n")
}

func writeStatCard(b *strings.Builder, value, label, valueClass string) {
	cls := ""
	if valueClass != "" {
		cls = " class=\"" + valueClass + "\""
	}
	b.WriteString("    <div class=\"stat-card\">\n")
	b.WriteString(fmt.Sprintf("      <div class=\"stat-value\"%s>%s</div>\n", cls, escHTML(value)))
	b.WriteString(fmt.Sprintf("      <div class=\"stat-label\">%s</div>\n", escHTML(label)))
	b.WriteString("    </div>\n")
}

// writeComponentRow writes one table row. details is inserted as HTML, so
// callers must pass text through escHTML first; component and status are
// escaped here.
func writeComponentRow(b *strings.Builder, component, details, status, statusClass string) {
	b.WriteString("      <tr>\n")
	b.WriteString(fmt.Sprintf("        <td><strong>%s</strong></td>\n", escHTML(component)))
	b.WriteString(fmt.Sprintf("        <td>%s</td>\n", details))
	if status != "" {
		b.WriteString(fmt.Sprintf("        <td class=\"%s\">%s</td>\n", statusClass, escHTML(status)))
	} else {
		b.WriteString("        <td>&mdash;</td>\n")
	}
	b.WriteString("      </tr>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Findings
// ─────────────────────────────────────────────────────────────────────

func writeFindings(b *strings.Builder, snap *internal.Snapshot) {
	if len(snap.Findings) == 0 {
		return
	}

	sorted := groupFindings(snap.Findings)

	sectionNum := 2
	b.WriteString("<div class=\"section\">\n")

	// Determine highest severity badge
	highestSev := internal.SeverityOK
	for _, f := range sorted {
		if f.Severity == internal.SeverityCritical {
			highestSev = internal.SeverityCritical
			break
		}
		if f.Severity == internal.SeverityWarning {
			highestSev = internal.SeverityWarning
		}
		if f.Severity == internal.SeverityInfo && highestSev == internal.SeverityOK {
			highestSev = internal.SeverityInfo
		}
	}

	b.WriteString(fmt.Sprintf("  <h2 class=\"section-heading\"><span class=\"section-num\">%d</span>Findings", sectionNum))
	if highestSev != internal.SeverityOK {
		b.WriteString(fmt.Sprintf(" <span class=\"sev-badge %s\">%s</span>",
			severityClass(highestSev), escHTML(severityLabel(highestSev))))
	}
	b.WriteString("</h2>\n")

	for _, f := range sorted {
		cls := severityClass(f.Severity)
		b.WriteString("  <div class=\"finding-card\">\n")
		b.WriteString("    <div class=\"finding-header\">\n")
		b.WriteString(fmt.Sprintf("      <span class=\"sev-badge %s\">%s</span>\n", cls, escHTML(severityLabel(f.Severity))))
		b.WriteString(fmt.Sprintf("      <span class=\"finding-title\">%s</span>\n", escHTML(f.Title)))
		b.WriteString("    </div>\n")
		b.WriteString(fmt.Sprintf("    <div class=\"finding-desc\">%s</div>\n", escHTML(f.Description)))

		if len(f.Evidence) > 0 {
			b.WriteString("    <div class=\"finding-evidence\"><strong>Evidence:</strong><ul>\n")
			for _, ev := range f.Evidence {
				b.WriteString(fmt.Sprintf("      <li>%s</li>\n", escHTML(ev)))
			}
			b.WriteString("    </ul></div>\n")
		}

		if f.Action != "" {
			b.WriteString(fmt.Sprintf("    <div class=\"finding-action\">Recommended: %s</div>\n", escHTML(f.Action)))
		}
		b.WriteString("  </div>\n")
	}

	// OS Update banner
	if snap.Update != nil && snap.Update.UpdateAvailable {
		b.WriteString("  <div class=\"info-card\" style=\"margin-top:16px;border-left:3px solid var(--amber)\">\n")
		b.WriteString(fmt.Sprintf("    <strong>OS Update Available:</strong> %s %s &rarr; %s",
			escHTML(snap.Update.Platform), escHTML(snap.Update.InstalledVersion), escHTML(snap.Update.LatestVersion)))
		if snap.Update.ReleaseURL != "" {
			b.WriteString(fmt.Sprintf(" &mdash; <a href=\"%s\" target=\"_blank\" style=\"color:var(--blue)\">Release notes</a>", escHTML(snap.Update.ReleaseURL)))
		}
		b.WriteString("\n  </div>\n")
	}

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Stat Card + Component Row
// ─────────────────────────────────────────────────────────────────────
// SMART Analysis
// ─────────────────────────────────────────────────────────────────────

func writeSMART(b *strings.Builder, snap *internal.Snapshot, sparks ReportSparklines) {
	if len(snap.SMART) == 0 {
		return
	}

	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">3</span>Drive Health &amp; SMART Analysis</h2>\n")

	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr>")
	b.WriteString("<th>Dev</th>")
	b.WriteString("<th>Disk</th>")
	b.WriteString("<th>Model</th>")
	b.WriteString("<th style=\"width: 9%\">Size</th>")
	b.WriteString("<th>Hours</th>")
	b.WriteString("<th>Age</th>")
	b.WriteString("<th style=\"width: 13.2%\">Health</th>") // fits "NO ANSWER" on paper
	b.WriteString("<th>Concerns</th>")
	b.WriteString("<th>Temp History</th>")
	b.WriteString("</tr></thead>\n")
	b.WriteString("    <tbody>\n")

	// Build serial-to-temps map from sparkline data
	serialTemps := map[string][]float64{}
	for _, ds := range sparks.Disks {
		if len(ds.Temps) >= 2 {
			temps := make([]float64, len(ds.Temps))
			for j, t := range ds.Temps {
				temps[j] = float64(t.Temperature)
			}
			serialTemps[ds.Serial] = temps
		}
	}

	for _, s := range snap.SMART {
		healthStr := healthPassedStr(s.HealthPassed)
		hClass := healthClass(s.HealthPassed)

		// Shorten size display
		sizeStr := fmt.Sprintf("%.0fG", s.SizeGB)
		if s.SizeGB >= 1000 {
			sizeStr = fmt.Sprintf("%.0fT", s.SizeGB/1000)
		}

		// Shorten device path
		dev := s.Device
		if len(dev) > 8 {
			dev = dev[5:] // strip /dev/
		}

		// Disk slot
		slot := s.ArraySlot
		if slot == "" {
			slot = "\u2014"
		}

		readNote := ""
		if s.Unread != nil {
			readNote = "<br><span style=\"font-size: 7pt; font-weight: 400; color: var(--cf-text-muted);\">last read " +
				escHTML(s.ReadAt.Local().Format("2 Jan 15:04")) + "</span>"
			s.Temperature = 0 // how warm it is now is not known
		}

		// Build concerns string
		var concerns []string
		if s.UDMACRC > 0 {
			concerns = append(concerns, fmt.Sprintf("%d CRC error(s)", s.UDMACRC))
		}
		if s.CommandTimeout > 5 {
			concerns = append(concerns, fmt.Sprintf("%d cmd timeouts", s.CommandTimeout))
		}
		if s.Temperature > 55 {
			concerns = append(concerns, fmt.Sprintf("Max %d\u00b0C (!)", s.Temperature))
		} else if s.Temperature > 45 {
			concerns = append(concerns, fmt.Sprintf("Max %d\u00b0C", s.Temperature))
		}
		if s.Reallocated > 0 {
			concerns = append(concerns, fmt.Sprintf("%d realloc", s.Reallocated))
		}
		if s.Pending > 0 {
			concerns = append(concerns, fmt.Sprintf("%d pending", s.Pending))
		}
		if s.PowerOnHours > 55000 {
			concerns = append(concerns, "Very old")
		}
		concernStr := "\u2014"
		concernClass := ""
		if len(concerns) > 0 {
			concernStr = strings.Join(concerns, ", ")
			concernClass = "val-warn"
			// Elevate to bad if there are critical issues
			if s.UDMACRC > 5 || s.Reallocated > 0 || s.Temperature > 55 || s.CommandTimeout > 10 {
				concernClass = "val-bad"
			}
		}

		// Health with caveats
		if s.HealthPassed && len(concerns) > 0 {
			healthStr = "PASSED*"
		}
		if s.Silent() {
			healthStr, hClass = "NO ANSWER", "val-bad"
		}

		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(dev)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(slot)))
		b.WriteString(fmt.Sprintf("<td class=\"td-truncate\" title=\"%s\">%s</td>", escHTML(s.Model), escHTML(s.Model)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(sizeStr)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", fmtHours(s.PowerOnHours)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(formatAge(s.PowerOnHours))))
		b.WriteString(fmt.Sprintf("<td class=\"%s\"><strong>%s</strong>%s</td>", hClass, escHTML(healthStr), readNote))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", concernClass, escHTML(concernStr)))
		// Temp sparkline
		if temps, ok := serialTemps[s.Serial]; ok {
			color := tempColor(float64(s.Temperature))
			b.WriteString(fmt.Sprintf("<td>%s</td>", svgSparkline(temps, 80, 24, color)))
		} else {
			b.WriteString("<td>\u2014</td>")
		}
		b.WriteString("</tr>\n")
	}

	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")

	// ── Maintenance Log (issue #130) ────────────────────────────────
	// For each drive that has maintenance events, render a compact
	// chronological list so the exported report captures the full
	// per-slot history (manual notes + auto-detected replacements).
	// Skip drives with no events to keep the report tight.
	writeDriveMaintenanceLogs(b, snap, sparks)

	b.WriteString("</div>\n")
}

// writeDriveMaintenanceLogs appends a per-drive Maintenance Log
// sub-section to the SMART page, one block per drive that has events.
// Keyed by resolveReportSlotKey — matches the UI slot_key policy so
// what operators see on /disk/{serial} is what they get in the report.
func writeDriveMaintenanceLogs(b *strings.Builder, snap *internal.Snapshot, sparks ReportSparklines) {
	if len(sparks.DriveEventsBySlot) == 0 {
		return
	}
	// Collect drives that have at least one event, preserving SMART
	// ordering so the report reads in the same sequence as the table.
	type logBlock struct {
		title  string
		events []storage.DriveEvent
	}
	var blocks []logBlock
	for _, s := range snap.SMART {
		slotKey := resolveReportSlotKey(s)
		if slotKey == "" {
			continue
		}
		events := sparks.DriveEventsBySlot[slotKey]
		if len(events) == 0 {
			continue
		}
		title := s.Model
		if s.ArraySlot != "" {
			title = s.ArraySlot + " — " + s.Model
		} else if s.Serial != "" {
			title = s.Model + " (" + s.Serial + ")"
		}
		blocks = append(blocks, logBlock{title: title, events: events})
	}
	if len(blocks) == 0 {
		return
	}

	b.WriteString("  <h3 class=\"sub-heading\" style=\"margin-top:24px\">Maintenance Log</h3>\n")
	for _, blk := range blocks {
		b.WriteString("  <div style=\"margin-bottom:12px\">\n")
		b.WriteString(fmt.Sprintf("    <div style=\"font-weight:600;font-size:13px;margin-bottom:4px\">%s</div>\n", escHTML(blk.title)))
		b.WriteString("    <ul style=\"margin:0;padding-left:18px;font-size:12px;line-height:1.5\">\n")
		for _, ev := range blk.events {
			ts := ev.EventTime.Format("2006-01-02 15:04")
			var line string
			if ev.EventType == "replacement" && ev.IsAuto {
				line = ts + " — " + formatReplacementLine(ev.Content)
				line += "  [system]"
			} else {
				line = ts + " — " + ev.Content
			}
			b.WriteString(fmt.Sprintf("      <li>%s</li>\n", escHTML(line)))
		}
		b.WriteString("    </ul>\n")
		b.WriteString("  </div>\n")
	}
}

// resolveReportSlotKey mirrors the API/UI slot_key policy so a drive's
// event timeline is reachable from both surfaces with the same key.
func resolveReportSlotKey(s internal.SMARTInfo) string {
	if s.ArraySlot != "" {
		return s.ArraySlot
	}
	return s.Serial
}

// formatReplacementLine unmarshals a replacement event's JSON content
// into a human-readable one-liner. Falls back to raw content on parse
// failure so we never drop a row from the report.
func formatReplacementLine(raw string) string {
	if raw == "" {
		return "Drive replaced"
	}
	var p struct {
		OldSerial string `json:"old_serial"`
		OldModel  string `json:"old_model"`
		NewSerial string `json:"new_serial"`
		NewModel  string `json:"new_model"`
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return raw
	}
	old := p.OldSerial
	if p.OldModel != "" {
		old += " (" + p.OldModel + ")"
	}
	if old == "" {
		old = "?"
	}
	fresh := p.NewSerial
	if p.NewModel != "" {
		fresh += " (" + p.NewModel + ")"
	}
	if fresh == "" {
		fresh = "?"
	}
	return "Drive replaced: " + old + " \u2192 " + fresh
}

// ─────────────────────────────────────────────────────────────────────
// Docker & Application Analysis
// ─────────────────────────────────────────────────────────────────────

func writeDocker(b *strings.Builder, snap *internal.Snapshot) {
	if !snap.Docker.Available {
		return
	}

	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">4</span>Docker &amp; Application Analysis</h2>\n")

	// Container table
	if len(snap.Docker.Containers) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\" style=\"margin-top: 0;\">Running Containers</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Container</th><th>Image</th><th>Status</th><th>CPU</th><th>Memory</th><th>Net I/O</th><th>Block I/O</th><th>Uptime</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, c := range snap.Docker.Containers {
			stateClass := "val-good"
			if c.State != "running" {
				stateClass = "val-warn"
			}
			cpuClass := ""
			if c.CPU > 50 {
				cpuClass = "val-bad"
			} else if c.CPU > 10 {
				cpuClass = "val-warn"
			}
			b.WriteString("      <tr>")
			b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(c.Name)))
			b.WriteString(fmt.Sprintf("<td style=\"max-width:140px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--cf-text-muted)\">%s</td>", escHTML(c.Image)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stateClass, escHTML(c.Status)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%.1f%%</td>", cpuClass, c.CPU))
			b.WriteString(fmt.Sprintf("<td>%.0f MB (%.1f%%)</td>", c.MemMB, c.MemPct))
			b.WriteString(fmt.Sprintf("<td>%s / %s</td>", fmtBytes(int64(c.NetIn)), fmtBytes(int64(c.NetOut))))
			b.WriteString(fmt.Sprintf("<td>%s / %s</td>", fmtBytes(int64(c.BlockRead)), fmtBytes(int64(c.BlockWrite))))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(c.Uptime)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody>\n")
		b.WriteString("  </table></div>\n")
	}

	// Top processes table
	if len(snap.System.TopProcesses) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\">Top Processes by Resource Usage</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Process</th><th>CPU %</th><th>RAM</th><th>Notes</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, p := range snap.System.TopProcesses {
			cpuClass := "val-good"
			if p.CPU > 10 {
				cpuClass = "val-warn"
			}
			if p.CPU > 50 {
				cpuClass = "val-bad"
			}
			b.WriteString("      <tr>")
			b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(p.Command)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\"><strong>%.1f%%</strong></td>", cpuClass, p.CPU))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", p.Mem))
			b.WriteString(fmt.Sprintf("<td style=\"color: var(--slate-500);\">%s</td>", escHTML(p.User)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody>\n")
		b.WriteString("  </table></div>\n")
	}

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// ZFS Pools
// ─────────────────────────────────────────────────────────────────────

func writeZFS(b *strings.Builder, snap *internal.Snapshot) {
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">5</span>ZFS Pool Analysis</h2>\n")

	for _, pool := range snap.ZFS.Pools {
		stateClass := "val-good"
		if pool.State == "DEGRADED" {
			stateClass = "val-warn"
		} else if pool.State == "FAULTED" || pool.State == "UNAVAIL" {
			stateClass = "val-bad"
		}

		b.WriteString("  <div class=\"info-card\">\n")
		b.WriteString(fmt.Sprintf("    <h3 class=\"sub-heading\" style=\"margin-top:0\">Pool: %s</h3>\n", escHTML(pool.Name)))

		b.WriteString("    <div class=\"component-grid\">\n")
		writeComponentRow(b, "State", escHTML(pool.State), stateClass, stateClass)
		writeComponentRow(b, "Size", fmt.Sprintf("%.1f GB total, %.1f GB used (%.0f%%)", pool.TotalGB, pool.UsedGB, pool.UsedPct), "", "")
		if pool.Fragmentation > 0 {
			fragClass := ""
			if pool.Fragmentation > 50 {
				fragClass = "val-warn"
			}
			writeComponentRow(b, "Fragmentation", fmt.Sprintf("%d%%", pool.Fragmentation), fragClass, fragClass)
		}
		if pool.ScanType != "none" && pool.ScanType != "" {
			scanClass := "val-good"
			if pool.ScanErrors > 0 {
				scanClass = "val-bad"
			}
			writeComponentRow(b, "Last Scrub", fmt.Sprintf("%s — %s (%d errors)", escHTML(pool.ScanType), escHTML(pool.ScanDate), pool.ScanErrors), "", scanClass)
		}
		if pool.Status != "" {
			writeComponentRow(b, "Status", escHTML(pool.Status), "", "")
		}
		b.WriteString("    </div>\n")

		// VDev tree
		if len(pool.VDevs) > 0 {
			b.WriteString("    <h4 style=\"margin-top:10px;font-size:9pt;color:var(--cf-text-muted)\">VDev Layout</h4>\n")
			b.WriteString("    <div class=\"table-wrap\"><table>\n")
			b.WriteString("      <thead><tr><th>Device</th><th>Type</th><th>State</th><th>Read Err</th><th>Write Err</th><th>Cksum Err</th></tr></thead>\n")
			b.WriteString("      <tbody>\n")
			for _, vdev := range pool.VDevs {
				writeVDevRow(b, vdev, 0)
			}
			b.WriteString("      </tbody>\n")
			b.WriteString("    </table></div>\n")
		}

		b.WriteString("  </div>\n")
	}

	// ARC stats
	if snap.ZFS.ARC != nil {
		b.WriteString("  <h3 class=\"sub-heading\">ARC Cache Statistics</h3>\n")
		b.WriteString("  <div class=\"component-grid\">\n")
		writeComponentRow(b, "ARC Size", fmt.Sprintf("%.0f MB / %.0f MB max", snap.ZFS.ARC.SizeMB, snap.ZFS.ARC.MaxSizeMB), "", "")
		hitClass := "val-good"
		if snap.ZFS.ARC.HitRate < 80 {
			hitClass = "val-warn"
		}
		writeComponentRow(b, "Hit Rate", fmt.Sprintf("%.1f%%", snap.ZFS.ARC.HitRate), hitClass, hitClass)
		b.WriteString("  </div>\n")
	}

	b.WriteString("</div>\n")
}

func writeVDevRow(b *strings.Builder, vdev internal.ZVDev, depth int) {
	indent := ""
	for i := 0; i < depth; i++ {
		indent += "&nbsp;&nbsp;&nbsp;"
	}
	stateClass := "val-good"
	if vdev.State == "DEGRADED" {
		stateClass = "val-warn"
	} else if vdev.State != "ONLINE" {
		stateClass = "val-bad"
	}
	errClass := ""
	if vdev.ReadErr+vdev.WriteErr+vdev.CksumErr > 0 {
		errClass = "val-bad"
	}
	b.WriteString("      <tr>")
	b.WriteString(fmt.Sprintf("<td>%s%s</td>", indent, escHTML(vdev.Name)))
	b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(vdev.Type)))
	b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stateClass, escHTML(vdev.State)))
	b.WriteString(fmt.Sprintf("<td class=\"%s\">%d</td>", errClass, vdev.ReadErr))
	b.WriteString(fmt.Sprintf("<td class=\"%s\">%d</td>", errClass, vdev.WriteErr))
	b.WriteString(fmt.Sprintf("<td class=\"%s\">%d</td>", errClass, vdev.CksumErr))
	b.WriteString("</tr>\n")
	for _, child := range vdev.Children {
		writeVDevRow(b, child, depth+1)
	}
}

// ─────────────────────────────────────────────────────────────────────
// UPS / Power
// ─────────────────────────────────────────────────────────────────────

func writeUPS(b *strings.Builder, snap *internal.Snapshot) {
	ups := snap.UPS
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">6</span>UPS / Power</h2>\n")

	statusClass := "val-good"
	if ups.OnBattery {
		statusClass = "val-bad"
	} else if ups.LowBattery {
		statusClass = "val-bad"
	}

	b.WriteString("  <div class=\"info-card\">\n")
	b.WriteString(fmt.Sprintf("    <h3 class=\"sub-heading\" style=\"margin-top:0\">%s</h3>\n", escHTML(ups.Name)))
	if ups.Model != "" && ups.Model != ups.Name {
		b.WriteString(fmt.Sprintf("    <p style=\"color:var(--cf-text-muted);font-size:9pt;margin-bottom:8px\">%s</p>\n", escHTML(ups.Model)))
	}
	b.WriteString("    <div class=\"component-grid\">\n")
	writeComponentRow(b, "Status", escHTML(ups.StatusHuman), statusClass, statusClass)
	writeComponentRow(b, "Battery", fmt.Sprintf("%.0f%%", ups.BatteryPct), "", "")
	writeComponentRow(b, "Load", fmt.Sprintf("%.0f%%", ups.LoadPct), "", "")
	writeComponentRow(b, "Runtime", fmt.Sprintf("%.0f min", ups.RuntimeMins), "", "")
	if ups.WattageW > 0 {
		writeComponentRow(b, "Power Draw", fmt.Sprintf("%.0fW / %.0fW nominal", ups.WattageW, ups.NominalW), "", "")
	}
	if ups.InputV > 0 {
		writeComponentRow(b, "Input Voltage", fmt.Sprintf("%.0fV", ups.InputV), "", "")
	}
	if ups.Temperature > 0 {
		writeComponentRow(b, "Temperature", fmt.Sprintf("%.0f°C", ups.Temperature), "", "")
	}
	if ups.LastTransfer != "" {
		writeComponentRow(b, "Last Transfer", escHTML(ups.LastTransfer), "", "")
	}
	b.WriteString("    </div>\n")
	b.WriteString("  </div>\n")
	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Network Detail
// ─────────────────────────────────────────────────────────────────────

func writeNetwork(b *strings.Builder, snap *internal.Snapshot) {
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">7</span>Network Interfaces</h2>\n")

	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Interface</th><th>State</th><th>Speed</th><th>MTU</th><th>IPv4 Address</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	for _, iface := range snap.Network.Interfaces {
		stateClass := "val-good"
		if iface.State != "UP" {
			stateClass = "val-warn"
		}
		speed := iface.Speed
		if speed == "" {
			speed = "—"
		}
		ip := iface.IPv4
		if ip == "" {
			ip = "—"
		}
		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(iface.Name)))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stateClass, escHTML(iface.State)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(speed)))
		b.WriteString(fmt.Sprintf("<td>%d</td>", iface.MTU))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(ip)))
		b.WriteString("</tr>\n")
	}
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")
	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Service Checks
// ─────────────────────────────────────────────────────────────────────

func writeServiceChecks(b *strings.Builder, snap *internal.Snapshot) {
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">8</span>Service Checks</h2>\n")

	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Service</th><th>Type</th><th>Target</th><th>Status</th><th>Response</th><th>Failures</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	for _, sc := range snap.Services {
		stateClass := "val-good"
		if sc.Status == "down" {
			stateClass = "val-bad"
		}
		if sc.Status == "degraded" {
			stateClass = "val-warn"
		}
		statusLabel := strings.ToUpper(sc.Status)
		responseStr := fmt.Sprintf("%dms", sc.ResponseMS)
		if sc.Status == "down" {
			responseStr = "—"
		}
		failStr := "0"
		failClass := ""
		if sc.ConsecutiveFailures > 0 {
			failStr = fmt.Sprintf("%d", sc.ConsecutiveFailures)
			failClass = "val-bad"
		}
		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(sc.Name)))
		b.WriteString(fmt.Sprintf("<td style=\"text-transform:uppercase;font-size:8pt\">%s</td>", escHTML(sc.Type)))
		b.WriteString(fmt.Sprintf("<td style=\"max-width:200px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--cf-text-muted)\">%s</td>", escHTML(sc.Target)))
		b.WriteString(fmt.Sprintf("<td class=\"%s\"><strong>%s</strong></td>", stateClass, statusLabel))
		b.WriteString(fmt.Sprintf("<td>%s</td>", responseStr))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", failClass, failStr))
		b.WriteString("</tr>\n")
	}
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")

	// Speed check details
	hasSpeed := false
	for _, sc := range snap.Services {
		if sc.Type == internal.ServiceCheckSpeed {
			hasSpeed = true
			break
		}
	}
	if hasSpeed {
		b.WriteString("  <h3 class=\"sub-heading\">Speed Test Results</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Check</th><th>Download</th><th>Upload</th><th>Latency</th><th>Status</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, sc := range snap.Services {
			if sc.Type != internal.ServiceCheckSpeed {
				continue
			}
			stClass := "val-good"
			if sc.Status == "degraded" {
				stClass = "val-warn"
			}
			if sc.Status == "down" {
				stClass = "val-bad"
			}
			b.WriteString(fmt.Sprintf("      <tr><td><strong>%s</strong></td>", escHTML(sc.Name)))
			b.WriteString(fmt.Sprintf("<td>%.0f Mbps</td>", sc.DownloadMbps))
			b.WriteString(fmt.Sprintf("<td>%.0f Mbps</td>", sc.UploadMbps))
			b.WriteString(fmt.Sprintf("<td>%.1f ms</td>", sc.LatencyMs))
			b.WriteString(fmt.Sprintf("<td class=\"%s\"><strong>%s</strong></td>", stClass, strings.ToUpper(sc.Status)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// GPU Monitoring
// ─────────────────────────────────────────────────────────────────────

func writeGPU(b *strings.Builder, snap *internal.Snapshot) {
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\">GPU Monitoring</h2>\n")
	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>GPU</th><th>Vendor</th><th>Usage</th><th>Temp</th><th>VRAM</th><th>Power</th><th>Encoder</th><th>Decoder</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	for _, g := range snap.GPU.GPUs {
		tempClass := "val-good"
		if g.Temperature > 85 {
			tempClass = "val-bad"
		} else if g.Temperature > 70 {
			tempClass = "val-warn"
		}
		usageClass := ""
		if g.UsagePct > 90 {
			usageClass = "val-warn"
		}
		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(g.Name)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(g.Vendor)))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%.0f%%</td>", usageClass, g.UsagePct))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%d°C</td>", tempClass, g.Temperature))
		b.WriteString(fmt.Sprintf("<td>%.0f / %.0f MB (%.0f%%)</td>", g.MemUsedMB, g.MemTotalMB, g.MemPct))
		b.WriteString(fmt.Sprintf("<td>%.0f / %.0f W</td>", g.PowerW, g.PowerMaxW))
		b.WriteString(fmt.Sprintf("<td>%.0f%%</td>", g.EncoderPct))
		b.WriteString(fmt.Sprintf("<td>%.0f%%</td>", g.DecoderPct))
		b.WriteString("</tr>\n")
	}
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")
	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Backup Monitoring
// ─────────────────────────────────────────────────────────────────────

func writeBackup(b *strings.Builder, snap *internal.Snapshot) {
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\">Backup Monitoring</h2>\n")
	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Job</th><th>Provider</th><th>Status</th><th>Last Success</th><th>Size</th><th>Snapshots</th><th>Duration</th><th>Encrypted</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	for _, j := range snap.Backup.Jobs {
		stClass := "val-good"
		if j.Status == "stale" || j.Status == "failed" {
			stClass = "val-bad"
		}
		if j.Status == "warning" {
			stClass = "val-warn"
		}
		age := ""
		if !j.LastSuccess.IsZero() {
			h := int(time.Since(j.LastSuccess).Hours())
			if h < 1 {
				age = "<1h ago"
			} else if h < 24 {
				age = fmt.Sprintf("%dh ago", h)
			} else {
				age = fmt.Sprintf("%dd ago", h/24)
			}
		}
		enc := "No"
		if j.Encrypted {
			enc = "Yes"
		}
		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(j.Name)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", strings.ToUpper(j.Provider)))
		b.WriteString(fmt.Sprintf("<td class=\"%s\"><strong>%s</strong></td>", stClass, strings.ToUpper(j.Status)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", age))
		b.WriteString(fmt.Sprintf("<td>%s</td>", fmtBytes(j.SizeBytes)))
		b.WriteString(fmt.Sprintf("<td>%d</td>", j.SnapshotCount))
		if j.Duration > 0 {
			b.WriteString(fmt.Sprintf("<td>%.0fs</td>", j.Duration))
		} else {
			b.WriteString("<td>\u2014</td>")
		}
		b.WriteString(fmt.Sprintf("<td>%s</td>", enc))
		b.WriteString("</tr>\n")
	}
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")
	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Network Speed Test
// ─────────────────────────────────────────────────────────────────────

func writeSpeedTest(b *strings.Builder, snap *internal.Snapshot) {
	r := snap.SpeedTest.Latest
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\">Network Speed Test</h2>\n")
	b.WriteString("  <div class=\"stats-grid\">\n")
	writeStatCard(b, fmt.Sprintf("%.0f Mbps", r.DownloadMbps), "Download", "")
	writeStatCard(b, fmt.Sprintf("%.0f Mbps", r.UploadMbps), "Upload", "")
	writeStatCard(b, fmt.Sprintf("%.1f ms", r.LatencyMs), "Latency", "")
	writeStatCard(b, fmt.Sprintf("%.1f ms", r.JitterMs), "Jitter", "")
	b.WriteString("  </div>\n")
	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Field</th><th>Value</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	if r.ServerName != "" {
		b.WriteString(fmt.Sprintf("    <tr><td>Server</td><td>%s</td></tr>\n", escHTML(r.ServerName)))
	}
	if r.ISP != "" {
		b.WriteString(fmt.Sprintf("    <tr><td>ISP</td><td>%s</td></tr>\n", escHTML(r.ISP)))
	}
	if r.ExternalIP != "" {
		b.WriteString(fmt.Sprintf("    <tr><td>External IP</td><td>%s</td></tr>\n", escHTML(r.ExternalIP)))
	}
	b.WriteString(fmt.Sprintf("    <tr><td>Tested</td><td>%s</td></tr>\n", r.Timestamp.Format("2 Jan 2006 15:04:05")))
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")
	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Proxmox VE
// ─────────────────────────────────────────────────────────────────────

func writeProxmox(b *strings.Builder, snap *internal.Snapshot) {
	pve := snap.Proxmox
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\">Proxmox VE</h2>\n")

	// Nodes
	if len(pve.Nodes) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\" style=\"margin-top:0\">Nodes</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Node</th><th>Status</th><th>CPU</th><th>Memory</th><th>Uptime</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, n := range pve.Nodes {
			stClass := "val-good"
			if n.Status != "online" {
				stClass = "val-bad"
			}
			memPct := 0.0
			if n.MemTotal > 0 {
				memPct = float64(n.MemUsed) / float64(n.MemTotal) * 100
			}
			b.WriteString(fmt.Sprintf("    <tr><td><strong>%s</strong></td>", escHTML(n.Name)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, escHTML(n.Status)))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", n.CPUUsage*100))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", memPct))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(fmtDurationCompact(n.Uptime))))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	// Guests
	if len(pve.Guests) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\">Guests (VMs / LXCs)</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>ID</th><th>Name</th><th>Type</th><th>Status</th><th>CPU</th><th>Memory</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, g := range pve.Guests {
			stClass := "val-good"
			if g.Status != "running" {
				stClass = "val-warn"
			}
			memPct := 0.0
			if g.MemMax > 0 {
				memPct = float64(g.MemUsed) / float64(g.MemMax) * 100
			}
			b.WriteString(fmt.Sprintf("    <tr><td>%d</td>", g.VMID))
			b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(g.Name)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(g.Type)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, escHTML(g.Status)))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", g.CPUUsage*100))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", memPct))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	// Storage
	if len(pve.Storage) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\">Storage</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Storage</th><th>Node</th><th>Type</th><th>Status</th><th>Used</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, s := range pve.Storage {
			stClass := "val-good"
			if s.Status != "available" {
				stClass = "val-bad"
			}
			b.WriteString(fmt.Sprintf("    <tr><td><strong>%s</strong></td>", escHTML(s.Storage)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(s.Node)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(s.Type)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, escHTML(s.Status)))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", s.UsedPct))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Kubernetes
// ─────────────────────────────────────────────────────────────────────

func writeKubernetes(b *strings.Builder, snap *internal.Snapshot) {
	k8s := snap.Kubernetes
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\">Kubernetes</h2>\n")

	// Cluster info
	if k8s.Version != "" || k8s.Platform != "" {
		info := ""
		if k8s.Platform != "" {
			info = k8s.Platform
		}
		if k8s.Version != "" {
			if info != "" {
				info += " "
			}
			info += k8s.Version
		}
		if k8s.ClusterName != "" {
			info += " (" + k8s.ClusterName + ")"
		}
		b.WriteString(fmt.Sprintf("  <p style=\"color:var(--cf-text-muted);font-size:9pt;margin-bottom:16px\">%s</p>\n", escHTML(info)))
	}

	// Nodes
	if len(k8s.Nodes) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\" style=\"margin-top:0\">Nodes</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Node</th><th>Status</th><th>Roles</th><th>CPU</th><th>Memory</th><th>Pods</th><th>Age</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, n := range k8s.Nodes {
			stClass := "val-good"
			if n.Status != "Ready" {
				stClass = "val-bad"
			}
			memPct := 0.0
			if n.MemTotal > 0 {
				memPct = float64(n.MemUsage) / float64(n.MemTotal) * 100
			}
			roles := n.Roles
			if roles == "" {
				roles = "\u2014"
			}
			b.WriteString(fmt.Sprintf("    <tr><td><strong>%s</strong></td>", escHTML(n.Name)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, escHTML(n.Status)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(roles)))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", n.CPUUsage*100))
			b.WriteString(fmt.Sprintf("<td>%.1f%%</td>", memPct))
			b.WriteString(fmt.Sprintf("<td>%d / %d</td>", n.PodCount, n.PodCapacity))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(n.Age)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	// Pods (limit to non-running or high-restart pods for brevity, or show all if few)
	if len(k8s.Pods) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\">Pods</h3>\n")
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Pod</th><th>Namespace</th><th>Status</th><th>Ready</th><th>Restarts</th><th>Node</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, p := range k8s.Pods {
			stClass := "val-good"
			if p.Status == "Failed" || p.Status == "CrashLoopBackOff" {
				stClass = "val-bad"
			} else if p.Status == "Pending" || p.Status != "Running" {
				stClass = "val-warn"
			}
			restartClass := ""
			if p.Restarts > 5 {
				restartClass = "val-bad"
			} else if p.Restarts > 0 {
				restartClass = "val-warn"
			}
			b.WriteString(fmt.Sprintf("    <tr><td><strong>%s</strong></td>", escHTML(p.Name)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.Namespace)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, escHTML(p.Status)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.Ready)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%d</td>", restartClass, p.Restarts))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.Node)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Tunnels & VPN
// ─────────────────────────────────────────────────────────────────────

func writeTunnels(b *strings.Builder, snap *internal.Snapshot) {
	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\">Tunnels &amp; VPN</h2>\n")

	// Cloudflared tunnels
	if snap.Tunnels.Cloudflared != nil && len(snap.Tunnels.Cloudflared.Tunnels) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\" style=\"margin-top:0\">Cloudflared Tunnels</h3>\n")
		if snap.Tunnels.Cloudflared.Version != "" {
			b.WriteString(fmt.Sprintf("  <p style=\"color:var(--cf-text-muted);font-size:8.5pt;margin-bottom:10px\">Version: %s</p>\n", escHTML(snap.Tunnels.Cloudflared.Version)))
		}
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Tunnel</th><th>Status</th><th>Connections</th><th>Routes</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, t := range snap.Tunnels.Cloudflared.Tunnels {
			stClass := "val-good"
			if t.Status == "down" || t.Status == "inactive" {
				stClass = "val-bad"
			} else if t.Status == "degraded" {
				stClass = "val-warn"
			}
			routes := "\u2014"
			if len(t.Routes) > 0 {
				routes = strings.Join(t.Routes, ", ")
			}
			b.WriteString(fmt.Sprintf("    <tr><td><strong>%s</strong></td>", escHTML(t.Name)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, escHTML(t.Status)))
			b.WriteString(fmt.Sprintf("<td>%d</td>", t.Connections))
			b.WriteString(fmt.Sprintf("<td style=\"max-width:200px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap\">%s</td>", escHTML(routes)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	// Tailscale peers
	if snap.Tunnels.Tailscale != nil && len(snap.Tunnels.Tailscale.Peers) > 0 {
		b.WriteString("  <h3 class=\"sub-heading\">Tailscale Peers</h3>\n")
		if snap.Tunnels.Tailscale.Version != "" {
			b.WriteString(fmt.Sprintf("  <p style=\"color:var(--cf-text-muted);font-size:8.5pt;margin-bottom:10px\">Version: %s &mdash; State: %s</p>\n",
				escHTML(snap.Tunnels.Tailscale.Version), escHTML(snap.Tunnels.Tailscale.BackendState)))
		}
		b.WriteString("  <div class=\"table-wrap\"><table>\n")
		b.WriteString("    <thead><tr><th>Peer</th><th>IP</th><th>Online</th><th>OS</th><th>TX</th><th>RX</th></tr></thead>\n")
		b.WriteString("    <tbody>\n")
		for _, p := range snap.Tunnels.Tailscale.Peers {
			stClass := "val-good"
			onlineStr := "Yes"
			if !p.Online {
				stClass = "val-warn"
				onlineStr = "No"
			}
			name := p.Name
			if p.ExitNode {
				name += " (exit)"
			}
			b.WriteString(fmt.Sprintf("    <tr><td><strong>%s</strong></td>", escHTML(name)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.IP)))
			b.WriteString(fmt.Sprintf("<td class=\"%s\">%s</td>", stClass, onlineStr))
			b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.OS)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", fmtBytes(p.TxBytes)))
			b.WriteString(fmt.Sprintf("<td>%s</td>", fmtBytes(p.RxBytes)))
			b.WriteString("</tr>\n")
		}
		b.WriteString("    </tbody></table></div>\n")
	}

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Parity Analysis
// ─────────────────────────────────────────────────────────────────────

func writeParity(b *strings.Builder, snap *internal.Snapshot) {
	if snap.Parity == nil || len(snap.Parity.History) == 0 {
		return
	}

	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">9</span>Parity Analysis</h2>\n")

	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Period</th><th>Duration</th><th>Speed</th><th>Errors</th><th>Action</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	for _, p := range snap.Parity.History {
		errClass := "val-good"
		if p.Errors > 0 {
			errClass = "val-bad"
		}
		speedClass := ""
		if p.SpeedMBs > 0 && p.SpeedMBs < 30 {
			speedClass = "val-bad"
		} else if p.SpeedMBs > 0 && p.SpeedMBs < 60 {
			speedClass = "val-warn"
		}
		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.Date)))
		b.WriteString(fmt.Sprintf("<td><strong>%s</strong></td>", escHTML(fmtDurationSecs(p.Duration))))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%.1f MB/s</td>", speedClass, p.SpeedMBs))
		b.WriteString(fmt.Sprintf("<td class=\"%s\">%d</td>", errClass, p.Errors))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(p.Action)))
		b.WriteString("</tr>\n")
	}
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Recommended Actions
// ─────────────────────────────────────────────────────────────────────

func writeActions(b *strings.Builder, snap *internal.Snapshot) {
	// Collect findings that have actions
	var actionFindings []internal.Finding
	for _, f := range snap.Findings {
		if f.Action != "" {
			actionFindings = append(actionFindings, f)
		}
	}
	if len(actionFindings) == 0 {
		return
	}

	// Sort by severity (critical first)
	actionFindings = groupFindings(actionFindings)

	b.WriteString("<div class=\"section\">\n")
	b.WriteString("  <h2 class=\"section-heading\"><span class=\"section-num\">10</span>Recommended Actions</h2>\n")

	b.WriteString("  <div class=\"table-wrap\"><table>\n")
	b.WriteString("    <thead><tr><th>Action</th><th>Priority</th><th>Estimated Impact</th><th>Cost</th></tr></thead>\n")
	b.WriteString("    <tbody>\n")
	for _, f := range actionFindings {
		priority := f.Priority
		if priority == "" {
			// Derive from severity
			switch f.Severity {
			case internal.SeverityCritical:
				priority = "Immediate"
			case internal.SeverityWarning:
				priority = "Short-term"
			default:
				priority = "Medium-term"
			}
		}
		impact := f.Impact
		if impact == "" {
			impact = "\u2014"
		}
		cost := f.Cost
		if cost == "" {
			cost = "\u2014"
		}
		pColor := priorityColor(priority)
		b.WriteString("      <tr>")
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(f.Action)))
		b.WriteString(fmt.Sprintf("<td class=\"priority-cell\" style=\"color: %s;\"><strong>%s</strong></td>", pColor, escHTML(priority)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(impact)))
		b.WriteString(fmt.Sprintf("<td>%s</td>", escHTML(cost)))
		b.WriteString("</tr>\n")
	}
	b.WriteString("    </tbody>\n")
	b.WriteString("  </table></div>\n")

	b.WriteString("</div>\n")
}

// ─────────────────────────────────────────────────────────────────────
// Footer
// ─────────────────────────────────────────────────────────────────────

func writeFooter(b *strings.Builder, snap *internal.Snapshot) {
	// Dashed top border (CF Workers style)
	b.WriteString("<div style=\"position: relative; padding-top: 24px;\">\n")
	b.WriteString("  <div style=\"position: absolute; top: 0; left: 0; right: 0; height: 1px; background-image: linear-gradient(to right, var(--cf-border) 50%, transparent 50%); background-size: 12px 1px; background-repeat: repeat-x;\"></div>\n")
	b.WriteString(fmt.Sprintf("  <p style=\"font-size: 8.5pt; color: var(--cf-text-subtle); font-style: italic; margin-bottom: 16px; line-height: 1.6;\">This report was generated from a read-only diagnostic session on %s. No changes were made to the system.</p>\n",
		escHTML(snap.Timestamp.Format("2 January 2006"))))

	// Data sources
	sources := []string{}
	if len(snap.SMART) > 0 {
		sources = append(sources, "SMART")
	}
	if len(snap.Logs.DmesgErrors) > 0 || len(snap.Logs.SyslogErrors) > 0 {
		sources = append(sources, "dmesg", "syslog")
	}
	sources = append(sources, "/proc/meminfo", "/proc/stat")
	if snap.Docker.Available {
		sources = append(sources, "docker")
	}
	if snap.Parity != nil && len(snap.Parity.History) > 0 {
		sources = append(sources, "parity-checks.log")
	}

	b.WriteString(fmt.Sprintf("  <p style=\"font-size: 8pt; color: var(--cf-text-subtle); text-align: center;\">Data sources: %s.</p>\n",
		escHTML(strings.Join(sources, ", "))))
	b.WriteString("</div>\n")
}
