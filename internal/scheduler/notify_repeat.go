package scheduler

import (
	"regexp"
	"strings"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// How often a webhook hears about the same problem:
//
//   - a new or worse problem is sent at the next scan
//   - a problem that stays open is repeated once a day, in one message with
//     everything else that is still open
//   - a problem that clears and comes back is sent again, unless the cooldown
//     since the last message has not passed yet
const (
	remindEvery = 24 * time.Hour
	// Scans start a few seconds early or late. Without this margin a reminder
	// could miss its scan and then move one scan later every day.
	remindMargin = 2 * time.Minute
)

// alertRoute is one webhook and the problems it should hear about.
type alertRoute struct {
	key      string
	webhook  internal.WebhookConfig
	findings []internal.Finding
	cooldown time.Duration
	reported map[string]storage.NotificationState // by notificationKey
}

// alertRoutes works out which webhook should hear about what in this scan.
// Without rules, every enabled webhook hears about every finding.
func (s *Scheduler) alertRoutes(cfg AlertingConfig, webhooks []internal.WebhookConfig, snap *internal.Snapshot) []alertRoute {
	name := func(n string) string { return strings.ToLower(strings.TrimSpace(n)) }
	defaultCooldown := time.Duration(cfg.DefaultCooldownSec) * time.Second

	var routes []alertRoute
	if len(cfg.Rules) == 0 {
		for _, wh := range webhooks {
			if wh.Enabled {
				routes = append(routes, alertRoute{
					key: "legacy:" + name(wh.Name), webhook: wh,
					findings: snap.Findings, cooldown: defaultCooldown,
				})
			}
		}
	}
	byName := make(map[string]internal.WebhookConfig, len(webhooks))
	for _, wh := range webhooks {
		byName[name(wh.Name)] = wh
	}
	for _, rule := range cfg.Rules {
		wh, ok := byName[name(rule.Webhook)]
		if !rule.Enabled || !ok || !wh.Enabled {
			continue
		}
		cooldown := time.Duration(rule.CooldownSec) * time.Second
		if cooldown <= 0 {
			cooldown = defaultCooldown
		}
		routes = append(routes, alertRoute{
			key: ruleRouteKey(rule), webhook: wh,
			findings: evaluateRule(rule, snap), cooldown: cooldown,
		})
	}

	drivesAsleep := len(snap.SMARTStandbyDevices) > 0
	for i := range routes {
		routes[i].reported = s.reportedOn(routes[i], drivesAsleep)
	}
	return routes
}

func ruleRouteKey(rule internal.NotificationRule) string {
	if rule.ID != "" {
		return "rule:" + rule.ID
	}
	// Rules saved through the API can lack an ID. Each still needs a route of
	// its own, or one rule would mark the other's problems as cleared.
	return strings.Join([]string{"rule", rule.Webhook, rule.Category, rule.Condition, rule.Target, rule.Value}, ":")
}

// reportedOn returns what a route has reported so far, after marking the
// problems that are gone from this scan as cleared.
func (s *Scheduler) reportedOn(r alertRoute, drivesAsleep bool) map[string]storage.NotificationState {
	reported, err := s.store.NotificationStates(r.key)
	if err != nil {
		s.logger.Warn("cannot tell what was already reported; reporting everything", "route", r.key, "error", err)
		return nil
	}

	open := make(map[string]bool, len(r.findings))
	for _, f := range r.findings {
		open[notificationKey(f)] = true
	}
	var gone []string
	for key, last := range reported {
		// A sleeping drive is not read, so its problems are missing from the
		// scan without being solved.
		if last.Cleared || open[key] || (drivesAsleep && needsDriveData(key)) {
			continue
		}
		last.Cleared = true
		reported[key] = last
		gone = append(gone, key)
	}
	if err := s.store.MarkNotificationsCleared(r.key, gone); err != nil {
		s.logger.Warn("failed to mark problems as cleared", "route", r.key, "error", err)
	}
	return reported
}

// toSend picks what a route should hear about now. held counts the problems
// that came back before the cooldown had passed.
func (s *Scheduler) toSend(r alertRoute, now time.Time) (send []internal.Finding, held int) {
	remindAfter := max(remindEvery, r.cooldown) - remindMargin
	remind := false
	var stillOpen []internal.Finding
	seen := make(map[string]bool, len(r.findings))

	for _, f := range r.findings {
		key := notificationKey(f)
		if seen[key] {
			continue
		}
		seen[key] = true

		fp := findingFingerprint(f)
		suppressed, _, err := s.store.IsAlertSuppressed(fp, now)
		if err != nil {
			s.logger.Warn("alert suppression check failed", "fingerprint", fp, "error", err)
		} else if suppressed {
			continue
		}

		last, known := r.reported[key]
		sinceSent := now.Sub(last.SentAt)
		switch {
		case !known, sinceSent < 0: // below zero: the clock was set back
			send = append(send, f)
		case !last.Cleared:
			stillOpen = append(stillOpen, f)
			remind = remind || sinceSent >= remindAfter
		case sinceSent >= r.cooldown:
			send = append(send, f)
		default:
			held++
		}
	}
	if remind {
		send = append(send, stillOpen...)
	}
	return send, held
}

// reading matches the live value at the end of a title, such as "at 47°C",
// "(96%)" or "(57 occurrences)". It moves from scan to scan while the problem
// stays the same.
var reading = regexp.MustCompile(`(?:` +
	` at \d+(?:/100|°c|% capacity)` +
	`| \((?:max )?\d+(?:\.\d+)?(?:°c|%|% load| errors| occurrences| min)\)` +
	`| — last success .+ ago` +
	`| — \d+ snapshots, .+` +
	`)$`)

// counted matches the two titles whose count is not a reading with a unit.
var counted = regexp.MustCompile(`^\d+ (stopped containers)$|^(k8s pod high restarts: .+) \(\d+\)$`)

// notificationKey names a problem for the repeat limits above. Unlike
// findingFingerprint it ignores readings in the title, so a drive that goes
// from 46°C to 47°C is not a new problem, and it includes the severity, so a
// warning that turns critical is.
func notificationKey(f internal.Finding) string {
	problem := f.ID
	// Findings made by a rule have an ID that names the problem. Others are
	// numbered per scan, so they go by title and drive.
	if !strings.HasPrefix(f.ID, "rule:") {
		problem = strings.ToLower(strings.TrimSpace(f.Title))
		// Service titles end in a name the user chose, which may look like a
		// reading.
		if f.Category != internal.CategoryService {
			problem = reading.ReplaceAllString(problem, "")
			problem = counted.ReplaceAllString(problem, "$1$2")
		}
		problem += "|" + strings.ToLower(strings.TrimSpace(f.RelatedDisk))
	}
	return string(f.Category) + "|" + string(f.Severity) + "|" + problem
}

// needsDriveData reports whether a problem can only be seen while its drive
// is awake.
func needsDriveData(key string) bool {
	category, problem, _ := strings.Cut(key, "|")
	_, problem, _ = strings.Cut(problem, "|")
	return category == string(internal.CategorySMART) ||
		category == string(internal.CategoryThermal) ||
		strings.HasPrefix(problem, "root cause: ") ||
		strings.HasPrefix(problem, "correlation: ")
}
