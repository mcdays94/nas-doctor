package api

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"fmt"
	"path/filepath"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/collector"
	"github.com/mcdays94/nas-doctor/internal/notifier"
	"github.com/mcdays94/nas-doctor/internal/scheduler"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// ---------- Settings types ----------

// Settings represents the user-configurable application settings stored in the DB.
type Settings struct {
	SettingsVersion   int                     `json:"settings_version"`
	ScanInterval      string                  `json:"scan_interval"`
	SpeedTestInterval string                  `json:"speedtest_interval,omitempty"` // e.g. "4h", "1h", "30m"
	SpeedTestSchedule []string                `json:"speedtest_schedule"`           // specific times: ["03:00"]; empty = interval mode (must persist, NOT omitempty — see #333)
	SpeedTestDay      string                  `json:"speedtest_day,omitempty"`      // "monday"-"sunday" or "1","15" for monthly
	Theme             string                  `json:"theme"`
	Icon              string                  `json:"icon"`
	Notifications     SettingsNotifications   `json:"notifications"`
	ServiceChecks     SettingsServiceChecks   `json:"service_checks"`
	LogPush           SettingsLogForward      `json:"log_push"`
	Retention         RetentionSettings       `json:"retention"`
	Backup            BackupSettings          `json:"backup"`
	Sections          DashboardSections       `json:"sections"`
	Proxmox           SettingsProxmox         `json:"proxmox"`
	Kubernetes        SettingsKubernetes      `json:"kubernetes"`
	APIKey            string                  `json:"api_key,omitempty"` // Instance API key for fleet auth
	Access            AccessSettings          `json:"access"`            // Who is asked for the key (access.go)
	Fleet             []internal.RemoteServer `json:"fleet,omitempty"`
	DismissedFindings []string                `json:"dismissed_findings,omitempty"`
	CostPerTB         float64                 `json:"cost_per_tb,omitempty"`     // Drive replacement cost per TB (user's currency)
	ChartRangeHours   int                     `json:"chart_range_hours"`         // Persisted chart time range (1, 24, 168)
	SectionHeights    map[string]int          `json:"section_heights,omitempty"` // Persisted section resize heights (section name → px)
	SectionOrder      map[string][]string     `json:"section_order,omitempty"`   // Persisted drag-and-drop column order ({"cols": [["findings","docker"], ...]})

	// AdvancedScans holds the per-subsystem scan-policy knobs surfaced
	// under "Advanced" in the settings UI. Introduced by schema v3
	// (#239 / slice 2). Prior to v3 the SMART sub-struct lived at
	// Settings.SMART; the v2→v3 migration in getSettings() relocates
	// it into AdvancedScans.SMART and seeds IntervalSec=0 ("use
	// global") for every new subsystem.
	//
	// Slice 2a (#259) only persists AdvancedScans.*.IntervalSec —
	// the scheduler does NOT yet consume it. Slice 2b (#260) wires
	// the values into the scan loop via a new ScanDispatcher.
	AdvancedScans AdvancedScansSettings `json:"advanced_scans"`

	// DockerHiddenContainers is a list of container names that should be
	// omitted from the Docker Containers dashboard section. Exact-match
	// only (MVP — glob/regex is a follow-up). Stats history is still
	// collected for hidden containers, and Top Processes container
	// attribution is NOT affected — this is a rendering preference for
	// the Docker section tile only. See issue #204.
	DockerHiddenContainers []string `json:"docker_hidden_containers,omitempty"`

	// BackupMonitor holds per-provider external-backup monitoring
	// configuration. Currently only Borg is supported; the shape is
	// namespaced so Restic / PBS / Duplicati can be added in future
	// slices without migrating users. PRD #278 / issue #279.
	//
	// Purely additive — no settings_version bump. Existing v3 blobs
	// decode with an empty struct; fresh installs get an empty Borg
	// array. Upgraders see the "Add Borg repo" button, nothing else,
	// until they explicitly add an entry.
	BackupMonitor BackupMonitorSettings `json:"backup_monitor"`
}

// BackupMonitorSettings groups external-backup-monitor configuration
// by provider. Namespaced so Restic / PBS / Duplicati can be added
// without migrating users' Borg config. Issue #279.
type BackupMonitorSettings struct {
	// Borg is the list of user-configured external Borg repos. Each
	// entry carries its own enable toggle, display label, repo path,
	// optional binary override, passphrase env var name, and SSH key
	// path. Zero-length array = no external monitoring (default).
	Borg []BorgExternalRepo `json:"borg"`

	// Duplicacy is the list of user-configured Duplicacy backup repos
	// (PRD #310 / issue #311). Each entry carries an enable toggle,
	// display label, kind (cli-repo | web-cache), filesystem path,
	// optional storage_id (for kind=web-cache), and stale-after
	// threshold in days. Zero-length array = no Duplicacy monitoring
	// (default; preserves pre-V1a behaviour exactly).
	//
	// Disk-read by design — no `duplicacy` binary is invoked, no
	// subprocess spawned, no network calls made. The runner reads the
	// on-disk JSON snapshot files that both Duplicacy CLI and the
	// saspus/duplicacy-web container write under their respective
	// layouts. See collector.DuplicacyRunner.
	//
	// Additive only — no settings_version bump. Existing v3 blobs
	// decode with an empty/nil Duplicacy slice. The omitempty tag
	// keeps the JSON output minimal for users who haven't configured
	// any entries yet.
	Duplicacy []DuplicacyEntry `json:"duplicacy,omitempty"`
}

// DuplicacyEntry is one user-configured Duplicacy repo entry. Kind
// selects which path-resolver the runner uses; both resolvers
// converge on the same JSON-snapshot parser. Issue #311.
type DuplicacyEntry struct {
	// Enabled toggles the entry off without deleting its config.
	// Disabled entries are skipped by the runner and produce no
	// dashboard row. (V1a: schema only; runner-level dispatch lives
	// in V1c.)
	Enabled bool `json:"enabled"`

	// Label is a user-supplied display name. Optional — the dashboard
	// widget falls back to the basename of Path when empty.
	Label string `json:"label,omitempty"`

	// Kind selects the layout of the on-disk repo state. Closed set:
	//   "cli-repo"  — vanilla CLI install. Path points at the repo
	//                 root, which contains a .duplicacy/ subdir with
	//                 a preferences file + cache/<storage>/snapshots/.
	//   "web-cache" — saspus/duplicacy-web container layout. Path
	//                 points at the cache root and StorageID names
	//                 the per-repo subdir under it.
	Kind string `json:"kind"`

	// Path is the container-visible filesystem path to either the
	// repo root (kind=cli-repo) or the web cache root (kind=web-cache).
	// Required when Enabled.
	Path string `json:"path"`

	// StorageID is the per-repo subdir under Path when Kind=web-cache.
	// Required for web-cache; ignored for cli-repo (resolved from the
	// repo's preferences file). Empty for cli-repo.
	StorageID string `json:"storage_id,omitempty"`

	// StaleAfter is the age threshold in days. A repo whose latest
	// snapshot is older than StaleAfter days reports the "stale"
	// reason. Zero (the empty form value) means "use default" — the
	// runner substitutes 30 days at read time so users can leave the
	// field blank without persisting a magic number.
	StaleAfter int `json:"stale_after,omitempty"`
}

// BorgExternalRepo is one explicit external-Borg repo entry.
// Mirrors collector.BorgExternalRepo in shape; lives in the api
// package with JSON tags for client round-trip. Validated on PUT
// /api/v1/settings; forwarded to the collector layer at collect
// time. Issue #279.
type BorgExternalRepo struct {
	// Enabled toggles the repo off without deleting its config.
	Enabled bool `json:"enabled"`
	// Label is a user-supplied display name. Optional — falls back
	// to repo basename in the dashboard widget.
	Label string `json:"label,omitempty"`
	// RepoPath is the container-visible repo path or ssh:// URL.
	// Required when Enabled is true.
	RepoPath string `json:"repo_path"`
	// BinaryPath overrides the default $PATH "borg" lookup (which
	// resolves to the Alpine-bundled /usr/bin/borg). Empty = use
	// default. Must pass stat() when non-empty.
	BinaryPath string `json:"binary_path,omitempty"`
	// PassphraseEnv names the env var NAS Doctor reads for the
	// repo's passphrase. Empty = "BORG_PASSPHRASE". Must match
	// ^[A-Z_][A-Z0-9_]*$ when non-empty.
	PassphraseEnv string `json:"passphrase_env,omitempty"`
	// SSHKeyPath is the container-visible path to an SSH private
	// key file for ssh:// repos. Must pass stat() when non-empty.
	SSHKeyPath string `json:"ssh_key_path,omitempty"`
}

// AdvancedScansSettings groups per-subsystem scan cadence policy.
// Added in schema v3 (PRD #239 / slice 2a issue #259). Each sub-
// struct carries at least an IntervalSec field; SMART carries the
// slice-1 WakeDrives and MaxAgeDays knobs that it inherited from the
// retired top-level Settings.SMART.
type AdvancedScansSettings struct {
	SMART      AdvancedScansSMART     `json:"smart"`
	Docker     AdvancedScansSubsystem `json:"docker"`
	Proxmox    AdvancedScansSubsystem `json:"proxmox"`
	Kubernetes AdvancedScansSubsystem `json:"kubernetes"`
	ZFS        AdvancedScansSubsystem `json:"zfs"`
	GPU        AdvancedScansSubsystem `json:"gpu"`
}

// AdvancedScansSubsystem is the minimal shape shared by the five
// non-SMART configurable subsystems. IntervalSec is validated via
// validScanIntervalSec(); see handleUpdateSettings.
type AdvancedScansSubsystem struct {
	// IntervalSec overrides the global scan_interval for this
	// subsystem. 0 means "use global" (default, unchanged behaviour).
	// Positive values must be in [30, 2678400] seconds (30s – 31d).
	// Slice 2a only persists the value; slice 2b activates it.
	IntervalSec int `json:"interval_sec"`
}

// AdvancedScansSMART extends AdvancedScansSubsystem with slice-1's
// two scan-policy knobs. See SMARTSettings comments on pre-v3
// Settings.SMART for history.
type AdvancedScansSMART struct {
	// IntervalSec — see AdvancedScansSubsystem.IntervalSec.
	IntervalSec int `json:"interval_sec"`

	// WakeDrives, when true, opts back into pre-v0.9.5 behaviour of
	// reading SMART from spun-down drives each scan cycle (waking
	// them). Default (false) is standby-aware: smartctl runs with
	// `-n standby` and skips sleeping drives. See issue #198.
	WakeDrives bool `json:"wake_drives"`

	// MaxAgeDays bounds how long a drive may remain unread by SMART
	// before the scheduler forces one wake-up to refresh SMART data.
	// Default 7. Valid range 0-30. A value of 0 disables the
	// safety-net entirely (preserves exact v0.9.5 behaviour).
	// Scheduler-side wiring lives in #238.
	MaxAgeDays int `json:"max_age_days"`
}

// SMARTMaxAgeDaysMax is the upper bound on AdvancedScans.SMART.MaxAgeDays.
// A value of 0 disables the safety-net; values 1-30 are valid.
// Enforced in handleUpdateSettings and in the UI input element.
const SMARTMaxAgeDaysMax = 30

// ScanIntervalSecMin is the minimum positive value accepted for any
// AdvancedScans.*.IntervalSec field. Below this, the scheduler's tick
// rate would be pathologically fast; 30 seconds gives some headroom
// above the 5-second service-check cadence. 0 is always valid
// (= "use global"). PRD #239 user story 13.
const ScanIntervalSecMin = 30

// ScanIntervalSecMax is the 31-day ceiling on any
// AdvancedScans.*.IntervalSec field. Users who want "effectively
// disabled" cadence on a subsystem can dial it to this ceiling; a
// future slice 3 may introduce explicit disable semantics.
// PRD #239 user story 13.
const ScanIntervalSecMax = 2678400 // 31 days

// validScanIntervalSec returns true when v is 0 ("use global") or
// within [ScanIntervalSecMin, ScanIntervalSecMax]. Canonical for
// both server-side validation and any future client-parity check.
func validScanIntervalSec(v int) bool {
	if v == 0 {
		return true
	}
	return v >= ScanIntervalSecMin && v <= ScanIntervalSecMax
}

const currentSettingsVersion = 3

// DashboardSections controls which sections appear on the dashboard.
// All default to true (visible). Users can hide sections they don't use.
type DashboardSections struct {
	Findings         bool `json:"findings"`
	DiskSpace        bool `json:"disk_space"`
	SMART            bool `json:"smart"`
	Docker           bool `json:"docker"`
	ZFS              bool `json:"zfs"`
	UPS              bool `json:"ups"`
	Parity           bool `json:"parity"`
	Network          bool `json:"network"`
	Tunnels          bool `json:"tunnels"`
	Proxmox          bool `json:"proxmox"`
	Kubernetes       bool `json:"kubernetes"`
	GPU              bool `json:"gpu"`
	ContainerMetrics bool `json:"container_metrics"`
	MergedContainers bool `json:"merged_containers"` // Combine Docker list + container metrics into one section
	MergedDrives     bool `json:"merged_drives"`     // Combine SMART + storage into one card per drive
	Backup           bool `json:"backup"`
	// SpeedTest is serialised as "speedtest" because that is the key the
	// settings page sends and the dashboard reads. It used to be tagged
	// "speed_test", so the toggle was silently dropped on save and the
	// section could not be hidden. Old blobs carry a meaningless
	// "speed_test": false, which is now ignored — the default (shown)
	// applies until the user actually switches it off.
	SpeedTest   bool `json:"speedtest"`
	Processes   bool `json:"processes"`
	DashColumns int  `json:"dash_columns"` // Dashboard column count: 0=auto (default 3), 1, 2, 3, 4
}

// BackupSettings controls automatic backup of the application database.
type BackupSettings struct {
	Enabled    bool   `json:"enabled"`
	Path       string `json:"path"`                  // Custom backup directory (empty = default: <data_dir>/backups)
	KeepCount  int    `json:"keep_count"`            // Number of backups to retain (0 = default 4)
	IntervalH  int    `json:"interval_hours"`        // Hours between backups (0 = default 168 = weekly)
	LastBackup string `json:"last_backup,omitempty"` // ISO timestamp of last successful backup
}

// RetentionSettings controls data lifecycle / auto-pruning.
type RetentionSettings struct {
	SnapshotDays  int `json:"snapshot_days"`   // Keep snapshots for N days (0 = default 90)
	MaxDBSizeMB   int `json:"max_db_size_mb"`  // Hard cap on DB file size in MB (0 = default 500)
	NotifyLogDays int `json:"notify_log_days"` // Keep notification log entries for N days (0 = default 30)
}

// SettingsNotifications holds the webhook list and notification rules.
type SettingsNotifications struct {
	Webhooks           []internal.WebhookConfig      `json:"webhooks"`
	Rules              []internal.NotificationRule   `json:"rules,omitempty"`
	Policies           []scheduler.AlertPolicy       `json:"policies,omitempty"` // legacy — kept for migration
	QuietHours         scheduler.QuietHours          `json:"quiet_hours,omitempty"`
	MaintenanceWindows []scheduler.MaintenanceWindow `json:"maintenance_windows,omitempty"`
	DefaultCooldownSec int                           `json:"default_cooldown_sec,omitempty"`
}

// SettingsServiceChecks holds configured service checks.
type SettingsServiceChecks struct {
	Checks []internal.ServiceCheckConfig `json:"checks"`
}

// SettingsProxmox holds the Proxmox VE API connection settings.
type SettingsProxmox struct {
	Enabled  bool   `json:"enabled"`
	URL      string `json:"url"`       // e.g. https://192.168.1.10:8006
	TokenID  string `json:"token_id"`  // e.g. root@pam!nas-doctor
	Secret   string `json:"secret"`    // API token UUID secret
	NodeName string `json:"node_name"` // optional: real PVE node name to filter (auto-detected)
	Alias    string `json:"alias"`     // optional: friendly display name
}

// SettingsKubernetes holds the Kubernetes cluster connection settings.
type SettingsKubernetes struct {
	Enabled   bool   `json:"enabled"`
	URL       string `json:"url"`        // e.g. https://192.168.1.10:6443
	Token     string `json:"token"`      // bearer token
	Alias     string `json:"alias"`      // friendly display name
	InCluster bool   `json:"in_cluster"` // auto-detect from mounted service account
}

// SettingsLogForward holds the log-forwarding configuration within settings.
type SettingsLogForward struct {
	Enabled      bool                    `json:"enabled"`
	Destinations []LogForwardDestination `json:"destinations"`
}

// LogForwardDestination represents a single log-forwarding target.
type LogForwardDestination struct {
	Name    string            `json:"name"`
	Type    string            `json:"type"` // loki, http_json, syslog
	URL     string            `json:"url"`  // endpoint URL (Loki push, HTTP endpoint, syslog host:port)
	Enabled bool              `json:"enabled"`
	Headers map[string]string `json:"headers,omitempty"` // custom HTTP headers (auth tokens, etc.)
	Labels  map[string]string `json:"labels,omitempty"`  // Loki labels / metadata tags
	Format  string            `json:"format,omitempty"`  // full (default), findings_only, summary
}

const settingsConfigKey = "settings"

// parseSpeedTestInterval converts the wire-level value of
// Settings.SpeedTestInterval into a Duration for the scheduler. It
// returns (duration, true) on success and (0, false) when the input
// does not represent a concrete interval.
//
// Two distinct success cases:
//   - "disabled" → scheduler.SpeedTestIntervalDisabled (issue #180)
//   - any time.ParseDuration-compatible string, e.g. "4h", "30m"
//
// Keyword values used by the schedule path ("weekly", "monthly") are
// deliberately rejected here — they're consumed by SetSpeedTestSchedule,
// not SetSpeedTestInterval.
func parseSpeedTestInterval(v string) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if v == "disabled" {
		return scheduler.SpeedTestIntervalDisabled, true
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, false
	}
	return d, true
}

// defaultSettings returns the default settings used when none are persisted.
func defaultSettings() Settings {
	return Settings{
		SettingsVersion: currentSettingsVersion,
		ScanInterval:    "30m",
		// Speed test default cadence: once a day at 03:00 local time.
		// Previously defaulted to 4h, which meant ~10 GB/month of speed-test
		// bandwidth for a home NAS — unfriendly for metered connections and
		// overkill for threshold alerting (speed trends don't move hour-to-hour).
		// Daily@3am runs during a low-usage window. Users can tune or disable
		// entirely from Settings → Speed Test. See #210.
		SpeedTestInterval: "24h",
		SpeedTestSchedule: []string{"03:00"},
		Theme:             ThemeMidnight,
		Icon:              "icon3",
		Notifications: SettingsNotifications{
			Webhooks:           []internal.WebhookConfig{},
			Policies:           []scheduler.AlertPolicy{},
			MaintenanceWindows: []scheduler.MaintenanceWindow{},
			QuietHours: scheduler.QuietHours{
				Enabled:   false,
				Timezone:  "UTC",
				StartHHMM: "22:00",
				EndHHMM:   "07:00",
			},
			DefaultCooldownSec: 900,
		},
		// Fresh installs ship with one default "Internet Speed" service check
		// so the speed-test feature is discoverable from day one. Blank
		// contracted-speed thresholds mean the check acts as a heartbeat
		// (reports up whenever speedtest_history has fresh data) rather than
		// firing false alerts. Users tune thresholds in Settings → Service
		// Checks once they know their line's sustained speed. See #210.
		//
		// Note: the seed only applies when no settings have been persisted
		// yet (fresh install). Existing users who have ever saved settings
		// keep their current service-check list verbatim — the unmarshal in
		// getSettings() replaces this default with the persisted value.
		ServiceChecks: SettingsServiceChecks{
			Checks: []internal.ServiceCheckConfig{{
				Name:        "Internet Speed",
				Type:        "speed",
				Target:      "speedtest",
				Enabled:     true,
				IntervalSec: 60,
				MarginPct:   10,
			}},
		},
		LogPush: SettingsLogForward{
			Enabled:      false,
			Destinations: []LogForwardDestination{},
		},
		Retention: RetentionSettings{
			SnapshotDays:  90,
			MaxDBSizeMB:   500,
			NotifyLogDays: 30,
		},
		Backup: BackupSettings{
			Enabled:   true,
			KeepCount: 4,
			IntervalH: 168, // weekly
		},
		Sections: DashboardSections{
			Findings:         true,
			DiskSpace:        true,
			SMART:            true,
			Docker:           true,
			ZFS:              true,
			UPS:              true,
			Parity:           true,
			Network:          true,
			Tunnels:          true,
			GPU:              true,
			ContainerMetrics: false,
			MergedContainers: true,
			MergedDrives:     true,
			// Backup monitoring is a niche, opt-in surface — the feature is
			// auto-detect-only (no config UI) and almost every NAS Doctor
			// install has no provider CLI reachable from the container, so
			// the section renders empty or just shows the "no provider
			// detected" hint card. Default it off; the toggle in Settings →
			// Dashboard Sections lets users opt in.
			Backup:    false,
			SpeedTest: true,
			Processes: true,
			// DashColumns: 3 is the explicit default for fresh installs
			// (issue #208). 0 (unset) also maps to 3 via the renderer's
			// || 3 fallback, so existing users who never touched this
			// setting also see 3 columns after upgrading. Explicit 1/2/3/4
			// users are unaffected.
			DashColumns: 3,
		},
		ChartRangeHours: 1,
		// A new install that sets an API key is fully protected by it.
		// Installs that already had a key keep the old, narrower rules
		// until they opt in; see migrateSettings.
		Access: AccessSettings{RequireSignIn: true, SessionDays: DefaultSessionDays},
		AdvancedScans: AdvancedScansSettings{
			SMART: AdvancedScansSMART{
				WakeDrives:  false,
				MaxAgeDays:  7,
				IntervalSec: 0, // use global
			},
			// All five non-SMART configurable subsystems default to
			// "use global" (IntervalSec=0). Preserves exact pre-v3
			// behaviour for fresh installs. PRD #239 user story 10.
			Docker:     AdvancedScansSubsystem{IntervalSec: 0},
			Proxmox:    AdvancedScansSubsystem{IntervalSec: 0},
			Kubernetes: AdvancedScansSubsystem{IntervalSec: 0},
			ZFS:        AdvancedScansSubsystem{IntervalSec: 0},
			GPU:        AdvancedScansSubsystem{IntervalSec: 0},
		},
	}
}

// ---------- Route registration ----------

// RegisterExtendedRoutes registers additional API and page routes on the given router.
func (s *Server) RegisterExtendedRoutes(r chi.Router) {
	// API endpoints (registered directly, not as a sub-Route)
	r.Get("/api/v1/settings", s.handleGetSettings)
	r.Put("/api/v1/settings", s.handleUpdateSettings)
	r.Post("/api/v1/settings/test-webhook", s.handleTestWebhook)
	r.Put("/api/v1/settings/chart-range", s.handleSetChartRange)
	r.Put("/api/v1/settings/section-heights", s.handleSetSectionHeights)
	r.Put("/api/v1/settings/section-order", s.handleSetSectionOrder)
	r.Get("/api/v1/disks", s.handleListDisks)
	r.Get("/api/v1/disks/{serial}", s.handleGetDisk)
	r.Get("/api/v1/history/system", s.handleSystemHistory)
	r.Get("/api/v1/history/gpu", s.handleGPUHistory)
	r.Get("/api/v1/history/containers", s.handleContainerHistory)
	r.Get("/api/v1/history/speedtest", s.handleSpeedTestHistory)
	r.Get("/api/v1/history/processes", s.handleProcessHistory)
	r.Get("/api/v1/notifications/log", s.handleNotificationLog)
	r.Get("/api/v1/service-checks", s.handleServiceChecks)
	r.Get("/api/v1/service-checks/history", s.handleServiceCheckHistory)
	r.Post("/api/v1/service-checks/run", s.handleRunServiceChecks)
	r.Delete("/api/v1/service-checks/{key}", s.handleDeleteServiceCheck)
	r.Get("/api/v1/incidents/timeline", s.handleIncidentTimeline)
	r.Get("/api/v1/incidents/correlation", s.handleIncidentCorrelation)
	r.Get("/api/v1/smart/trends", s.handleSMARTTrends)
	r.Get("/api/v1/alerts", s.handleListAlerts)
	r.Get("/api/v1/alerts/{id}", s.handleGetAlert)
	r.Get("/api/v1/alerts/{id}/events", s.handleGetAlertEvents)
	r.Post("/api/v1/alerts/{id}/ack", s.handleAckAlert)
	r.Post("/api/v1/alerts/{id}/unack", s.handleUnackAlert)
	r.Post("/api/v1/alerts/{id}/snooze", s.handleSnoozeAlert)
	r.Post("/api/v1/alerts/{id}/unsnooze", s.handleUnsnoozeAlert)
	r.Get("/api/v1/fleet", s.handleFleetStatus)
	r.Get("/api/v1/fleet/servers", s.handleFleetServers)
	r.Put("/api/v1/fleet/servers", s.handleFleetUpdateServers)
	r.Post("/api/v1/findings/dismiss", s.handleDismissFinding)
	r.Post("/api/v1/findings/restore", s.handleRestoreFinding)

	// External backup monitor test button — issue #279.
	r.Post("/api/v1/backup-monitor/borg/test", s.handleTestBorgMonitor)
	// External Duplicacy backup monitor test button — issue #313.
	// Mirrors the Borg test endpoint shape; the runner is disk-read
	// (no subprocess) so the wiring is simpler. API-key middleware
	// is applied explicitly (acceptance criterion 5). The whole router
	// now sits behind the same middleware (see Router in api.go), so
	// this wrapper is belt and braces.
	r.With(s.apiKeyMiddleware).Post("/api/v1/backup-monitor/duplicacy/test", s.handleTestDuplicacyMonitor)

	// Fleet dashboard page
	r.Get("/fleet", s.handleFleetPage)

	// Alerts page
	r.Get("/alerts", s.handleAlertsPage)

	// Fleet test
	r.Post("/api/v1/fleet/test", s.handleTestFleetServer)

	// Kubernetes test
	r.Post("/api/v1/kubernetes/test", s.handleTestKubernetes)

	// Proxmox test
	r.Post("/api/v1/proxmox/test", s.handleTestProxmox)

	// Service Checks page
	r.Get("/service-checks", s.handleServiceChecksPage)

	// Parity page
	r.Get("/parity", s.handleParityPage)

	// Stats page
	r.Get("/stats", s.handleStatsPage)
	r.Post("/api/v1/backup", s.handleCreateBackup)
	r.Get("/api/v1/backup", s.handleListBackups)
	r.Get("/api/v1/db/stats", s.handleDBStats)
	r.Get("/api/v1/sparklines", s.handleSparklines)

	// Replacement planner
	r.Get("/api/v1/replacement-plan", s.handleReplacementPlan)
	r.Get("/replacement-planner", s.handleReplacementPlannerPage)

	// Capacity forecast
	r.Get("/api/v1/capacity-forecast", s.handleCapacityForecast)
	r.Get("/api/v1/disk-usage-history", s.handleDiskUsageHistory)

	// Drive maintenance log endpoints (issue #130)
	s.registerDriveEventRoutes(r)

	// Pages
	r.Get("/settings", s.handleSettingsPage)
	r.Get("/disk/{serial}", s.handleDiskPage)
}

// ---------- Settings handlers ----------

// handleGetSettings returns the current settings: the stored blob with
// defaults filled in for anything it does not mention, and a placeholder
// where a secret is stored (secrets.go).
// GET /api/v1/settings
func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.loadSettings()
	if err != nil {
		// Do not answer with defaults here. The settings page saves what
		// it loaded, so serving defaults on a failed read would lead it
		// to overwrite the real configuration.
		s.logger.Error("failed to read settings", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "settings unavailable: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.settingsForClient(settings, provenVia(r, settings) != ""))
}

// settingsForResponse normalises a settings value for JSON output: slices
// are never null and legacy-invalid service checks carry their warning.
func settingsForResponse(settings Settings) Settings {
	if settings.Notifications.Webhooks == nil {
		settings.Notifications.Webhooks = []internal.WebhookConfig{}
	}
	if settings.Notifications.Policies == nil {
		settings.Notifications.Policies = []scheduler.AlertPolicy{}
	}
	if settings.Notifications.MaintenanceWindows == nil {
		settings.Notifications.MaintenanceWindows = []scheduler.MaintenanceWindow{}
	}
	if settings.Notifications.QuietHours.Timezone == "" {
		settings.Notifications.QuietHours.Timezone = "UTC"
	}
	if settings.Notifications.QuietHours.StartHHMM == "" {
		settings.Notifications.QuietHours.StartHHMM = "22:00"
	}
	if settings.Notifications.QuietHours.EndHHMM == "" {
		settings.Notifications.QuietHours.EndHHMM = "07:00"
	}
	if settings.Notifications.DefaultCooldownSec <= 0 {
		settings.Notifications.DefaultCooldownSec = 900
	}
	if settings.ServiceChecks.Checks == nil {
		settings.ServiceChecks.Checks = []internal.ServiceCheckConfig{}
	}
	// Issue #169 — soft-disable service checks that were valid under
	// older schemas but fail current validation, so upgraders aren't
	// soft-bricked on Save. Does not rewrite the stored config.
	settings.ServiceChecks.Checks = applyLegacyCheckMigration(settings.ServiceChecks.Checks)
	if settings.LogPush.Destinations == nil {
		settings.LogPush.Destinations = []LogForwardDestination{}
	}
	// Retention defaults for blobs that predate these fields.
	if settings.Retention.SnapshotDays == 0 {
		settings.Retention.SnapshotDays = 90
	}
	if settings.Retention.MaxDBSizeMB == 0 {
		settings.Retention.MaxDBSizeMB = 500
	}
	if settings.Retention.NotifyLogDays == 0 {
		settings.Retention.NotifyLogDays = 30
	}
	// Section visibility needs no fix-up here. A blob without a "sections"
	// object keeps the defaults it was decoded on top of; one that has it
	// is taken at its word. This used to reset every section to visible
	// whenever six core sections happened to be hidden.
	return settings
}

// normalizeServiceCheckConfig validates and applies default values to a
// single ServiceCheckConfig in place. It returns a non-nil error when the
// config is invalid; otherwise it is behaviour-preserving with respect to
// the historical validation loop in handleUpdateSettings.
//
// Callers that handle multiple checks must still enforce slice-level
// invariants (e.g. duplicate-name detection) themselves.
func normalizeServiceCheckConfig(check *internal.ServiceCheckConfig) error {
	check.Name = strings.TrimSpace(check.Name)
	check.Type = strings.ToLower(strings.TrimSpace(check.Type))
	check.Target = strings.TrimSpace(check.Target)
	if check.Name == "" {
		return fmt.Errorf("service_checks.checks name is required")
	}
	if check.Target == "" {
		return fmt.Errorf("service_checks.checks target is required")
	}
	// Ping, traceroute and DNS targets are passed to command-line tools.
	// A value starting with '-' would be read as an option.
	if strings.HasPrefix(check.Target, "-") || strings.HasPrefix(strings.TrimSpace(check.DNSServer), "-") {
		return fmt.Errorf("service_checks.checks target must not start with '-'")
	}
	switch check.Type {
	case internal.ServiceCheckHTTP, internal.ServiceCheckTCP, internal.ServiceCheckDNS, internal.ServiceCheckSMB, internal.ServiceCheckNFS, internal.ServiceCheckPing, internal.ServiceCheckSpeed, internal.ServiceCheckTraceroute:
		// valid
	default:
		return fmt.Errorf("invalid service check type: %s", check.Type)
	}
	if check.IntervalSec <= 0 {
		check.IntervalSec = 300 // default 5 minutes
	}
	if check.IntervalSec < 30 {
		check.IntervalSec = 30 // minimum 30 seconds
	}
	if check.TimeoutSec <= 0 {
		check.TimeoutSec = 5
	}
	if check.TimeoutSec > 30 {
		check.TimeoutSec = 30
	}
	if check.Port < 0 || check.Port > 65535 {
		return fmt.Errorf("service check port must be between 0 and 65535")
	}
	if check.FailureThreshold <= 0 {
		check.FailureThreshold = 1
	}
	if check.FailureSeverity == "" {
		check.FailureSeverity = internal.SeverityWarning
	}
	switch check.FailureSeverity {
	case internal.SeverityInfo, internal.SeverityWarning, internal.SeverityCritical:
		// valid
	default:
		return fmt.Errorf("invalid service check failure_severity")
	}
	if check.Type == internal.ServiceCheckHTTP {
		if check.ExpectedMin <= 0 {
			check.ExpectedMin = 200
		}
		if check.ExpectedMax <= 0 {
			check.ExpectedMax = 399
		}
		if check.ExpectedMax < check.ExpectedMin {
			check.ExpectedMax = check.ExpectedMin
		}
	}
	// DNS-specific validation.
	check.DNSServer = strings.TrimSpace(check.DNSServer)
	if check.Type == internal.ServiceCheckDNS {
		// Bug #159: Go's resolver short-circuits when the target is a
		// literal IP — LookupHost returns immediately without sending a
		// packet. That makes "DNS check for 1.1.1.1" a silent no-op that
		// always reports up in 0ms. Reject with an actionable error.
		if net.ParseIP(check.Target) != nil {
			return fmt.Errorf("DNS checks need a hostname like google.com; to test IP reachability use a Ping or TCP check")
		}
		if check.DNSServer != "" {
			if err := validateDNSServer(check.DNSServer); err != nil {
				return fmt.Errorf("invalid dns_server: %v", err)
			}
		}
	} else if check.DNSServer != "" {
		// dns_server is only meaningful for DNS-type checks. Rather than
		// silently dropping it, reject explicitly so a miscategorised
		// check isn't saved with stale config.
		return fmt.Errorf("dns_server is only valid for DNS-type checks")
	}
	return nil
}

// normalizeLegacyDisabledServiceCheckConfig applies the subset of
// normalization that is safe for a check that has been flagged by the
// load-time migration (Warning set, Enabled=false). It skips the
// strict target validation that the current schema enforces so the
// check can round-trip through save without blocking unrelated edits.
//
// Issue #169: pre-v0.9.3 DNS checks with IP targets are the only
// currently-known legacy shape that needs grandfathering; the branch
// is intentionally narrow so a latent bug here cannot whitewash
// freshly-authored bad config.
func normalizeLegacyDisabledServiceCheckConfig(check *internal.ServiceCheckConfig) error {
	check.Name = strings.TrimSpace(check.Name)
	check.Type = strings.ToLower(strings.TrimSpace(check.Type))
	check.Target = strings.TrimSpace(check.Target)
	check.DNSServer = strings.TrimSpace(check.DNSServer)
	if check.Name == "" {
		return fmt.Errorf("name is required")
	}
	// A disabled check must stay disabled — if a user wants to re-enable
	// it, they also need to fix the Target (which strips the Warning).
	check.Enabled = false
	// Apply lenient defaults so the struct is internally consistent.
	if check.IntervalSec <= 0 {
		check.IntervalSec = 300
	}
	if check.IntervalSec < 30 {
		check.IntervalSec = 30
	}
	if check.TimeoutSec <= 0 {
		check.TimeoutSec = 5
	}
	if check.TimeoutSec > 30 {
		check.TimeoutSec = 30
	}
	if check.FailureThreshold <= 0 {
		check.FailureThreshold = 1
	}
	if check.FailureSeverity == "" {
		check.FailureSeverity = internal.SeverityWarning
	}
	return nil
}

// applyLegacyCheckMigration scans loaded service checks for configs
// that are valid under older schemas but fail the current validator,
// and flips them to Enabled=false with a user-visible Warning. This is
// a read-time transform only; the stored config is NOT rewritten —
// the user must acknowledge and resave.
//
// Issue #169: the known case is DNS-type checks whose target is a
// literal IP — a silent no-op under v0.9.0-v0.9.2, now rejected at
// save time by #159. Without this migration an upgrader's entire
// settings payload bounces with a misleading error.
func applyLegacyCheckMigration(checks []internal.ServiceCheckConfig) []internal.ServiceCheckConfig {
	out := make([]internal.ServiceCheckConfig, len(checks))
	copy(out, checks)
	for i := range out {
		c := &out[i]
		if !isLegacyDisableTarget(c) {
			continue
		}
		c.Enabled = false
		if strings.TrimSpace(c.Warning) == "" {
			c.Warning = legacyDNSIPWarning
		}
	}
	return out
}

// isLegacyDisableTarget reports whether a stored check is a shape that
// the load-time migration should flag. Keep narrow: only patterns we
// have explicitly triaged.
func isLegacyDisableTarget(c *internal.ServiceCheckConfig) bool {
	if strings.ToLower(strings.TrimSpace(c.Type)) == internal.ServiceCheckDNS {
		if net.ParseIP(strings.TrimSpace(c.Target)) != nil {
			return true
		}
	}
	return false
}

// legacyDNSIPWarning is the user-facing message surfaced for auto-
// disabled DNS-IP checks (issue #169).
const legacyDNSIPWarning = "This DNS check has an IP target (invalid since v0.9.3) and has been auto-disabled. Change the target to a hostname like google.com, or delete it. To test IP reachability use a Ping or TCP check."

// validateDNSServer checks that a user-supplied DNS resolver address is a
// valid host (or host:port). Port, when present, must be 1-65535.
func validateDNSServer(server string) error {
	host, port, err := net.SplitHostPort(server)
	if err != nil {
		// No port component — treat the whole string as the host.
		host = server
		port = ""
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return fmt.Errorf("empty host")
	}
	// Host must be either an IP or a non-empty hostname. We do not require
	// it to resolve at save time — the user may be provisioning ahead of DNS.
	if net.ParseIP(host) == nil {
		// Basic hostname sanity: no spaces, no leading dots.
		if strings.ContainsAny(host, " \t") || strings.HasPrefix(host, ".") {
			return fmt.Errorf("invalid hostname %q", host)
		}
	}
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("port must be between 1 and 65535")
		}
	}
	return nil
}

// handleUpdateSettings validates and persists the settings JSON.
// PUT /api/v1/settings
func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)) // 1 MB max
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read request body"})
		return
	}
	defer r.Body.Close()

	// Read-modify-write under settingsMu: the request is merged onto the
	// stored settings, so a field the client does not send keeps its
	// value, and no concurrent writer can slip in between the read and
	// the write. See settings_store.go.
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	current, _, err := s.readSettings()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "settings unavailable: " + err.Error()})
		return
	}
	// The request is merged onto what the client was shown, placeholders
	// and all, and the secrets are put back afterwards. A secret that the
	// request leaves out is then checked the same way as one it sends
	// back: it stays with the address it was saved for (secrets.go).
	vault := s.vaultFor(current)
	settings, err := mergeSettingsPatch(vault.hideSecrets(current), body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Whether this request shows that it holds the key: by presenting it,
	// through a session, or by carrying it in the settings it saves.
	knowsKey := provenVia(r, current) != "" || (settings.APIKey != "" && !isPlaceholder(settings.APIKey))
	if err := eachSecret(&settings, vault.restore); err != nil {
		writeSecretError(w, err)
		return
	}

	// settings_version is server-authoritative. The client must never be
	// able to downgrade or omit it (issue #268: a frontend that omitted
	// it persisted version=0, which re-ran the v1→v2 migration and
	// clobbered smart.max_age_days=0 back to 7).
	if current.SettingsVersion > settings.SettingsVersion {
		settings.SettingsVersion = current.SettingsVersion
	}
	if settings.SettingsVersion < currentSettingsVersion {
		settings.SettingsVersion = currentSettingsVersion
	}

	// Basic validation
	if settings.ScanInterval == "" {
		settings.ScanInterval = s.defaultSettings().ScanInterval
	}
	scanInterval, err := time.ParseDuration(settings.ScanInterval)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid scan_interval: " + err.Error()})
		return
	}
	// A floor on the global interval, matching the per-subsystem one. The
	// settings page auto-saves, and without this a half-typed custom
	// interval of one second was persisted and run.
	//
	// The floor is only enforced when the interval changes. An install
	// that already runs a shorter interval keeps it, and can still save
	// its other settings.
	if scanInterval < ScanIntervalMin && settings.ScanInterval != current.ScanInterval {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("scan_interval %s is too short (minimum %s)", settings.ScanInterval, FormatScanInterval(ScanIntervalMin)),
		})
		return
	}
	if settings.Theme == "" {
		settings.Theme = DefaultTheme
	}
	switch settings.Theme {
	case ThemeMidnight, ThemeClean:
		// valid
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid theme: " + settings.Theme})
		return
	}
	if settings.Notifications.Webhooks == nil {
		settings.Notifications.Webhooks = []internal.WebhookConfig{}
	}
	if settings.Notifications.Policies == nil {
		settings.Notifications.Policies = []scheduler.AlertPolicy{}
	}
	if settings.Notifications.MaintenanceWindows == nil {
		settings.Notifications.MaintenanceWindows = []scheduler.MaintenanceWindow{}
	}
	if settings.Notifications.DefaultCooldownSec <= 0 {
		settings.Notifications.DefaultCooldownSec = 900
	}
	if settings.Notifications.QuietHours.Timezone == "" {
		settings.Notifications.QuietHours.Timezone = "UTC"
	}
	if settings.Notifications.QuietHours.StartHHMM == "" {
		settings.Notifications.QuietHours.StartHHMM = "22:00"
	}
	if settings.Notifications.QuietHours.EndHHMM == "" {
		settings.Notifications.QuietHours.EndHHMM = "07:00"
	}
	if settings.Notifications.QuietHours.Enabled {
		if _, err := time.Parse("15:04", settings.Notifications.QuietHours.StartHHMM); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid quiet_hours.start_hhmm (expected HH:MM)"})
			return
		}
		if _, err := time.Parse("15:04", settings.Notifications.QuietHours.EndHHMM); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid quiet_hours.end_hhmm (expected HH:MM)"})
			return
		}
		if _, err := time.LoadLocation(settings.Notifications.QuietHours.Timezone); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid quiet_hours.timezone"})
			return
		}
	}
	knownWebhooks := make(map[string]struct{}, len(settings.Notifications.Webhooks))
	for _, wh := range settings.Notifications.Webhooks {
		knownWebhooks[strings.ToLower(strings.TrimSpace(wh.Name))] = struct{}{}
	}
	for i := range settings.Notifications.Policies {
		p := &settings.Notifications.Policies[i]
		if p.MinSeverity == "" {
			p.MinSeverity = internal.SeverityWarning
		}
		if p.CooldownSec < 0 {
			p.CooldownSec = 0
		}
		if p.Name == "" {
			p.Name = fmt.Sprintf("policy-%d", i+1)
		}
		if p.WebhookName == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "notifications.policies webhook_name is required"})
			return
		}
		if _, ok := knownWebhooks[strings.ToLower(strings.TrimSpace(p.WebhookName))]; !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "notifications.policies references unknown webhook: " + p.WebhookName})
			return
		}
	}
	for _, mw := range settings.Notifications.MaintenanceWindows {
		if !mw.Enabled {
			continue
		}
		start, err1 := time.Parse(time.RFC3339, strings.TrimSpace(mw.StartISO))
		end, err2 := time.Parse(time.RFC3339, strings.TrimSpace(mw.EndISO))
		if err1 != nil || err2 != nil || !end.After(start) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid maintenance window (start_iso/end_iso must be RFC3339 and end > start)"})
			return
		}
	}
	if settings.ServiceChecks.Checks == nil {
		settings.ServiceChecks.Checks = []internal.ServiceCheckConfig{}
	}
	serviceNames := make(map[string]struct{}, len(settings.ServiceChecks.Checks))
	// Accumulate per-check validation errors so users with multiple
	// legacy-invalid checks see all of them at once, and each error
	// names the offending check. Issue #169: pre-v0.9.3 DNS-IP checks
	// would fail save silently with a flat error that looked like it
	// referred to whatever check the user happened to be editing.
	var checkErrs []string
	for i := range settings.ServiceChecks.Checks {
		check := &settings.ServiceChecks.Checks[i]
		label := strings.TrimSpace(check.Name)
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		// Legacy grandfather: a check that was flagged invalid on load
		// (Warning set) AND is disabled cannot run, so its invalid
		// target is harmless. Exempt it from strict target validation
		// so upgraders can still save unrelated settings.
		if !check.Enabled && strings.TrimSpace(check.Warning) != "" {
			if err := normalizeLegacyDisabledServiceCheckConfig(check); err != nil {
				checkErrs = append(checkErrs, fmt.Sprintf("%q: %s", label, err.Error()))
			}
		} else if err := normalizeServiceCheckConfig(check); err != nil {
			checkErrs = append(checkErrs, fmt.Sprintf("%q: %s", label, err.Error()))
		}
		if _, exists := serviceNames[strings.ToLower(check.Name)]; exists {
			checkErrs = append(checkErrs, fmt.Sprintf("%q: duplicate service check name", label))
			continue
		}
		serviceNames[strings.ToLower(check.Name)] = struct{}{}
	}
	if len(checkErrs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "service_checks: " + strings.Join(checkErrs, "; "),
		})
		return
	}
	if settings.LogPush.Destinations == nil {
		settings.LogPush.Destinations = []LogForwardDestination{}
	}
	// SMART scan policy validation (#237). Since schema v3 (#259) the
	// SMART knobs live under AdvancedScans.SMART. UI clamps client-
	// side but a direct API caller could still submit out-of-range
	// values; reject rather than silently clamping. 0 is valid
	// (safety net disabled, PRD #236 user story 5); 1-30 is the
	// active range.
	if settings.AdvancedScans.SMART.MaxAgeDays < 0 || settings.AdvancedScans.SMART.MaxAgeDays > SMARTMaxAgeDaysMax {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("advanced_scans.smart.max_age_days must be between 0 and %d (0 disables the safety net)", SMARTMaxAgeDaysMax),
		})
		return
	}

	// Per-subsystem IntervalSec validation (#259, PRD #239 user story
	// 13). Valid set: {0} ∪ [ScanIntervalSecMin, ScanIntervalSecMax].
	// Check all six subsystems; return the first offender with a
	// message that names both the field path and the valid range.
	intervalChecks := []struct {
		name  string
		value int
	}{
		{"advanced_scans.smart.interval_sec", settings.AdvancedScans.SMART.IntervalSec},
		{"advanced_scans.docker.interval_sec", settings.AdvancedScans.Docker.IntervalSec},
		{"advanced_scans.proxmox.interval_sec", settings.AdvancedScans.Proxmox.IntervalSec},
		{"advanced_scans.kubernetes.interval_sec", settings.AdvancedScans.Kubernetes.IntervalSec},
		{"advanced_scans.zfs.interval_sec", settings.AdvancedScans.ZFS.IntervalSec},
		{"advanced_scans.gpu.interval_sec", settings.AdvancedScans.GPU.IntervalSec},
	}
	for _, ic := range intervalChecks {
		if !validScanIntervalSec(ic.value) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("%s=%d is out of range (must be 0 for 'use global', or in [%d, %d] seconds)",
					ic.name, ic.value, ScanIntervalSecMin, ScanIntervalSecMax),
			})
			return
		}
	}

	// BackupMonitor.Borg validation (#279). The slice is purely
	// additive to the settings blob; a missing key decodes to the
	// zero-value struct, so upgraders and fresh installs share the
	// same "no external repos configured" state. Enabled entries
	// must carry a RepoPath; optional fields (BinaryPath,
	// PassphraseEnv, SSHKeyPath) must pass cheap syntactic checks
	// when non-empty. Server-side filesystem stat() is deliberate
	// — catches obvious typos / mis-mounts at Save time rather than
	// the next scan tick.
	if err := validateBackupMonitorBorgChange(settings.BackupMonitor.Borg, current.BackupMonitor.Borg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if !settings.Access.TrustLocalNetwork {
		settings.Access.LocalHosts = nil // the list only serves that option
	}
	localHosts, err := normalizeLocalHosts(settings.Access.LocalHosts)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	settings.Access.LocalHosts = localHosts
	if settings.Access.SessionDays < 0 || settings.Access.SessionDays > MaxSessionDays {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("access.session_days must be between 0 and %d (0 keeps browsers signed in until they sign out)", MaxSessionDays),
		})
		return
	}

	// Retention defaults and bounds. Zero means "not set" and takes the
	// default; a value below the floor is raised to the floor. (It used
	// to jump to the default, so asking for 5 days silently gave 90.)
	settings.Retention.SnapshotDays = clampRetention(settings.Retention.SnapshotDays, 7, 90)
	settings.Retention.MaxDBSizeMB = clampRetention(settings.Retention.MaxDBSizeMB, 50, 500)
	settings.Retention.NotifyLogDays = clampRetention(settings.Retention.NotifyLogDays, 1, 30)

	// Persist
	if err := s.persistSettingsLocked(settings); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save settings: " + err.Error()})
		return
	}

	// Keep the browser that made the change signed in, or its own save
	// would bounce it to the sign-in page: when it sets or replaces the
	// key, and when it turns sign-in on. Only a browser that knows the key,
	// though. Until sign-in is on anyone may turn it on, and that must not
	// earn them a session made from a key they have never seen.
	switch {
	case settings.accessMode() != accessSignIn:
		if current.accessMode() == accessSignIn {
			clearSessionCookie(w, r)
		}
	case knowsKey && (settings.APIKey != current.APIKey || current.accessMode() != accessSignIn):
		setSessionCookie(w, r, settings.APIKey, settings.sessionLifetime())
	}

	// Dynamically update the scheduler if changed. All scheduler/collector
	// wiring flows through ApplyRuntimeSettings (internal/api/runtime_settings.go)
	// so this save path and the startup path in cmd/nas-doctor stay in
	// lockstep — the drift between them is what caused speed-test settings,
	// notification rules and log forwarding to silently revert on restart
	// (issue #333). The three things ApplyRuntimeSettings intentionally
	// leaves to the caller (scan interval, notifier, service checks) are
	// applied here.
	if s.scheduler != nil {
		if d, err := time.ParseDuration(settings.ScanInterval); err == nil {
			s.scheduler.UpdateInterval(d)
		}

		// Rebuild the notifier from the (possibly changed) webhook list,
		// plus any webhooks configured through the environment.
		s.scheduler.UpdateNotifier(s.buildNotifier(MergeWebhooks(settings.Notifications.Webhooks, s.staticWebhooks)))

		// Re-parse the global interval here rather than reading it back from
		// the scheduler so the ScanDispatcher sees the value the user just
		// saved, avoiding a race with the UpdateInterval restart signal above.
		var dispatchGlobal time.Duration
		if d, err := time.ParseDuration(settings.ScanInterval); err == nil {
			dispatchGlobal = d
		}
		ApplyRuntimeSettings(s.scheduler, s.collector, settings, dispatchGlobal)

		s.scheduler.UpdateServiceChecks(settings.ServiceChecks.Checks)

		// Auto-enable the Kubernetes/Proxmox dashboard sections when the
		// integration is turned on. This mutates only the response copy
		// (the persist above already happened); it reaches disk on the next
		// save. Preserved from the pre-refactor behaviour.
		if settings.Kubernetes.Enabled && !settings.Sections.Kubernetes {
			settings.Sections.Kubernetes = true
		}
		if settings.Proxmox.Enabled && !settings.Sections.Proxmox {
			settings.Sections.Proxmox = true
		}
	}

	writeJSON(w, http.StatusOK, s.settingsForClient(settings, knowsKey))
}

// clampRetention returns def when v is unset (zero or negative), min when
// v is below the floor, and v otherwise.
func clampRetention(v, min, def int) int {
	switch {
	case v <= 0:
		return def
	case v < min:
		return min
	}
	return v
}

// handleSparklines returns condensed history data for dashboard sparklines.
// GET /api/v1/sparklines
func (s *Server) handleSparklines(w http.ResponseWriter, r *http.Request) {
	type sparklineResponse struct {
		System []storage.SystemHistoryPoint `json:"system"`
		Disks  []storage.DiskSparklines     `json:"disks"`
	}

	sysHistory, err := s.store.GetSystemSparkline(60)
	if err != nil {
		sysHistory = nil
	}
	diskHistory, err := s.store.GetAllDiskSparklines(60)
	if err != nil {
		diskHistory = nil
	}

	writeJSON(w, http.StatusOK, sparklineResponse{
		System: sysHistory,
		Disks:  diskHistory,
	})
}

// ---------- Fleet handlers ----------

// handleFleetStatus returns aggregated status of all remote servers.
func (s *Server) handleFleetStatus(w http.ResponseWriter, r *http.Request) {
	if s.fleet == nil {
		writeJSON(w, http.StatusOK, []internal.RemoteServerStatus{})
		return
	}
	// The status feed is what the fleet page renders; it has no use for
	// the credentials used to poll each peer. Returning the full server
	// record handed every peer's API key and auth headers to any reader.
	// The editable list is GET /api/v1/fleet/servers.
	statuses := s.fleet.GetStatuses()
	out := make([]internal.RemoteServerStatus, len(statuses))
	for i, st := range statuses {
		st.Server.APIKey = ""
		st.Server.Headers = nil
		out[i] = st
	}
	writeJSON(w, http.StatusOK, out)
}

// handleFleetServers returns the configured remote servers, with a
// placeholder for each key and header value (secrets.go).
func (s *Server) handleFleetServers(w http.ResponseWriter, r *http.Request) {
	if s.fleet == nil {
		writeJSON(w, http.StatusOK, []internal.RemoteServer{})
		return
	}
	writeJSON(w, http.StatusOK, s.fleetForClient(s.fleet.GetServers()))
}

// handleFleetUpdateServers replaces the list of remote servers.
func (s *Server) handleFleetUpdateServers(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read body"})
		return
	}
	var servers []internal.RemoteServer
	if err := json.Unmarshal(body, &servers); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	// Assign IDs to new servers
	for i := range servers {
		if servers[i].ID == "" {
			servers[i].ID = fmt.Sprintf("srv-%d", time.Now().UnixNano()+int64(i))
		}
	}

	// Persist in settings
	if _, err := s.updateSettings(func(st *Settings) error {
		vault := s.vaultFor(*st)
		for i := range servers {
			if err := eachServerSecret(&servers[i], vault.restore); err != nil {
				return err
			}
		}
		st.Fleet = servers
		return nil
	}); err != nil {
		if errors.As(err, new(errStoredSecret)) {
			writeSecretError(w, err)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save: " + err.Error()})
		return
	}

	// Update fleet manager
	if s.fleet != nil {
		s.fleet.SetServers(servers)
		go s.fleet.PollAll() // poll immediately
	}

	writeJSON(w, http.StatusOK, s.fleetForClient(servers))
}

// handleDismissFinding adds a finding title to the dismissed list.
func (s *Server) handleDismissFinding(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	var req struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(body, &req) != nil || req.Title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title required"})
		return
	}
	already := false
	if _, err := s.updateSettings(func(st *Settings) error {
		for _, d := range st.DismissedFindings {
			if d == req.Title {
				already = true
				return nil
			}
		}
		st.DismissedFindings = append(st.DismissedFindings, req.Title)
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save: " + err.Error()})
		return
	}
	if already {
		writeJSON(w, http.StatusOK, map[string]string{"status": "already dismissed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "dismissed"})
}

// handleRestoreFinding removes a finding title from the dismissed list.
func (s *Server) handleRestoreFinding(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	var req struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(body, &req) != nil || req.Title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title required"})
		return
	}
	if _, err := s.updateSettings(func(st *Settings) error {
		var updated []string
		for _, d := range st.DismissedFindings {
			if d != req.Title {
				updated = append(updated, d)
			}
		}
		st.DismissedFindings = updated
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored"})
}

// handleCreateBackup triggers an immediate backup.
// POST /api/v1/backup
func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	settings := s.getSettings()
	backupDir := settings.Backup.Path
	result, err := s.store.CreateBackup(backupDir, s.logger)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "backup failed: " + err.Error()})
		return
	}
	keepCount := settings.Backup.KeepCount
	if keepCount <= 0 {
		keepCount = 4
	}
	dir := backupDir
	if dir == "" {
		dir = filepath.Dir(result.Path)
	}
	storage.PruneBackups(dir, keepCount, s.logger)
	writeJSON(w, http.StatusOK, result)
}

// handleListBackups returns existing backups.
// GET /api/v1/backup
func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	settings := s.getSettings()
	backupDir := settings.Backup.Path
	if backupDir == "" {
		backupDir = filepath.Join(s.store.DataDir(), "backups")
	}
	backups, err := storage.ListBackups(backupDir)
	if err != nil {
		writeJSON(w, http.StatusOK, storage.BackupInfo{Backups: nil})
		return
	}
	writeJSON(w, http.StatusOK, storage.BackupInfo{Backups: backups})
}

// migrateSettings unmarshals a stored settings blob on top of the given
// defaults struct and applies any one-time migrations required to reach
// currentSettingsVersion. It does NOT persist — the caller owns that.
//
// Migration ladder:
//
//   - v0 → v1: sections.merged_drives defaults to true (historical)
//   - v1 → v2: lift legacy top-level wake_drives_for_smart into
//     SMART.WakeDrives; seed SMART.MaxAgeDays = 7 for upgraders
//     that never had the field (#236/#237). Note: in v2 this
//     target was Settings.SMART; since v3 it is
//     Settings.AdvancedScans.SMART. The shim target has moved —
//     the meaning is unchanged.
//   - v2 → v3: relocate Settings.SMART.{WakeDrives, MaxAgeDays}
//     into Settings.AdvancedScans.SMART.{WakeDrives, MaxAgeDays};
//     seed AdvancedScans.*.IntervalSec = 0 ("use global") for all
//     six configurable subsystems (PRD #239 user stories 10, 11).
//
// Shape-based gating (defence-in-depth against #268 regression class):
// each rung is guarded by BOTH the settings_version number AND a
// presence check against the raw JSON. A blob that is structurally
// already at v3 (has a top-level "advanced_scans" object) skips the
// v1 and v2 shims regardless of what settings_version says. This
// ensures a corrupted version=0 blob with intact v3 fields does not
// silently re-seed user-chosen zeros.
//
// The function is idempotent at every version: running it against an
// already-current blob preserves persisted values verbatim, including
// explicit zeros (PRD #236 / #268 regression class).
func migrateSettings(raw []byte, base Settings) Settings {
	// Note: json.Unmarshal onto base preserves default field values
	// when the incoming JSON omits them — critical for
	// AdvancedScans.SMART.MaxAgeDays since old blobs will not contain
	// the nested path at all.
	//
	// Slices are the exception. encoding/json decodes an array into the
	// existing slice's backing array and reuses its elements, so fields
	// the stored entry omits (omitempty zeros) would keep the value of
	// the default entry in the same position. The seeded "Internet Speed"
	// check is the one non-empty default list; drop it before decoding
	// whenever the blob carries its own list, or the user's first check
	// inherits the seed's interval and margin.
	if jsonHasPath(raw, "service_checks", "checks") {
		base.ServiceChecks.Checks = nil
	}
	_ = json.Unmarshal(raw, &base)

	// Shape sentinels. Decode the raw JSON once into a loose map to
	// check which top-level shape markers are present.
	var shape map[string]json.RawMessage
	_ = json.Unmarshal(raw, &shape)
	_, hasAdvancedScans := shape["advanced_scans"]
	_, hasFlatSMART := shape["smart"]

	// Access settings arrived together with the sign-in page. A blob
	// without them was written by a version in which the API key guarded
	// a few API routes and never the web UI. If that install has a key,
	// it keeps exactly those rules: its owner must not be met by a
	// sign-in page they never asked for, asking for a key they may not
	// have kept. Installs without a key have nothing to preserve and take
	// the defaults; they pass through Settings before a key exists.
	if _, hasAccess := shape["access"]; !hasAccess && base.APIKey != "" {
		base.Access.RequireSignIn = false
	}

	if base.SettingsVersion < 1 {
		base.Sections.MergedDrives = true
	}

	// v1 → v2 shim fires only if the blob does NOT already carry a
	// v2-or-later shape marker (flat "smart" object or nested
	// "advanced_scans" object). This protects explicit user zeros in
	// v3 blobs whose settings_version was corrupted to 0.
	if base.SettingsVersion < 2 && !hasFlatSMART && !hasAdvancedScans {
		var legacy struct {
			WakeDrivesForSMART bool `json:"wake_drives_for_smart"`
		}
		_ = json.Unmarshal(raw, &legacy)
		base.AdvancedScans.SMART.WakeDrives = legacy.WakeDrivesForSMART
		// Every upgrader lands on the default 7-day ceiling regardless
		// of whether the raw blob carries max_age_days (it can't —
		// the field didn't exist before v2). PRD #236 user story 2:
		// the safety net opts in by default on upgrade.
		if base.AdvancedScans.SMART.MaxAgeDays == 0 {
			base.AdvancedScans.SMART.MaxAgeDays = 7
		}
	}

	// v2 → v3 relocation fires only if the blob does NOT already
	// carry the v3 shape marker. If "advanced_scans" is present, the
	// main json.Unmarshal above already populated AdvancedScans from
	// the input verbatim — nothing more to do.
	if base.SettingsVersion < 3 && !hasAdvancedScans {
		// Shadow-unmarshal to recover the v2 "smart" shape, then lift
		// values onto the v3 target. Pointer-valued shadow lets us
		// distinguish "field absent" from "field explicitly zero", so
		// a v2 user's max_age_days=0 survives.
		var legacyV2 struct {
			SMART *struct {
				WakeDrives *bool `json:"wake_drives"`
				MaxAgeDays *int  `json:"max_age_days"`
			} `json:"smart"`
		}
		_ = json.Unmarshal(raw, &legacyV2)
		if legacyV2.SMART != nil {
			if legacyV2.SMART.WakeDrives != nil {
				base.AdvancedScans.SMART.WakeDrives = *legacyV2.SMART.WakeDrives
			}
			if legacyV2.SMART.MaxAgeDays != nil {
				base.AdvancedScans.SMART.MaxAgeDays = *legacyV2.SMART.MaxAgeDays
			}
		}
		// No IntervalSec in v2 — every subsystem defaults to 0 ("use
		// global") on the v3 target, already the zero value of
		// AdvancedScansSubsystem{}. No action needed.
	}

	return base
}

func (s *Server) buildNotifier(webhooks []internal.WebhookConfig) *notifier.Notifier {
	if len(webhooks) == 0 {
		return nil
	}
	n := notifier.New(webhooks, s.logger)
	n.SetResultHook(func(name, webhookType, status string, findingsCount int, errMsg string) {
		if err := s.store.SaveNotificationLog(name, webhookType, status, findingsCount, errMsg); err != nil {
			s.logger.Warn("failed to save notification log", "error", err)
		}
	})
	return n
}

// handleDBStats returns database size and row count statistics.
// GET /api/v1/db/stats
func (s *Server) handleDBStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.store.GetDBStats()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// handleTestWebhook sends a test notification through a single webhook config.
// POST /api/v1/settings/test-webhook
func (s *Server) handleTestWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read request body"})
		return
	}
	defer r.Body.Close()

	var payload struct {
		internal.WebhookConfig
		Finding *internal.Finding `json:"finding,omitempty"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}

	wh := payload.WebhookConfig
	if wh.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "webhook url is required"})
		return
	}
	vault, err := s.storedVault()
	if err == nil {
		err = eachWebhookSecret(&wh, vault.restore)
	}
	if err != nil {
		writeSecretError(w, err)
		return
	}
	// Force enabled for the test
	wh.Enabled = true

	var testFindings []internal.Finding
	if payload.Finding != nil && payload.Finding.Title != "" {
		// Use the caller-provided finding (from notification rule test)
		f := *payload.Finding
		f.ID = "test-rule-001"
		if f.Severity == "" {
			f.Severity = internal.SeverityWarning
		}
		testFindings = []internal.Finding{f}
	} else {
		// Default generic test finding (from webhook test button)
		testFindings = []internal.Finding{
			{
				ID:          "test-001",
				Severity:    internal.SeverityInfo,
				Category:    internal.CategorySystem,
				Title:       "Test Notification",
				Description: "This is a test notification from NAS Doctor to verify your webhook configuration is working correctly.",
				Evidence:    []string{"Triggered manually via settings page"},
				Impact:      "None — this is a test.",
				Action:      "No action required.",
				Priority:    "low",
			},
		}
	}

	// Create a temporary notifier with just this webhook.
	testLogger := s.logger.With("handler", "test-webhook")
	n := notifier.New([]internal.WebhookConfig{wh}, testLogger)
	n.SetResultHook(func(name, webhookType, status string, findingsCount int, errMsg string) {
		if err := s.store.SaveNotificationLog(name, webhookType, status, findingsCount, errMsg); err != nil {
			s.logger.Warn("failed to save notification log", "error", err)
		}
	})
	if err := n.NotifyWebhook(wh, testFindings, "nas-doctor-test"); err != nil {
		// Report what actually happened. This used to answer "sent"
		// whether or not the webhook accepted the request.
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"status": "failed",
			"error":  "Test notification failed: " + err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "sent",
		"message": "Test notification delivered. The webhook accepted it.",
	})
}

// ---------- Disk handlers ----------

// handleListDisks returns all known disks from SMART history.
// GET /api/v1/disks
func (s *Server) handleListDisks(w http.ResponseWriter, r *http.Request) {
	disks, err := s.store.ListDisks()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list disks: " + err.Error()})
		return
	}
	if disks == nil {
		disks = []storage.DiskSummary{}
	}
	writeJSON(w, http.StatusOK, disks)
}

// diskDetailResponse is the shape returned by GET /api/v1/disks/{serial}.
type diskDetailResponse struct {
	Current  *internal.SMARTInfo        `json:"current"`
	History  []storage.DiskHistoryPoint `json:"history"`
	Findings []internal.Finding         `json:"findings"`
}

// handleGetDisk returns SMART data, history, and related findings for a specific disk.
// GET /api/v1/disks/{serial}[?hours=N]
//
// When `hours` is supplied (valid positive integer), history is filtered by
// time window so the chart range selector (1D / 1W / 1M / 1Y — issue #166)
// returns a legible number of points regardless of scan cadence. When
// omitted or malformed, the legacy 500-row behavior is preserved for
// backward compatibility with any external callers of this endpoint.
func (s *Server) handleGetDisk(w http.ResponseWriter, r *http.Request) {
	serial := chi.URLParam(r, "serial")
	if serial == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "serial is required"})
		return
	}

	resp := diskDetailResponse{}

	// Parse optional ?hours= query param. Valid positive ints route to the
	// time-windowed query; anything else (missing, malformed, <=0) falls
	// back to the legacy row-limited query.
	var (
		history []storage.DiskHistoryPoint
		err     error
	)
	hoursStr := r.URL.Query().Get("hours")
	if hours, parseErr := strconv.Atoi(hoursStr); parseErr == nil && hours > 0 {
		// Cap at 1 year so runaway params don't generate absurd ranges.
		if hours > 8760 {
			hours = 8760
		}
		history, err = s.store.GetDiskHistoryInRange(serial, time.Duration(hours)*time.Hour)
		// If the chosen time window is too sparse to render a chart, fall
		// back to the latest samples for this drive. This mirrors the /stats
		// page's sparkline behaviour (latest N points regardless of age) and
		// avoids a false "Not enough history data" state for drives that are
		// polled infrequently or spend long periods in standby. See the
		// v0.10.2-rc1 UAT finding on /disk/5PK9RPTB.
		if err == nil && len(history) < 2 {
			history, err = s.store.GetDiskHistory(serial, 500)
		}
	} else {
		history, err = s.store.GetDiskHistory(serial, 500)
	}
	if err != nil {
		s.logger.Error("failed to get disk history", "serial", serial, "error", err)
	}
	if history == nil {
		history = []storage.DiskHistoryPoint{}
	}
	resp.History = history

	// Get current SMART data and related findings from the latest snapshot.
	snap := s.latestSnapshot()
	if snap != nil {
		// Find the matching SMART entry by serial.
		for i := range snap.SMART {
			if snap.SMART[i].Serial == serial {
				resp.Current = &snap.SMART[i]
				break
			}
		}

		// Collect findings related to this disk.
		var related []internal.Finding
		for _, f := range snap.Findings {
			if f.RelatedDisk == serial {
				related = append(related, f)
				continue
			}
			// Also match if the finding title contains the device name.
			if resp.Current != nil && resp.Current.Device != "" &&
				strings.Contains(f.Title, resp.Current.Device) {
				related = append(related, f)
			}
		}
		if related == nil {
			related = []internal.Finding{}
		}
		resp.Findings = related
	} else {
		resp.Findings = []internal.Finding{}
	}

	writeJSON(w, http.StatusOK, resp)
}

// ---------- System history handler ----------

// handleSystemHistory returns historical system metrics for chart rendering.
// GET /api/v1/history/system
func (s *Server) handleSystemHistory(w http.ResponseWriter, r *http.Request) {
	points, err := s.store.GetSystemHistory(500)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get system history: " + err.Error()})
		return
	}
	if points == nil {
		points = []storage.SystemHistoryPoint{}
	}
	writeJSON(w, http.StatusOK, points)
}

// handleGPUHistory returns historical GPU metrics for chart rendering.
// GET /api/v1/history/gpu?hours=1 (default 1, accepts 1/24/168)
func (s *Server) handleGPUHistory(w http.ResponseWriter, r *http.Request) {
	hoursStr := r.URL.Query().Get("hours")
	hours := 1
	if hoursStr != "" {
		if h, err := strconv.Atoi(hoursStr); err == nil && h > 0 {
			hours = h
		}
	}
	if hours > 720 { // cap at 30 days
		hours = 720
	}
	points, err := s.store.GetGPUHistory(hours)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get GPU history: " + err.Error()})
		return
	}
	if points == nil {
		points = []storage.GPUHistoryPoint{}
	}
	writeJSON(w, http.StatusOK, points)
}

// handleContainerHistory returns per-container resource metrics history.
// GET /api/v1/history/containers?hours=N
func (s *Server) handleContainerHistory(w http.ResponseWriter, r *http.Request) {
	hoursStr := r.URL.Query().Get("hours")
	hours := 1
	if hoursStr != "" {
		if h, err := strconv.Atoi(hoursStr); err == nil && h > 0 {
			hours = h
		}
	}
	if hours > 720 { // cap at 30 days
		hours = 720
	}
	points, err := s.store.GetContainerHistory(hours)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get container history: " + err.Error()})
		return
	}
	if points == nil {
		points = []storage.ContainerHistoryPoint{}
	}
	writeJSON(w, http.StatusOK, points)
}

// handleProcessHistory returns per-process CPU/memory history for chart rendering.
// GET /api/v1/history/processes?hours=N
func (s *Server) handleProcessHistory(w http.ResponseWriter, r *http.Request) {
	hoursStr := r.URL.Query().Get("hours")
	hours := 24
	if hoursStr != "" {
		if h, err := strconv.Atoi(hoursStr); err == nil && h > 0 {
			hours = h
		}
	}
	if hours > 720 { // cap at 30 days
		hours = 720
	}
	points, err := s.store.GetProcessHistory(hours)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get process history: " + err.Error()})
		return
	}
	if points == nil {
		points = []storage.ProcessHistoryPoint{}
	}
	writeJSON(w, http.StatusOK, points)
}

// handleSpeedTestHistory returns speed test history for chart rendering.
// GET /api/v1/history/speedtest?hours=N
func (s *Server) handleSpeedTestHistory(w http.ResponseWriter, r *http.Request) {
	hoursStr := r.URL.Query().Get("hours")
	hours := 1
	if hoursStr != "" {
		if h, err := strconv.Atoi(hoursStr); err == nil && h > 0 {
			hours = h
		}
	}
	if hours > 720 { // cap at 30 days
		hours = 720
	}
	points, err := s.store.GetSpeedTestHistory(hours)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get speed test history: " + err.Error()})
		return
	}
	if points == nil {
		points = []storage.SpeedTestHistoryPoint{}
	}
	writeJSON(w, http.StatusOK, points)
}

// handleSetChartRange persists the user's preferred chart time range (1, 24, 168 hours).
// PUT /api/v1/settings/chart-range
func (s *Server) handleSetChartRange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Hours int `json:"hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// Validate — only allow known ranges
	switch body.Hours {
	case 1, 24, 168:
		// ok
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hours must be 1, 24, or 168"})
		return
	}
	if _, err := s.updateSettings(func(st *Settings) error {
		st.ChartRangeHours = body.Hours
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"chart_range_hours": body.Hours})
}

// handleSetSectionHeights persists user's section resize heights.
// PUT /api/v1/settings/section-heights
func (s *Server) handleSetSectionHeights(w http.ResponseWriter, r *http.Request) {
	var body map[string]int
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// Sanitize: only keep positive heights, cap at 2000px
	clean := make(map[string]int, len(body))
	for k, v := range body {
		if v > 0 && v < 2000 && validSectionID(k) && len(clean) < maxLayoutSections {
			clean[k] = v
		}
	}
	if _, err := s.updateSettings(func(st *Settings) error {
		st.SectionHeights = clean
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, clean)
}

// handleSetSectionOrder persists the dashboard drag-and-drop section order.
// PUT /api/v1/settings/section-order
func (s *Server) handleSetSectionOrder(w http.ResponseWriter, r *http.Request) {
	var body map[string][]string
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// The layout is a handful of columns of section ids. Anything else is
	// rejected rather than stored: this blob is re-read on every request.
	if len(body) > maxLayoutColumns {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "too many layout columns"})
		return
	}
	for name, ids := range body {
		if !validSectionID(name) || len(ids) > maxLayoutSections {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid section layout"})
			return
		}
		for _, id := range ids {
			if !validSectionID(id) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid section id in layout"})
				return
			}
		}
	}
	if _, err := s.updateSettings(func(st *Settings) error {
		st.SectionOrder = body
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// Bounds on the persisted dashboard layout.
const (
	maxLayoutColumns  = 16
	maxLayoutSections = 64
)

// validSectionID reports whether id looks like a dashboard section or
// column name: short, and made of letters, digits, '-' and '_'.
func validSectionID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// ---------- Notification log handler ----------

// handleNotificationLog returns recent notification delivery attempts.
// GET /api/v1/notifications/log
func (s *Server) handleNotificationLog(w http.ResponseWriter, r *http.Request) {
	entries, err := s.store.GetNotificationLog(100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get notification log: " + err.Error()})
		return
	}
	if entries == nil {
		entries = []storage.NotificationLogEntry{}
	}
	writeJSON(w, http.StatusOK, entries)
}

// ---------- Service checks handlers ----------

// handleServiceChecks returns latest status per configured service check.
// GET /api/v1/service-checks
func (s *Server) handleServiceChecks(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
			return
		}
		limit = parsed
	}

	entries, err := s.store.ListLatestServiceChecks(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list service checks: " + err.Error()})
		return
	}
	if entries == nil {
		entries = []storage.ServiceCheckEntry{}
	}
	writeJSON(w, http.StatusOK, entries)
}

// handleServiceCheckHistory returns recent status history for a check key.
// GET /api/v1/service-checks/history?key=<service_check_key>&limit=100
func (s *Server) handleServiceCheckHistory(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query param 'key' is required"})
		return
	}

	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 1000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
			return
		}
		limit = parsed
	}

	history, err := s.store.GetServiceCheckHistory(key, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load service check history: " + err.Error()})
		return
	}
	if history == nil {
		history = []storage.ServiceCheckEntry{}
	}
	writeJSON(w, http.StatusOK, history)
}

// handleTestServiceCheck runs a single service check synchronously using the
// supplied config, without persisting the result or mutating any saved state.
// POST /api/v1/service-checks/test
//
// Intended for the settings page "Test" button so users can validate a check
// before saving. Supports all 7 check types. Speed-type tests run the Ookla
// CLI and may take 10-60s — this route is registered outside the router-wide
// 30s Timeout group (see api.go) AND disables the http.Server WriteTimeout
// per-request (set to 30s in cmd/nas-doctor/main.go for baseline safety).
func (s *Server) handleTestServiceCheck(w http.ResponseWriter, r *http.Request) {
	// Disable the per-connection write deadline for this handler. The baseline
	// http.Server.WriteTimeout=30s would otherwise kill long-running Ookla
	// speed tests and return a 502 upstream. RunCheck still enforces the
	// check's own TimeoutSec, so the request cannot hang indefinitely.
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read request body"})
		return
	}
	defer r.Body.Close()

	var cfg internal.ServiceCheckConfig
	if err := json.Unmarshal(body, &cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}

	if err := normalizeServiceCheckConfig(&cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	vault, err := s.storedVault()
	if err == nil {
		err = eachCheckSecret(&cfg, vault.restore)
	}
	if err != nil {
		writeSecretError(w, err)
		return
	}

	// Build a fresh checker per request. It uses the store purely for read-only
	// state lookups it does NOT actually perform in RunCheck (it's only touched
	// by RunDueChecks, which we don't call). We deliberately avoid using
	// s.scheduler here so the endpoint works in demo mode and tests.
	checker := scheduler.NewServiceChecker(s.store, s.logger)
	// Opt into the per-type rich details map — status codes, resolved IPs,
	// DNS records, failure stages — so the settings UI can render an
	// actionable diagnosis, not just "down". See issue #154. The
	// scheduled-check path does NOT set this flag, so 30s loops remain
	// lean.
	checker.SetCollectDetails(true)
	if cfg.Type == internal.ServiceCheckSpeed {
		runner := s.speedTestRunner
		if runner == nil {
			runner = collector.RunSpeedTest
		}
		checker.SetSpeedTestRunner(runner)
	}
	if cfg.Type == internal.ServiceCheckTraceroute {
		// The Test-button path uses 10 cycles/hop for a richer hop
		// sample (~10-20s worst case). The scheduler's persistent
		// checker injects a runner with 5 cycles for scheduled cadence.
		runner := s.tracerouteRunner
		if runner == nil {
			runner = func(target string, _ int) (*collector.MTRResult, error) {
				return collector.RunMTR(target, 10)
			}
		} else {
			// Respect the injected runner's own cycle count — tests
			// assert on >= 10 so we preserve it. Wrap the test-side
			// runner unchanged; the scheduler will pass cycles=5 via
			// runTraceCheck's hardcoded constant but here we override
			// with 10.
			userRunner := runner
			runner = func(target string, _ int) (*collector.MTRResult, error) {
				return userRunner(target, 10)
			}
		}
		checker.SetTraceRunner(runner)
	}

	result := checker.RunCheck(cfg, time.Now().UTC())
	writeJSON(w, http.StatusOK, result)
}

// handleRunServiceChecks triggers immediate service check execution.
// POST /api/v1/service-checks/run
func (s *Server) handleRunServiceChecks(w http.ResponseWriter, r *http.Request) {
	if s.scheduler == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "service checks unavailable in demo mode"})
		return
	}
	results, err := s.scheduler.RunServiceChecksNow()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "service checks failed: " + err.Error()})
		return
	}
	if results == nil {
		results = []internal.ServiceCheckResult{}
	}
	writeJSON(w, http.StatusOK, results)
}

// handleDeleteServiceCheck removes all history for a service check key.
// DELETE /api/v1/service-checks/{key}
func (s *Server) handleDeleteServiceCheck(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key is required"})
		return
	}
	deleted, err := s.store.DeleteServiceCheckByKey(key)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": deleted, "key": key})
}

type incidentTimelineEvent struct {
	Time     string `json:"time"`
	Type     string `json:"type"`
	Severity string `json:"severity,omitempty"`
	Status   string `json:"status,omitempty"`
	Title    string `json:"title,omitempty"`
	AlertID  int64  `json:"alert_id,omitempty"`
	Source   string `json:"source,omitempty"`
	Details  string `json:"details,omitempty"`
}

// handleIncidentTimeline returns alert/notification timeline events and downsampled metrics.
// GET /api/v1/incidents/timeline?from=<rfc3339>&to=<rfc3339>&severity=<critical|warning|info>&points=400
func (s *Server) handleIncidentTimeline(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	from := now.Add(-7 * 24 * time.Hour)
	to := now
	if raw := strings.TrimSpace(r.URL.Query().Get("from")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid from timestamp"})
			return
		}
		from = parsed.UTC()
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("to")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid to timestamp"})
			return
		}
		to = parsed.UTC()
	}
	if to.Before(from) {
		from, to = to, from
	}

	severityFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("severity")))
	switch severityFilter {
	case "", string(internal.SeverityCritical), string(internal.SeverityWarning), string(internal.SeverityInfo):
		// valid
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid severity filter"})
		return
	}

	points := 400
	if raw := strings.TrimSpace(r.URL.Query().Get("points")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 10 || parsed > 5000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid points value"})
			return
		}
		points = parsed
	}

	eventLimit := 1000
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 10000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit value"})
			return
		}
		eventLimit = parsed
	}

	alerts, err := s.store.ListAlerts("", 5000, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list alerts: " + err.Error()})
		return
	}
	notifications, err := s.store.GetNotificationLogRange(from, to, eventLimit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list notifications: " + err.Error()})
		return
	}
	system, err := s.store.GetSystemHistoryRange(from, to, points)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load system history: " + err.Error()})
		return
	}
	temps, err := s.store.GetAverageDiskTemperatureRange(from, to, points)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load disk temperature history: " + err.Error()})
		return
	}

	type sortableEvent struct {
		when  time.Time
		event incidentTimelineEvent
	}
	events := make([]sortableEvent, 0, len(alerts)*2+len(notifications))
	for _, alert := range alerts {
		if severityFilter != "" && strings.ToLower(alert.Severity) != severityFilter {
			continue
		}
		created, err := time.Parse(time.RFC3339, alert.CreatedAt)
		if err == nil && !created.Before(from) && !created.After(to) {
			events = append(events, sortableEvent{
				when: created,
				event: incidentTimelineEvent{
					Time:     created.UTC().Format(time.RFC3339),
					Type:     "alert_opened",
					Severity: alert.Severity,
					Status:   string(alert.Status),
					Title:    alert.Title,
					AlertID:  alert.ID,
					Source:   "alerts",
				},
			})
		}
		if alert.ResolvedAt != "" {
			if resolved, err := time.Parse(time.RFC3339, alert.ResolvedAt); err == nil && !resolved.Before(from) && !resolved.After(to) {
				events = append(events, sortableEvent{
					when: resolved,
					event: incidentTimelineEvent{
						Time:     resolved.UTC().Format(time.RFC3339),
						Type:     "alert_resolved",
						Severity: alert.Severity,
						Status:   string(alert.Status),
						Title:    alert.Title,
						AlertID:  alert.ID,
						Source:   "alerts",
					},
				})
			}
		}
	}
	for _, n := range notifications {
		if n.CreatedAt.Before(from) || n.CreatedAt.After(to) {
			continue
		}
		events = append(events, sortableEvent{
			when: n.CreatedAt,
			event: incidentTimelineEvent{
				Time:    n.CreatedAt.UTC().Format(time.RFC3339),
				Type:    "notification",
				Status:  n.Status,
				Source:  n.WebhookName,
				Details: n.ErrorMessage,
			},
		})
	}

	sort.Slice(events, func(i, j int) bool {
		return events[i].when.After(events[j].when)
	})
	if len(events) > eventLimit {
		events = events[:eventLimit]
	}
	outEvents := make([]incidentTimelineEvent, 0, len(events))
	for _, event := range events {
		outEvents = append(outEvents, event.event)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"from":              from.UTC().Format(time.RFC3339),
		"to":                to.UTC().Format(time.RFC3339),
		"severity":          severityFilter,
		"events":            outEvents,
		"system_metrics":    system,
		"avg_disk_temp":     temps,
		"downsample_points": points,
	})
}

type correlationMetricWindow struct {
	Samples   int     `json:"samples"`
	AvgCPU    float64 `json:"avg_cpu"`
	AvgMemory float64 `json:"avg_memory"`
	AvgIOWait float64 `json:"avg_io_wait"`
	AvgDiskT  float64 `json:"avg_disk_temp"`
}

// handleIncidentCorrelation returns metric shifts around an alert timestamp.
// GET /api/v1/incidents/correlation?alert_id=123&window_hours=24
func (s *Server) handleIncidentCorrelation(w http.ResponseWriter, r *http.Request) {
	alertIDRaw := strings.TrimSpace(r.URL.Query().Get("alert_id"))
	if alertIDRaw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "alert_id is required"})
		return
	}
	alertID, err := strconv.ParseInt(alertIDRaw, 10, 64)
	if err != nil || alertID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid alert_id"})
		return
	}

	windowHours := 24
	if raw := strings.TrimSpace(r.URL.Query().Get("window_hours")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 168 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid window_hours"})
			return
		}
		windowHours = parsed
	}

	now := time.Now().UTC()
	alert, err := s.store.GetAlert(alertID, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load alert: " + err.Error()})
		return
	}
	if alert == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found"})
		return
	}
	alertTime, err := time.Parse(time.RFC3339, alert.CreatedAt)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "alert timestamp is invalid"})
		return
	}

	window := time.Duration(windowHours) * time.Hour
	duringWindow := window / 4
	if duringWindow > 2*time.Hour {
		duringWindow = 2 * time.Hour
	}
	if duringWindow < 30*time.Minute {
		duringWindow = 30 * time.Minute
	}

	from := alertTime.Add(-window)
	to := alertTime.Add(window)
	system, err := s.store.GetSystemHistoryRange(from, to, 400)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load system metrics: " + err.Error()})
		return
	}
	temps, err := s.store.GetAverageDiskTemperatureRange(from, to, 400)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load temperature metrics: " + err.Error()})
		return
	}

	beforeStart := alertTime.Add(-window)
	beforeEnd := alertTime
	duringStart := alertTime
	duringEnd := alertTime.Add(duringWindow)
	afterStart := duringEnd
	afterEnd := alertTime.Add(window)

	before := summarizeMetrics(system, temps, beforeStart, beforeEnd)
	during := summarizeMetrics(system, temps, duringStart, duringEnd)
	after := summarizeMetrics(system, temps, afterStart, afterEnd)

	writeJSON(w, http.StatusOK, map[string]any{
		"alert":          alert,
		"window_hours":   windowHours,
		"reference_time": alertTime.UTC().Format(time.RFC3339),
		"system_metrics": system,
		"avg_disk_temp":  temps,
		"before":         before,
		"during":         during,
		"after":          after,
		"before_range":   []string{beforeStart.UTC().Format(time.RFC3339), beforeEnd.UTC().Format(time.RFC3339)},
		"during_range":   []string{duringStart.UTC().Format(time.RFC3339), duringEnd.UTC().Format(time.RFC3339)},
		"after_range":    []string{afterStart.UTC().Format(time.RFC3339), afterEnd.UTC().Format(time.RFC3339)},
	})
}

func summarizeMetrics(system []storage.SystemHistoryPoint, temps []storage.NumericPoint, start, end time.Time) correlationMetricWindow {
	var out correlationMetricWindow
	if end.Before(start) {
		start, end = end, start
	}
	var cpu, mem, io float64
	for _, point := range system {
		if point.Timestamp.Before(start) || !point.Timestamp.Before(end) {
			continue
		}
		out.Samples++
		cpu += point.CPUUsage
		mem += point.MemPercent
		io += point.IOWait
	}
	if out.Samples > 0 {
		out.AvgCPU = cpu / float64(out.Samples)
		out.AvgMemory = mem / float64(out.Samples)
		out.AvgIOWait = io / float64(out.Samples)
	}

	var tempSamples int
	var tempSum float64
	for _, point := range temps {
		if point.Timestamp.Before(start) || !point.Timestamp.Before(end) {
			continue
		}
		tempSamples++
		tempSum += point.Value
	}
	if tempSamples > 0 {
		out.AvgDiskT = tempSum / float64(tempSamples)
	}
	return out
}

type smartTrendDrive struct {
	Serial               string  `json:"serial"`
	Device               string  `json:"device"`
	Model                string  `json:"model"`
	Points               int     `json:"points"`
	DaysSpan             float64 `json:"days_span"`
	CurrentTemp          int     `json:"current_temp"`
	TempDelta            int     `json:"temp_delta"`
	CurrentReallocated   int64   `json:"current_reallocated"`
	ReallocatedDelta     int64   `json:"reallocated_delta"`
	CurrentPending       int64   `json:"current_pending"`
	PendingDelta         int64   `json:"pending_delta"`
	CurrentCRC           int64   `json:"current_crc"`
	CRCDelta             int64   `json:"crc_delta"`
	RiskScore            int     `json:"risk_score"`
	Urgency              string  `json:"urgency"`
	Confidence           string  `json:"confidence"`
	Worsening            bool    `json:"worsening"`
	ReplacementCandidate bool    `json:"replacement_candidate"`
	Recommendation       string  `json:"recommendation"`
}

// handleSMARTTrends returns predictive trend summaries for drives and parity.
// GET /api/v1/smart/trends
func (s *Server) handleSMARTTrends(w http.ResponseWriter, r *http.Request) {
	disks, err := s.store.ListDisks()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list disks: " + err.Error()})
		return
	}

	// A drive that stopped answering has no trend, and advice to keep an eye on
	// it would contradict its finding.
	silent := make(map[string]bool)
	if snap := s.latestSnapshot(); snap != nil {
		for _, d := range snap.SMART {
			if d.Silent() {
				silent[d.Serial] = true
			}
		}
	}

	trends := make([]smartTrendDrive, 0, len(disks))
	for _, disk := range disks {
		history, err := s.store.GetDiskHistory(disk.Serial, 120)
		if err != nil || len(history) < 2 || silent[disk.Serial] {
			continue
		}
		first := history[0]
		last := history[len(history)-1]
		days := last.Timestamp.Sub(first.Timestamp).Hours() / 24.0
		if days < 1 {
			days = 1
		}

		reallocDelta := last.Reallocated - first.Reallocated
		pendingDelta := last.Pending - first.Pending
		crcDelta := last.UDMACRC - first.UDMACRC
		tempDelta := last.Temperature - first.Temperature

		riskScore := 0
		if last.Pending > 0 {
			riskScore += 40
		}
		if pendingDelta > 0 {
			riskScore += 25
		}
		if reallocDelta > 0 {
			riskScore += int(minInt64(reallocDelta, 20))
		}
		if crcDelta > 5 {
			riskScore += 10
		}
		if last.Temperature >= 50 {
			riskScore += 15
		} else if last.Temperature >= 45 {
			riskScore += 8
		}
		if tempDelta >= 4 {
			riskScore += 10
		}

		urgency := "monitor"
		if riskScore >= 70 {
			urgency = "immediate"
		} else if riskScore >= 40 {
			urgency = "short-term"
		}
		confidence := "low"
		if len(history) >= 10 && days >= 7 {
			confidence = "high"
		} else if len(history) >= 5 && days >= 3 {
			confidence = "medium"
		}

		worsening := reallocDelta > 0 || pendingDelta > 0 || crcDelta > 0 || (tempDelta >= 4 && last.Temperature >= 45)
		replacementCandidate := urgency == "immediate" || last.Pending > 0 || reallocDelta >= 20

		recommendation := "Continue monitoring trend slope and keep backups verified."
		if urgency == "short-term" {
			recommendation = "Plan replacement window and inspect cabling/power path to reduce progression risk."
		}
		if urgency == "immediate" {
			recommendation = "Prepare immediate drive replacement and verify restore path before failure escalates."
		}

		trends = append(trends, smartTrendDrive{
			Serial:               disk.Serial,
			Device:               disk.Device,
			Model:                disk.Model,
			Points:               len(history),
			DaysSpan:             days,
			CurrentTemp:          last.Temperature,
			TempDelta:            tempDelta,
			CurrentReallocated:   last.Reallocated,
			ReallocatedDelta:     reallocDelta,
			CurrentPending:       last.Pending,
			PendingDelta:         pendingDelta,
			CurrentCRC:           last.UDMACRC,
			CRCDelta:             crcDelta,
			RiskScore:            riskScore,
			Urgency:              urgency,
			Confidence:           confidence,
			Worsening:            worsening,
			ReplacementCandidate: replacementCandidate,
			Recommendation:       recommendation,
		})
	}

	sort.Slice(trends, func(i, j int) bool {
		if trends[i].RiskScore == trends[j].RiskScore {
			return trends[i].CurrentPending > trends[j].CurrentPending
		}
		return trends[i].RiskScore > trends[j].RiskScore
	})

	var paritySummary map[string]any
	if snap := s.latestSnapshot(); snap != nil && snap.Parity != nil {
		history := snap.Parity.History
		if len(history) > 0 {
			recentErrors := 0
			startIdx := len(history) - 3
			if startIdx < 0 {
				startIdx = 0
			}
			for i := startIdx; i < len(history); i++ {
				recentErrors += history[i].Errors
			}

			degradationPct := 0.0
			if len(history) >= 2 {
				first := history[0]
				last := history[len(history)-1]
				if first.SpeedMBs > 0 && last.SpeedMBs > 0 {
					degradationPct = (first.SpeedMBs - last.SpeedMBs) / first.SpeedMBs * 100.0
				}
			}

			risk := "stable"
			if recentErrors > 0 {
				risk = "critical"
			} else if degradationPct > 30 {
				risk = "warning"
			}

			last := history[len(history)-1]
			paritySummary = map[string]any{
				"checks":                len(history),
				"recent_errors":         recentErrors,
				"speed_degradation_pct": degradationPct,
				"latest_speed_mb_s":     last.SpeedMBs,
				"latest_date":           last.Date,
				"risk":                  risk,
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"drives":       trends,
		"parity":       paritySummary,
	})
}

// ---------- Alerts handlers ----------

// handleListAlerts returns recent alerts with optional status filtering.
// GET /api/v1/alerts
func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	switch status {
	case "", string(storage.AlertStatusOpen), string(storage.AlertStatusAcknowledged), string(storage.AlertStatusSnoozed), string(storage.AlertStatusResolved):
		// valid
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid status filter"})
		return
	}

	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
			return
		}
		limit = parsed
	}

	alerts, err := s.store.ListAlerts(status, limit, time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list alerts: " + err.Error()})
		return
	}
	if alerts == nil {
		alerts = []storage.AlertRecord{}
	}
	writeJSON(w, http.StatusOK, alerts)
}

// handleGetAlert returns a single alert by ID.
// GET /api/v1/alerts/{id}
func (s *Server) handleGetAlert(w http.ResponseWriter, r *http.Request) {
	alertID, err := parseAlertID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	alert, err := s.store.GetAlert(alertID, time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get alert: " + err.Error()})
		return
	}
	if alert == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found"})
		return
	}
	writeJSON(w, http.StatusOK, alert)
}

// handleGetAlertEvents returns timeline events for an alert.
// GET /api/v1/alerts/{id}/events
func (s *Server) handleGetAlertEvents(w http.ResponseWriter, r *http.Request) {
	alertID, err := parseAlertID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	alert, err := s.store.GetAlert(alertID, time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get alert: " + err.Error()})
		return
	}
	if alert == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found"})
		return
	}

	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
			return
		}
		limit = parsed
	}

	events, err := s.store.GetAlertEvents(alertID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get alert events: " + err.Error()})
		return
	}
	if events == nil {
		events = []storage.AlertEvent{}
	}
	writeJSON(w, http.StatusOK, events)
}

// handleAckAlert acknowledges an alert.
// POST /api/v1/alerts/{id}/ack
func (s *Server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	alertID, err := parseAlertID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	actor, err := parseAlertActor(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	now := time.Now().UTC()
	found, err := s.store.AcknowledgeAlert(alertID, actor, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to acknowledge alert: " + err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found or already resolved"})
		return
	}
	alert, _ := s.store.GetAlert(alertID, now)
	writeJSON(w, http.StatusOK, alert)
}

// handleUnackAlert clears acknowledgment for an alert.
// POST /api/v1/alerts/{id}/unack
func (s *Server) handleUnackAlert(w http.ResponseWriter, r *http.Request) {
	alertID, err := parseAlertID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	actor, err := parseAlertActor(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	now := time.Now().UTC()
	found, err := s.store.UnacknowledgeAlert(alertID, actor, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to clear acknowledgment: " + err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found or already resolved"})
		return
	}
	alert, _ := s.store.GetAlert(alertID, now)
	writeJSON(w, http.StatusOK, alert)
}

// handleSnoozeAlert snoozes notifications for an alert until a timestamp.
// POST /api/v1/alerts/{id}/snooze
func (s *Server) handleSnoozeAlert(w http.ResponseWriter, r *http.Request) {
	alertID, err := parseAlertID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read request body"})
		return
	}
	defer r.Body.Close()

	var req struct {
		Until string `json:"until"`
		Actor string `json:"actor"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(req.Until))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "until must be RFC3339"})
		return
	}
	now := time.Now().UTC()
	until = until.UTC()
	if !until.After(now) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "until must be in the future"})
		return
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "manual"
	}
	found, err := s.store.SnoozeAlert(alertID, until, actor, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to snooze alert: " + err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found or already resolved"})
		return
	}
	alert, _ := s.store.GetAlert(alertID, now)
	writeJSON(w, http.StatusOK, alert)
}

// handleUnsnoozeAlert clears alert snooze state.
// POST /api/v1/alerts/{id}/unsnooze
func (s *Server) handleUnsnoozeAlert(w http.ResponseWriter, r *http.Request) {
	alertID, err := parseAlertID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	actor, err := parseAlertActor(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	now := time.Now().UTC()
	found, err := s.store.UnsnoozeAlert(alertID, actor, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to unsnooze alert: " + err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found or already resolved"})
		return
	}
	alert, _ := s.store.GetAlert(alertID, now)
	writeJSON(w, http.StatusOK, alert)
}

// ---------- Page handlers ----------

// handleSettingsPage serves the settings HTML page.
// GET /settings
func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.servePage(w, SettingsPage)
}

// handleAlertsPage serves the alerts HTML page.
// GET /alerts
func (s *Server) handleAlertsPage(w http.ResponseWriter, r *http.Request) {
	s.servePage(w, alertsPageHTML)
}

// handleTestFleetServer tests connectivity to a remote NAS Doctor instance.
// POST /api/v1/fleet/test
func (s *Server) handleTestFleetServer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL     string            `json:"url"`
		APIKey  string            `json:"api_key"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "URL is required"})
		return
	}
	// The form sends placeholders for what is already stored.
	srv := internal.RemoteServer{Name: req.URL, URL: req.URL, APIKey: req.APIKey, Headers: req.Headers}
	vault, err := s.storedVault()
	if err == nil {
		err = eachServerSecret(&srv, vault.restore)
	}
	if err != nil {
		writeSecretError(w, err)
		return
	}
	req.APIKey, req.Headers = srv.APIKey, srv.Headers
	baseURL := strings.TrimRight(req.URL, "/")
	client := &http.Client{Timeout: 10 * time.Second}

	// Build request headers helper
	buildReq := func(path string) (*http.Request, error) {
		r, err := http.NewRequest("GET", baseURL+path, nil)
		if err != nil {
			return nil, err
		}
		r.Header.Set("User-Agent", "nas-doctor-fleet-test/1.0")
		if req.APIKey != "" {
			r.Header.Set("Authorization", "Bearer "+req.APIKey)
		}
		for k, v := range req.Headers {
			r.Header.Set(k, v)
		}
		return r, nil
	}

	// Primary test: hit /api/v1/status (requires API key when set)
	statusReq, err := buildReq("/api/v1/status")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "invalid URL: " + err.Error()})
		return
	}
	resp, err := client.Do(statusReq)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": err.Error()})
		return
	}
	defer resp.Body.Close()

	// Handle 401 — instance has API key, we don't have it (or wrong key)
	if resp.StatusCode == 401 {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "Authentication failed — this instance requires a valid API key."})
		return
	}
	if resp.StatusCode != 200 {
		// Try health endpoint to distinguish "not NAS Doctor" from "auth issue"
		if healthReq, err := buildReq("/api/v1/health"); err == nil {
			if hResp, err := client.Do(healthReq); err == nil {
				defer hResp.Body.Close()
				var h struct {
					NasDoc bool `json:"nas_doctor"`
				}
				json.NewDecoder(hResp.Body).Decode(&h)
				if !h.NasDoc {
					writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "Response does not contain NAS Doctor signature — check URL and auth headers."})
					return
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": fmt.Sprintf("HTTP %d from %s", resp.StatusCode, baseURL+"/api/v1/status")})
		return
	}

	// Parse status response
	var st struct {
		Hostname string `json:"hostname"`
		Platform string `json:"platform"`
		Version  string `json:"version"`
		Uptime   string `json:"uptime"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "Response is not valid JSON — likely a proxy login page. Add the required auth headers."})
		return
	}
	if st.Hostname == "" && st.Platform == "" {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "Response does not look like a NAS Doctor instance — check URL and auth headers."})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":  true,
		"hostname": st.Hostname,
		"platform": st.Platform,
		"version":  st.Version,
		"uptime":   st.Uptime,
	})
}

// handleTestKubernetes tests the Kubernetes API connection.
// POST /api/v1/kubernetes/test
func (s *Server) handleTestKubernetes(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL       string `json:"url"`
		Token     string `json:"token"`
		InCluster bool   `json:"in_cluster"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	vault, err := s.storedVault()
	if err == nil {
		err = vault.restore(kubernetesSecret(&req.Token, req.URL))
	}
	if err != nil {
		writeSecretError(w, err)
		return
	}
	cfg := collector.KubeConfig{Enabled: true, URL: req.URL, Token: req.Token, InCluster: req.InCluster}
	result := collector.CollectKubernetes(cfg)
	if result == nil || !result.Connected {
		errMsg := "failed to connect"
		if result != nil && result.Error != "" {
			errMsg = result.Error
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": errMsg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":     true,
		"version":     result.Version,
		"platform":    result.Platform,
		"nodes":       len(result.Nodes),
		"pods":        len(result.Pods),
		"namespaces":  len(result.Namespaces),
		"deployments": len(result.Deployments),
	})
}

// handleTestProxmox tests the Proxmox VE API connection.
// POST /api/v1/proxmox/test
func (s *Server) handleTestProxmox(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL     string `json:"url"`
		TokenID string `json:"token_id"`
		Secret  string `json:"secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.URL == "" || req.TokenID == "" || req.Secret == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "URL, token ID, and secret are required"})
		return
	}
	vault, err := s.storedVault()
	if err == nil {
		err = vault.restore(proxmoxSecret(&req.Secret, req.URL))
	}
	if err != nil {
		writeSecretError(w, err)
		return
	}
	cfg := collector.ProxmoxConfig{Enabled: true, URL: req.URL, TokenID: req.TokenID, Secret: req.Secret}
	result := collector.CollectProxmox(cfg)
	if result == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "failed to connect"})
		return
	}
	nodeNames := make([]string, 0, len(result.Nodes))
	for _, n := range result.Nodes {
		nodeNames = append(nodeNames, n.Name)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":    true,
		"version":    result.Version,
		"cluster":    result.ClusterName,
		"nodes":      len(result.Nodes),
		"node_names": nodeNames,
		"guests":     len(result.Guests),
		"storage":    len(result.Storage),
	})
}

// handleServiceChecksPage serves the service checks HTML page.
// GET /service-checks
func (s *Server) handleServiceChecksPage(w http.ResponseWriter, r *http.Request) {
	s.servePage(w, serviceChecksPageHTML)
}

// handleParityPage serves the parity history HTML page.
// GET /parity
func (s *Server) handleParityPage(w http.ResponseWriter, r *http.Request) {
	s.servePage(w, parityPageHTML)
}

// handleDiskPage serves the disk detail HTML page.
// GET /disk/{serial}
func (s *Server) handleDiskPage(w http.ResponseWriter, r *http.Request) {
	s.servePage(w, DiskDetailPage)
}

// ---------- Internal helpers ----------

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func parseAlertID(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(chi.URLParam(r, "id"))
	if raw == "" {
		return 0, fmt.Errorf("alert id is required")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid alert id")
	}
	return id, nil
}

func parseAlertActor(r *http.Request) (string, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return "", fmt.Errorf("failed to read request body")
	}
	defer r.Body.Close()
	if len(strings.TrimSpace(string(body))) == 0 {
		return "manual", nil
	}
	var req struct {
		Actor string `json:"actor"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("invalid JSON")
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "manual"
	}
	return actor, nil
}

// latestSnapshot retrieves the most recent snapshot, preferring the in-memory
// scheduler copy and falling back to the database. Routed through
// ensureLatestSnapshot so every reader of s.latest goes through the same
// hydration path — see #305 for the class-of-bug this fixes.
func (s *Server) latestSnapshot() *internal.Snapshot {
	return s.ensureLatestSnapshot()
}
