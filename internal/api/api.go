// Package api provides the HTTP API and web dashboard for nas-doctor.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/mcdays94/nas-doctor/internal/collector"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/fleet"
	"github.com/mcdays94/nas-doctor/internal/livetest"
	"github.com/mcdays94/nas-doctor/internal/notifier"
	"github.com/mcdays94/nas-doctor/internal/scheduler"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// Theme names
const (
	ThemeMidnight = "midnight" // dark precision
	ThemeClean    = "clean"    // light minimal
	DefaultTheme  = ThemeMidnight
)

// Server holds dependencies for the HTTP API.
type Server struct {
	store     storage.Store
	scheduler *scheduler.Scheduler
	collector *collector.Collector
	metrics   *notifier.Metrics
	fleet     *fleet.Manager
	logger    *slog.Logger
	version   string
	startTime time.Time
	// speedTestRunner is the function invoked by handleTestServiceCheck for
	// speed-type checks. Nil means the handler will fall back to
	// collector.RunSpeedTest (the default). Tests override this to inject
	// deterministic results without needing the Ookla CLI.
	speedTestRunner scheduler.SpeedTestRunner
	// tracerouteRunner is the function invoked by handleTestServiceCheck
	// for traceroute-type checks. Nil means the handler will fall back
	// to collector.RunMTR. Tests override this to inject deterministic
	// results without needing mtr installed. See issue #189.
	tracerouteRunner scheduler.TracerouteRunner
	// streamingTracerouteRunner is the function invoked by
	// handleTestServiceCheckStream for the SSE Test endpoint. Nil
	// means the handler will fall back to collector.RunStreamingMTR.
	// Tests inject a fake so they don't need a real mtr binary.
	// Issue #224.
	streamingTracerouteRunner collector.StreamingTracerouteRunner
	// streamingSpeedTestRunner is the function invoked by
	// handleTestServiceCheckStream for type=speed checks. Nil
	// means the handler will fall back to
	// collector.RunStreamingSpeedTest. Tests inject a fake so they
	// don't need a real speedtest tool installed.
	//
	// Deliberately separate from the dashboard's livetest.Registry
	// (handleSpeedtestRun / handleSpeedtestStream): the Test
	// button is ad-hoc and ephemeral — it must not collapse onto
	// whatever scheduled or manual run is currently driving the
	// dashboard's singleton, and it must not write history.
	// Issue #318.
	streamingSpeedTestRunner collector.StreamingSpeedTestRunner
	// borgRunner is the BorgRunner used by the external-Borg Test
	// endpoint (POST /api/v1/backup-monitor/borg/test) and the
	// scheduler's external-repo polling. Nil means the handler
	// falls back to collector.NewExecBorgRunner (production
	// subprocess path). Tests override this to inject canned
	// responses. Issue #279.
	borgRunner collector.BorgRunner
	// borgTestEnvLookup resolves env var names for the Borg Test
	// endpoint. Nil → os.Getenv. Tests override this so a fake
	// passphrase value can be resolved without exporting it into
	// the test process env. Issue #279.
	borgTestEnvLookup func(string) string
	// duplicacyRunner is the DuplicacyRunner used by the Duplicacy
	// Test endpoint (POST /api/v1/backup-monitor/duplicacy/test).
	// Nil means the handler falls back to
	// collector.NewDiskDuplicacyRunner (production filesystem read).
	// Tests override this to inject canned responses without
	// touching the real filesystem. PRD #310 / issue #313.
	duplicacyRunner collector.DuplicacyRunner
	// testLiveTestRegistry is a test-only override for the
	// LiveTestRegistry resolved from s.scheduler. Production code
	// always reads through s.liveTestRegistry() which checks this
	// field first; tests inject a fake registry so they don't have
	// to construct a full Scheduler. PRD #283 / issue #285.
	testLiveTestRegistry interface {
		StartTest(ctx context.Context) (*livetest.LiveTest, error)
		GetLive(testID int64) (*livetest.LiveTest, bool)
		InProgress() bool
		// Issue #304 — Cancel an in-flight test.
		Cancel(testID int64) error
	}
	// dataEphemeral is set at startup from cmd/nas-doctor/main.go via
	// SetDataPersistent. When true, the /api/v1/status response carries
	// data_ephemeral=true so the dashboard renders a loud banner telling
	// the user their /data mount is actually on the container's overlay
	// filesystem and will be wiped on every recreation. The field is
	// stored in its user-visible polarity (ephemeral=bad) so the zero
	// value is the safe default — bare Servers in tests and demo mode
	// don't scare users with a false-positive banner. See #227.
	dataEphemeral bool
	// ensureLatestMu serializes ensureLatestSnapshot so concurrent
	// readers (e.g. parallel /metrics scrapes plus an API hit) do not
	// race on the lazy-hydration path that loads from disk and
	// populates the scheduler cache + Prometheus gauge family. See
	// #305 for the post-restart silent-window class of bug this
	// helper closes.
	ensureLatestMu sync.Mutex
	// settingsMu serialises every read-modify-write of the persisted
	// settings blob. See settings_store.go.
	settingsMu sync.Mutex
	// secretKey is what placeholders for stored secrets are derived from.
	// See secrets.go.
	secretKeyOnce sync.Once
	secretKey     []byte
	// loginLimiter throttles failed sign-in attempts. See auth.go.
	loginLimiter loginLimiter
	// keyless remembers what uses this instance without the API key, so
	// Settings can say what turning sign-in on would affect. See access.go.
	keyless keylessTracker
	// staticWebhooks are webhooks from the environment or config file
	// (NAS_DOCTOR_WEBHOOK_URL). They are delivered to alongside the ones
	// saved in Settings and never written to the settings blob.
	staticWebhooks []internal.WebhookConfig
	// bootScanInterval is the interval the process was started with
	// (NAS_DOCTOR_INTERVAL / -interval), formatted like a settings value.
	// It is the default scan interval until the user saves another.
	bootScanInterval string
	// adHocSpeedTestBusy is 1 while a Test-button speed test is running.
	// The streaming test endpoint runs its own speed test outside the
	// dashboard's singleton, so without a cap each request would start
	// another full-bandwidth test.
	adHocSpeedTestBusy atomic.Bool
}

// SetDataPersistent records whether /data resolved to a real bind-mount
// at startup. main.go runs the check via cmd/nas-doctor.warnIfDataEphemeral
// and calls this before wiring the router. When persistent=false,
// /api/v1/status exposes data_ephemeral=true and the dashboard shows a
// red banner pointing the user at the container bind-mount they need to
// fix. #227.
func (s *Server) SetDataPersistent(persistent bool) {
	s.dataEphemeral = !persistent
}

// New creates a new API server.
func New(store storage.Store, sched *scheduler.Scheduler, coll *collector.Collector, metrics *notifier.Metrics, fleetMgr *fleet.Manager, logger *slog.Logger, version string) *Server {
	return &Server{
		store:     store,
		scheduler: sched,
		collector: coll,
		metrics:   metrics,
		fleet:     fleetMgr,
		logger:    logger,
		version:   version,
		startTime: time.Now(),
		// dataEphemeral defaults to the zero value (false = persistent).
		// main.go overrides via SetDataPersistent once the startup check
		// has run. Safe default: no false-positive banner. #227
	}
}

// Router returns the configured chi router with all routes.
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()

	// Baseline middleware — cheap, applied to every route.
	r.Use(middleware.RequestID)
	// Before RealIP: the socket's own address is what decides whether a
	// request is local (access.go).
	r.Use(capturePeerAddr)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Compress(5))
	r.Use(s.securityHeaders)
	r.Use(s.limitRequestBody)
	// Another site's page may read monitoring data on installs without
	// sign-in, as before. It may no longer read or change configuration:
	// the previous wildcard policy let any web page rewrite settings
	// through a visitor's browser.
	r.Use(s.crossOriginReads)
	r.Use(s.sameOriginGuard)
	// One gate for everything. What it asks for depends on the access
	// mode: nothing without an API key, the key on the historical API
	// routes when sign-in is off, and the key or a signed-in browser on
	// every route when sign-in is on (access.go, auth.go).
	r.Use(s.authMiddleware)

	// Sign-in for the browser UI.
	r.Get("/login", s.handleLoginPage)
	r.Post("/api/v1/auth/login", s.handleLogin)
	r.Post("/api/v1/auth/logout", s.handleLogout)
	r.Get("/api/v1/access", s.handleAccessStatus)
	r.Post("/api/v1/access/dismiss-notice", s.handleDismissAccessNotice)

	// Long-running test endpoints — registered BEFORE the Timeout group.
	// Speed-type service-check tests invoke the Ookla CLI, which can take
	// 10-60s, so we can't subject them to the 30s router-wide timeout.
	// RunCheck uses its own per-check context from cfg.TimeoutSec.
	r.Post("/api/v1/service-checks/test", s.handleTestServiceCheck)
	// SSE streaming variant for long-running Test invocations
	// (traceroute only in this slice — issue #224). Lives outside
	// the Timeout group so the EventSource connection can stay
	// open for the full 10-cycle traceroute (~10-30s).
	r.Post("/api/v1/service-checks/test-stream", s.handleTestServiceCheckStream)

	// SSE live-progress endpoints (PRD #283 / issue #285). Both routes
	// run OUTSIDE the 30s Timeout group: POST /run kicks off a 30-60s
	// test and waits for the start handle (idempotent — almost always
	// returns immediately, but the runner's lazy-init may briefly
	// delay), GET /stream/{id} keeps the EventSource connection open
	// for the full test lifetime. Browser EventSource cannot set an
	// Authorization header; it authenticates with the session cookie.
	r.Post("/api/v1/speedtest/run", s.handleSpeedtestRun)
	r.Get("/api/v1/speedtest/stream/{test_id}", s.handleSpeedtestStream)
	// Cancel an in-flight test (issue #304). POST chosen over DELETE
	// to keep the verb consistent with /run (both produce side-effects
	// on the registry's singleton state) and to avoid the dashboard
	// having to special-case fetch() for DELETE on older browsers.
	r.Post("/api/v1/speedtest/cancel/{test_id}", s.handleSpeedtestCancel)
	// Per-sample JSON for COMPLETED tests (PRD #283 slice 3 / #286).
	// Strict separation from /stream/{id}: in-flight tests get a 404
	// here with a hint pointing at /stream/{id}. Lives outside the
	// 30s timeout group because the samples query is fast (single
	// indexed read) but kept on the same line as run/stream for the
	// route-grouping reader's mental model.
	r.Get("/api/v1/speedtest/samples/{test_id}", s.handleSpeedtestSamples)

	// Standard-latency routes — 30s soft timeout via a Group so we don't
	// apply it to the long-running route above.
	r.Group(func(r chi.Router) {
		r.Use(middleware.Timeout(30 * time.Second))

		// Health endpoint — always public (Docker HEALTHCHECK, K8s probes, load balancers)
		r.Get("/api/v1/health", s.handleHealth)

		// Core API routes.
		r.Route("/api/v1", func(r chi.Router) {
			r.Get("/status", s.handleStatus)
			r.Get("/snapshot/latest", s.handleLatestSnapshot)
			r.Get("/snapshot/{id}", s.handleGetSnapshot)
			r.Get("/snapshots", s.handleListSnapshots)
			r.Post("/scan", s.handleTriggerScan)
			r.Get("/report", s.handleReport)
		})

		// Prometheus metrics. Wrapped so a scrape that arrives before
		// the first scan tick (or before any API hit) lazily hydrates
		// s.latest from disk and populates the gauge family — closes
		// the post-restart silent-window where /metrics returned
		// zero/missing values for any gauge derived from s.latest
		// until /api/v1/snapshot/latest happened to be hit. Issue
		// #305.
		if s.metrics != nil {
			promHandler := promhttp.HandlerFor(s.metrics.Registry(), promhttp.HandlerOpts{})
			r.Handle("/metrics", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.ensureLatestSnapshot()
				promHandler.ServeHTTP(w, r)
			}))
		}

		// Extended API routes (settings, disks, history, notifications)
		s.RegisterExtendedRoutes(r)
	})

	// Chart library JS
	r.Get("/js/charts.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(ChartJS))
	})

	// Shared dashboard rendering JS
	r.Get("/js/dashboard.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(DashboardJS))
	})

	// Shared design system CSS
	r.Get("/css/shared.css", serveSharedCSS)

	// Icons
	r.Get("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		settings := s.getSettings()
		icon := settings.Icon
		if icon == "" {
			icon = "icon3"
		}
		serveIcon(w, icon)
	})
	r.Get("/favicon.png", func(w http.ResponseWriter, r *http.Request) {
		settings := s.getSettings()
		icon := settings.Icon
		if icon == "" {
			icon = "icon3"
		}
		serveIcon(w, icon)
	})
	r.Get("/icons/{name}.png", func(w http.ResponseWriter, r *http.Request) {
		serveIcon(w, chi.URLParam(r, "name"))
	})
	r.Get("/api/v1/icons", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"default":   "icon3",
			"available": ListIcons(),
		})
	})

	// Web dashboard
	r.Get("/", s.handleDashboard)
	r.Get("/theme/{theme}", s.handleDashboardTheme)

	return r
}

// ---------- Handlers ----------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-NAS-Doctor", "true")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"nas_doctor": true,
		"version":    s.version,
		"uptime":     time.Since(s.startTime).String(),
		"themes":     []string{ThemeMidnight, ThemeClean},
	})
}

type statusResponse struct {
	Hostname          string              `json:"hostname"`
	Platform          string              `json:"platform"`
	Version           string              `json:"version"`
	Uptime            string              `json:"uptime"`
	LastScan          string              `json:"last_scan"`
	ScanIntervalSecs  int                 `json:"scan_interval_secs"`
	ScanRunning       bool                `json:"scan_running"`
	CriticalCount     int                 `json:"critical_count"`
	WarningCount      int                 `json:"warning_count"`
	InfoCount         int                 `json:"info_count"`
	OverallHealth     string              `json:"overall_health"`
	Sections          *DashboardSections  `json:"sections,omitempty"`
	ChartRangeHours   int                 `json:"chart_range_hours"`
	SectionHeights    map[string]int      `json:"section_heights,omitempty"`
	SectionOrder      map[string][]string `json:"section_order,omitempty"`
	DismissedFindings []string            `json:"dismissed_findings,omitempty"`
	// DataEphemeral is true when /data resolved to the same device as /
	// at startup, meaning the SQLite DB lives on the container's overlay
	// filesystem and will be wiped on every container recreation. The
	// dashboard renders a warning banner when this is true. Absent
	// (omitempty) on the happy path so unrelated consumers of the status
	// endpoint don't need to care. Issue #227.
	DataEphemeral bool `json:"data_ephemeral,omitempty"`
	// AccessNotice is true on an install whose API key guards only part
	// of the API (it predates sign-in) until the notice is dismissed.
	// The dashboard uses it to say that sign-in is now available.
	AccessNotice bool `json:"access_notice,omitempty"`
	// BackupMonitor surfaces the count of enabled external Borg and
	// Duplicacy repos configured via Settings → Backup Monitors. The
	// dashboard JS reads these counts to detect the "configured but
	// awaiting first scan" window and render the "Initial scan pending"
	// placeholder instead of the misleading "No backup provider detected"
	// copy. Paths and credentials are intentionally NOT exposed — counts
	// are sufficient signal for the render-branch decision. Absent via
	// omitempty when both counts are zero. Issue #328.
	BackupMonitor *backupMonitorStatus `json:"backup_monitor,omitempty"`
}

// backupMonitorStatus carries the per-provider count of enabled external
// repos from settings. Issue #328.
type backupMonitorStatus struct {
	BorgCount      int `json:"borg_count"`
	DuplicacyCount int `json:"duplicacy_count"`
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	resp := statusResponse{Version: s.version}
	// Surface the startup persistence check to the dashboard (#227).
	// dataEphemeral defaults to the zero value (false = persistent)
	// so bare Servers in tests/demo mode don't render a false-positive
	// banner. main.go sets it via SetDataPersistent at startup.
	resp.DataEphemeral = s.dataEphemeral
	settings := s.getSettings()
	resp.AccessNotice = accessNoticeDue(settings)
	dismissed := make(map[string]struct{}, len(settings.DismissedFindings))
	for _, title := range settings.DismissedFindings {
		dismissed[title] = struct{}{}
	}

	if s.scheduler != nil {
		resp.ScanRunning = s.scheduler.IsRunning()
		resp.ScanIntervalSecs = int(s.scheduler.Interval().Seconds())
	}

	snap := s.ensureLatestSnapshot()
	if snap != nil {
		resp.Hostname = snap.System.Hostname
		resp.Platform = snap.System.Platform
		resp.Uptime = formatDuration(time.Duration(snap.System.UptimeSecs) * time.Second)
		resp.LastScan = snap.Timestamp.Format(time.RFC3339)

		for _, f := range snap.Findings {
			if _, ok := dismissed[f.Title]; ok {
				continue
			}
			switch f.Severity {
			case "critical":
				resp.CriticalCount++
			case "warning":
				resp.WarningCount++
			case "info":
				resp.InfoCount++
			}
		}

		if resp.CriticalCount > 0 {
			resp.OverallHealth = "critical"
		} else if resp.WarningCount > 0 {
			resp.OverallHealth = "warning"
		} else {
			resp.OverallHealth = "healthy"
		}
	}

	// Include section visibility, chart range, and dismissed findings from settings
	resp.Sections = &settings.Sections
	resp.ChartRangeHours = settings.ChartRangeHours
	if resp.ChartRangeHours == 0 {
		resp.ChartRangeHours = 1
	}
	resp.SectionHeights = settings.SectionHeights
	resp.SectionOrder = settings.SectionOrder
	resp.DismissedFindings = settings.DismissedFindings

	// Surface enabled-only external-backup-repo counts so the dashboard
	// JS can render the "Initial scan pending" placeholder during the
	// post-deploy window before snap.Backup is populated (issue #328).
	// Disabled entries are intentionally skipped — a user who has set
	// Enabled=false should not see the awaiting placeholder forever.
	var borgEnabled, duplicacyEnabled int
	for _, r := range settings.BackupMonitor.Borg {
		if r.Enabled {
			borgEnabled++
		}
	}
	for _, d := range settings.BackupMonitor.Duplicacy {
		if d.Enabled {
			duplicacyEnabled++
		}
	}
	if borgEnabled > 0 || duplicacyEnabled > 0 {
		resp.BackupMonitor = &backupMonitorStatus{
			BorgCount:      borgEnabled,
			DuplicacyCount: duplicacyEnabled,
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// ensureLatestSnapshot returns the most recent snapshot, hydrating the
// scheduler's in-memory cache and the Prometheus gauge family from disk
// on first access if neither has been populated yet. This is the single
// hydration point shared by every reader of s.latest — the API
// /snapshot/latest path, the /metrics scraper, /api/v1/status,
// /api/v1/report, drive_events.currentPlatform, and the per-disk
// detail endpoints.
//
// Why a single helper: prior to issue #305, /metrics read s.latest
// directly with no fallback path. After a container restart, every
// gauge derived from s.latest read zero/missing values until either a
// full Collect tick fired (up to 7 days on installs with high
// scan_interval) or some other endpoint coincidentally hit the
// API-side hydration in handleLatestSnapshot. Centralising the
// hydration here means every reader benefits from the same warm-up
// behaviour, and any future gauge added to notifier.Metrics inherits
// the post-restart safety net for free.
//
// Behaviour:
//   - If the scheduler already holds a snapshot, return it (same path
//     as scheduler.Latest, which also runs the speed-test history
//     hydration so /metrics sees the same numbers as /snapshot/latest).
//   - Otherwise load the latest persisted snapshot from storage. On a
//     successful disk read we ALSO seed the scheduler cache via
//     SetLatest and prime the Prometheus gauge family via Update so
//     subsequent /metrics scrapes don't repeat the disk round-trip.
//   - On store error or empty database (fresh install), return nil and
//     let the caller render its own empty-state.
//
// Concurrency: serialised by ensureLatestMu. Multiple concurrent
// /metrics scrapes plus an API hit will fall through to a single disk
// read; subsequent callers see the populated cache and return without
// re-hitting storage. Idempotent — once the scheduler cache is
// populated, the helper short-circuits at the scheduler.Latest call.
func (s *Server) ensureLatestSnapshot() *internal.Snapshot {
	// Fast path: scheduler already has a snapshot. No mutex needed —
	// scheduler.Latest is itself goroutine-safe (RWMutex protected) and
	// re-running it on every call is cheap. Still routes through
	// scheduler.Latest so the speed-test history hydration (#294) runs.
	if s.scheduler != nil {
		if snap := s.scheduler.Latest(); snap != nil {
			return snap
		}
	}

	// Slow path: scheduler cache empty (or scheduler nil). Serialise
	// the disk read + cache seeding so concurrent callers don't race.
	s.ensureLatestMu.Lock()
	defer s.ensureLatestMu.Unlock()

	// Re-check under the lock — another goroutine may have populated
	// the cache while we waited for the mutex.
	if s.scheduler != nil {
		if snap := s.scheduler.Latest(); snap != nil {
			return snap
		}
	}

	if s.store == nil {
		return nil
	}
	snap, err := s.store.GetLatestSnapshot()
	if err != nil || snap == nil {
		return nil
	}

	// Seed the scheduler cache so subsequent readers (including the
	// next /metrics scrape) hit the fast path. SetLatest is a simple
	// pointer swap under the scheduler's write lock; safe to call
	// while holding ensureLatestMu.
	if s.scheduler != nil {
		s.scheduler.SetLatest(snap)
		// Re-fetch via scheduler.Latest to pick up any post-cache
		// hydration the scheduler applies (e.g. speed-test history).
		if hydrated := s.scheduler.Latest(); hydrated != nil {
			snap = hydrated
		}
	}

	// Prime the Prometheus gauge family. Without this, the very first
	// /metrics scrape after restart would still see empty gauges even
	// though we just hydrated s.latest — Update is what writes the
	// snapshot's values onto the registry. Subsequent ticks of the
	// scheduler's full scan loop call Update again with fresh data.
	if s.metrics != nil {
		s.metrics.Update(snap)
	}

	return snap
}

func (s *Server) handleLatestSnapshot(w http.ResponseWriter, r *http.Request) {
	snap := s.ensureLatestSnapshot()
	if snap == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no snapshots available"})
		return
	}
	// Enrich parity checks with avg/max array temperature from smart_history
	s.enrichParityTemps(snap)
	// Apply user's Docker hidden-containers filter (issue #204). Scope is
	// intentionally narrow: only DockerInfo.Containers is filtered — Top
	// Processes container attribution is preserved so users still see
	// which container is chewing CPU even when the Docker tile hides it.
	s.applyDockerHiddenContainers(snap)
	// Hydrate snap.SpeedTest.Latest from speedtest_history when the
	// in-memory snapshot does not carry it (issue #290 / Slice A of
	// #261). Closes the cold-start gap where /snapshot/latest returns
	// speed_test=null right after a container restart even though
	// historical rows exist — the dashboard widget would render the
	// "first-boot" empty-state copy in that window. Hydration is a
	// FALLBACK: if the in-memory snapshot already has Latest, we
	// preserve it (live data always wins over a stale history row).
	s.hydrateSpeedTestFromHistory(snap)
	writeJSON(w, http.StatusOK, snap)
}

// hydrateSpeedTestFromHistory populates snap.SpeedTest.Latest from the
// most-recent speedtest_history row if and only if Latest is nil.
// Snap is mutated in place. Errors during the lookup are logged and
// swallowed — a missing speed-test card on the dashboard is a strictly
// better outcome than a 500 on /snapshot/latest. Issue #290.
func (s *Server) hydrateSpeedTestFromHistory(snap *internal.Snapshot) {
	if snap == nil {
		return
	}
	// Already populated — live data wins.
	if snap.SpeedTest != nil && snap.SpeedTest.Latest != nil {
		return
	}
	latest, ok, err := s.store.GetLatestSpeedTestResult()
	if err != nil {
		s.logger.Warn("hydrate speedtest from history failed", "error", err)
		return
	}
	if !ok || latest == nil {
		return
	}
	if snap.SpeedTest == nil {
		snap.SpeedTest = &internal.SpeedTestInfo{}
	}
	snap.SpeedTest.Available = true
	snap.SpeedTest.Latest = latest
}

// applyDockerHiddenContainers filters out containers in the user's hidden
// list from the snapshot's Docker.Containers slice and stamps the hidden
// count onto DockerInfo.HiddenCount for the frontend header. Mutates the
// snapshot in place. Issue #204.
//
// Scope boundary — this function must NOT modify snap.System.TopProcesses.
// Users want to know which container is chewing CPU even when they've
// hidden the Docker tile for scroll-length reasons.
func (s *Server) applyDockerHiddenContainers(snap *internal.Snapshot) {
	if snap == nil {
		return
	}
	settings := s.getSettings()
	if len(settings.DockerHiddenContainers) == 0 {
		return
	}
	hidden := make(map[string]struct{}, len(settings.DockerHiddenContainers))
	for _, n := range settings.DockerHiddenContainers {
		trimmed := strings.TrimSpace(n)
		if trimmed == "" {
			continue
		}
		hidden[trimmed] = struct{}{}
	}
	if len(hidden) == 0 {
		return
	}
	kept := snap.Docker.Containers[:0:0]
	hiddenCount := 0
	for _, c := range snap.Docker.Containers {
		if _, match := hidden[c.Name]; match {
			hiddenCount++
			continue
		}
		kept = append(kept, c)
	}
	snap.Docker.Containers = kept
	snap.Docker.HiddenCount = hiddenCount
}

// enrichParityTemps computes avg/max array temperature during each parity check
// by querying smart_history for the check's time window.
func (s *Server) enrichParityTemps(snap *internal.Snapshot) {
	if snap == nil || snap.Parity == nil || len(snap.Parity.History) == 0 {
		return
	}
	for i := range snap.Parity.History {
		pc := &snap.Parity.History[i]
		if pc.Duration <= 0 || pc.Date == "" {
			continue
		}
		start, err := time.Parse("2006 Jan  2 15:04:05", pc.Date)
		if err != nil {
			start, err = time.Parse("2006 Jan 2 15:04:05", pc.Date)
		}
		if err != nil {
			continue
		}
		end := start.Add(time.Duration(pc.Duration) * time.Second)
		avg, max, err := s.store.GetAvgTempDuringRange(start, end)
		if err == nil && avg > 0 {
			pc.AvgTempC = math.Round(avg*10) / 10
			pc.MaxTempC = math.Round(max*10) / 10
		}
	}
}

func (s *Server) handleGetSnapshot(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	snap, err := s.store.GetSnapshot(id)
	if err != nil || snap == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "snapshot not found"})
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	summaries, err := s.store.ListSnapshots(50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if summaries == nil {
		summaries = []storage.SnapshotSummary{}
	}
	writeJSON(w, http.StatusOK, summaries)
}

func (s *Server) handleTriggerScan(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "scanner not available in demo mode"})
		return
	}
	if s.scheduler.IsRunning() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "scan already in progress"})
		return
	}
	go s.scheduler.RunOnce()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "scan started"})
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	snap := s.ensureLatestSnapshot()
	if snap == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no snapshot available for report"})
		return
	}
	// Fetch sparkline data for inline SVG charts
	var sparks ReportSparklines
	if s.store != nil {
		if sysH, err := s.store.GetSystemSparkline(60); err == nil {
			sparks.System = sysH
		}
		if diskH, err := s.store.GetAllDiskSparklines(60); err == nil {
			sparks.Disks = diskH
		}
		// Pre-load per-drive maintenance events keyed by slot_key
		// (issue #130). Resolves the same way the API and UI do:
		// ArraySlot on Unraid, Serial otherwise. One query per drive
		// is acceptable here — reports are generated on-demand and
		// bounded by the drive count (typically < 30).
		if len(snap.SMART) > 0 {
			sparks.DriveEventsBySlot = make(map[string][]storage.DriveEvent, len(snap.SMART))
			seen := make(map[string]bool, len(snap.SMART))
			for _, sm := range snap.SMART {
				slotKey := resolveReportSlotKey(sm)
				if slotKey == "" || seen[slotKey] {
					continue
				}
				seen[slotKey] = true
				if events, err := s.store.ListDriveEvents(slotKey); err == nil && len(events) > 0 {
					sparks.DriveEventsBySlot[slotKey] = events
				}
			}
		}
	}
	html := GenerateReport(snap, sparks)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", "inline; filename=\"nas-doctor-report.html\"")
	w.Write([]byte(html))
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	// Serve the theme saved in settings (not hardcoded)
	settings := s.getSettings()
	s.serveDashboard(w, settings.Theme)
}

// handleDashboardTheme switches the saved theme and returns to the
// dashboard, as it always has (the startup banner advertises these URLs).
// The write goes through updateSettings so it cannot race a settings save.
func (s *Server) handleDashboardTheme(w http.ResponseWriter, r *http.Request) {
	theme := chi.URLParam(r, "theme")
	if theme == ThemeMidnight || theme == ThemeClean {
		if _, err := s.updateSettings(func(st *Settings) error {
			st.Theme = theme
			return nil
		}); err != nil {
			s.logger.Warn("failed to save theme", "error", err)
		}
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) serveDashboard(w http.ResponseWriter, theme string) {
	var html string
	switch theme {
	case ThemeClean:
		html = DashboardClean
	default:
		html = DashboardMidnight
	}
	html = strings.Replace(html, "__VERSION__", s.version, -1)
	// Force the browser to revalidate the dashboard HTML on every load.
	// The HTML embeds `<script src="/js/dashboard.js?v=<VERSION>">` with
	// VERSION baked at render time; if the HTML itself is cached, the
	// `?v=` cache-bust points at a stale URL after an upgrade and the
	// browser keeps serving the old bundle. Matches the pattern already
	// used for /js/dashboard.js and /js/charts.js (see #234).
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(html))
}

// servePage writes a template body with __VERSION__ substituted to the
// current server version. Page templates use this placeholder to
// cache-bust /css/shared.css (and /js/*.js) on every release, so the
// URL in the rendered HTML changes whenever the binary version changes.
// See issue #229 for the v0.9.7-rc3 UAT incident that motivated this.
func (s *Server) servePage(w http.ResponseWriter, body string) {
	body = strings.Replace(body, "__VERSION__", s.version, -1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(body))
}

// ---------- Helpers ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func formatDuration(d time.Duration) string {
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	if days > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	return fmt.Sprintf("%dh %dm", hours, int(d.Minutes())%60)
}
