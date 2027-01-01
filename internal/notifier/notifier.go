// Package notifier handles sending alerts via webhooks and other channels.
package notifier

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
)

// Notifier dispatches alerts to configured webhook endpoints.
type Notifier struct {
	webhooks []internal.WebhookConfig
	client   *http.Client
	logger   *slog.Logger
	resultFn func(name, webhookType, status string, findingsCount int, errMsg string)
}

// New creates a Notifier with the given webhook configurations.
func New(webhooks []internal.WebhookConfig, logger *slog.Logger) *Notifier {
	return &Notifier{
		webhooks: webhooks,
		client: &http.Client{
			Timeout: 10 * time.Second,
			// Redirects are handled in deliver, which keeps the method
			// and body; net/http would turn the POST into an empty GET.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		logger: logger,
	}
}

// SetResultHook registers a callback invoked for each webhook delivery result.
func (n *Notifier) SetResultHook(fn func(name, webhookType, status string, findingsCount int, errMsg string)) {
	n.resultFn = fn
}

// NotifyFindings sends alerts for the given findings to all configured webhooks.
// This is a legacy fallback — the scheduler's rule engine should be preferred.
func (n *Notifier) NotifyFindings(findings []internal.Finding, hostname string) {
	for _, wh := range n.webhooks {
		if !wh.Enabled || len(findings) == 0 {
			continue
		}
		n.NotifyWebhook(wh, findings, hostname)
	}
}

// NotifyWebhook sends the given findings to a single webhook target, worst
// first. The caller is responsible for severity filtering.
func (n *Notifier) NotifyWebhook(wh internal.WebhookConfig, findings []internal.Finding, hostname string) error {
	if !wh.Enabled || len(findings) == 0 {
		return nil
	}
	findings = worstFirst(findings)

	var err error
	switch strings.ToLower(wh.Type) {
	case "discord":
		err = n.sendDiscord(wh, findings, hostname)
	case "slack":
		err = n.sendSlack(wh, findings, hostname)
	case "gotify":
		err = n.sendGotify(wh, findings, hostname)
	case "ntfy":
		err = n.sendNtfy(wh, findings, hostname)
	default:
		err = n.sendGeneric(wh, findings, hostname)
	}

	if err != nil {
		n.logger.Error("webhook notification failed", "name", wh.Name, "type", wh.Type, "error", err)
		n.logResult(wh, "failed", len(findings), err.Error())
		return err
	}

	n.logger.Info("webhook notification sent", "name", wh.Name, "type", wh.Type, "findings", len(findings))
	n.logResult(wh, "sent", len(findings), "")
	return nil
}

// Webhooks returns a copy of configured webhooks.
func (n *Notifier) Webhooks() []internal.WebhookConfig {
	out := make([]internal.WebhookConfig, len(n.webhooks))
	copy(out, n.webhooks)
	return out
}

func (n *Notifier) logResult(wh internal.WebhookConfig, status string, findingsCount int, errMsg string) {
	if n.resultFn == nil {
		return
	}
	n.resultFn(wh.Name, wh.Type, status, findingsCount, errMsg)
}

// ---------- Discord ----------

type discordPayload struct {
	Content string         `json:"content,omitempty"`
	Embeds  []discordEmbed `json:"embeds"`
}
type discordEmbed struct {
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Color       int            `json:"color"`
	Fields      []discordField `json:"fields,omitempty"`
	Timestamp   string         `json:"timestamp,omitempty"`
}
type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

func (n *Notifier) sendDiscord(wh internal.WebhookConfig, findings []internal.Finding, hostname string) error {
	critical, warnings, infos := countBySeverity(findings)

	embed := discordEmbed{
		Title:       fmt.Sprintf("🏥 NAS Doctor — %s", hostname),
		Description: fmt.Sprintf("Diagnostic scan complete: **%d critical**, **%d warnings**, **%d info**", critical, warnings, infos),
		Color:       discordColor(findings),
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
	}

	shown, more := firstFindings(findings, 10)
	for _, f := range shown {
		embed.Fields = append(embed.Fields, discordField{
			Name:   fmt.Sprintf("%s %s", severityEmoji(f.Severity), f.Title),
			Value:  truncate(f.Description, 200),
			Inline: false,
		})
	}
	if more != "" {
		embed.Fields = append(embed.Fields, discordField{Name: more, Value: seeAll})
	}

	payload := discordPayload{Embeds: []discordEmbed{embed}}
	return n.postJSON(wh, payload)
}

// ---------- Slack ----------

type slackPayload struct {
	Text   string       `json:"text"`
	Blocks []slackBlock `json:"blocks,omitempty"`
}
type slackBlock struct {
	Type string     `json:"type"`
	Text *slackText `json:"text,omitempty"`
}
type slackText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (n *Notifier) sendSlack(wh internal.WebhookConfig, findings []internal.Finding, hostname string) error {
	critical, warnings, infos := countBySeverity(findings)

	var blocks []slackBlock
	blocks = append(blocks, slackBlock{
		Type: "header",
		Text: &slackText{Type: "plain_text", Text: fmt.Sprintf("🏥 NAS Doctor — %s", hostname)},
	})
	blocks = append(blocks, slackBlock{
		Type: "section",
		Text: &slackText{
			Type: "mrkdwn",
			Text: fmt.Sprintf("*%d critical* | *%d warnings* | *%d info*", critical, warnings, infos),
		},
	})

	shown, more := firstFindings(findings, 8)
	for _, f := range shown {
		blocks = append(blocks, slackBlock{
			Type: "section",
			Text: &slackText{
				Type: "mrkdwn",
				Text: fmt.Sprintf("%s *%s*\n%s", severityEmoji(f.Severity), f.Title, truncate(f.Description, 200)),
			},
		})
	}
	if more != "" {
		blocks = append(blocks, slackBlock{
			Type: "section",
			Text: &slackText{Type: "mrkdwn", Text: fmt.Sprintf("*%s*\n%s", more, seeAll)},
		})
	}

	payload := slackPayload{
		Text:   fmt.Sprintf("NAS Doctor: %d critical, %d warnings on %s", critical, warnings, hostname),
		Blocks: blocks,
	}
	return n.postJSON(wh, payload)
}

// ---------- Gotify ----------

type gotifyPayload struct {
	Title    string `json:"title"`
	Message  string `json:"message"`
	Priority int    `json:"priority"`
}

func (n *Notifier) sendGotify(wh internal.WebhookConfig, findings []internal.Finding, hostname string) error {
	critical, warnings, _ := countBySeverity(findings)
	priority := 5
	if critical > 0 {
		priority = 8
	} else if warnings > 0 {
		priority = 6
	}

	var msg strings.Builder
	shown, more := firstFindings(findings, 10)
	for _, f := range shown {
		msg.WriteString(fmt.Sprintf("%s %s\n  %s\n\n", severityEmoji(f.Severity), f.Title, truncate(f.Description, 150)))
	}
	if more != "" {
		msg.WriteString(more + "\n  " + seeAll + "\n")
	}

	payload := gotifyPayload{
		Title:    fmt.Sprintf("NAS Doctor — %s", hostname),
		Message:  msg.String(),
		Priority: priority,
	}
	return n.postJSON(wh, payload)
}

// ---------- Ntfy ----------

func (n *Notifier) sendNtfy(wh internal.WebhookConfig, findings []internal.Finding, hostname string) error {
	critical, warnings, _ := countBySeverity(findings)

	priority := "default"
	if critical > 0 {
		priority = "urgent"
	} else if warnings > 0 {
		priority = "high"
	}

	var body strings.Builder
	shown, more := firstFindings(findings, 10)
	for _, f := range shown {
		body.WriteString(fmt.Sprintf("%s %s: %s\n", severityEmoji(f.Severity), f.Title, truncate(f.Description, 100)))
	}
	if more != "" {
		body.WriteString(more + ". " + seeAll + "\n")
	}

	req, err := http.NewRequest("POST", wh.URL, strings.NewReader(body.String()))
	if err != nil {
		return err
	}
	req.Header.Set("Title", fmt.Sprintf("NAS Doctor — %s: %d critical, %d warnings", hostname, critical, warnings))
	req.Header.Set("Priority", priority)
	req.Header.Set("Tags", "hospital,server")

	for k, v := range wh.Headers {
		req.Header.Set(k, v)
	}

	return n.deliver(req, "ntfy")
}

// ---------- Generic Webhook ----------

type genericPayload struct {
	Hostname  string             `json:"hostname"`
	Timestamp string             `json:"timestamp"`
	Summary   genericSummary     `json:"summary"`
	Findings  []internal.Finding `json:"findings"`
}
type genericSummary struct {
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Info     int `json:"info"`
	Total    int `json:"total"`
}

func (n *Notifier) sendGeneric(wh internal.WebhookConfig, findings []internal.Finding, hostname string) error {
	critical, warnings, infos := countBySeverity(findings)
	payload := genericPayload{
		Hostname:  hostname,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Summary: genericSummary{
			Critical: critical,
			Warning:  warnings,
			Info:     infos,
			Total:    len(findings),
		},
		Findings: findings,
	}
	return n.postJSON(wh, payload)
}

// ---------- Helpers ----------

func (n *Notifier) postJSON(wh internal.WebhookConfig, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequest("POST", wh.URL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	// Custom headers
	for k, v := range wh.Headers {
		req.Header.Set(k, v)
	}

	// HMAC signing for generic webhooks
	if wh.Secret != "" {
		mac := hmac.New(sha256.New, []byte(wh.Secret))
		mac.Write(data)
		req.Header.Set("X-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	return n.deliver(req, "webhook")
}

// deliver sends req and turns anything but a 2xx reply into an error.
//
// The error text ends up in the notification log and the container log,
// both of which are readable through the API, so it must not carry the
// webhook URL (for Discord, Slack and Gotify the URL is the credential)
// or an unbounded copy of whatever the far end answered.
//
// Redirects are handled here rather than by net/http, which replays a
// redirected POST as a body-less GET on 301/302: the service then receives
// an empty request and the delivery used to be logged as sent. A redirect
// that stays on the same host (http to https, a moved path) is followed
// with the original method and body. One that points at another host is
// reported instead, since the request may carry credentials meant for the
// first host only.
func (n *Notifier) deliver(req *http.Request, label string) error {
	for hop := 0; ; hop++ {
		resp, err := n.client.Do(req)
		if err != nil {
			return redactURLError(err)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			next, rerr := redirectedRequest(req, resp)
			io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
			resp.Body.Close()
			if rerr != nil {
				return fmt.Errorf("%s returned %d (redirect): %w", label, resp.StatusCode, rerr)
			}
			if hop >= maxWebhookRedirects {
				return fmt.Errorf("%s redirected more than %d times", label, maxWebhookRedirects)
			}
			req = next
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
			return fmt.Errorf("%s returned %d: %s", label, resp.StatusCode, summarizeBody(body))
		}
		return nil
	}
}

const maxWebhookRedirects = 3

// sameWebhookHost reports whether a redirect stays with the same service:
// the same host name and port, or the same host name moving from http to
// https on the default ports.
func sameWebhookHost(from, to *url.URL) bool {
	if !strings.EqualFold(from.Hostname(), to.Hostname()) {
		return false
	}
	if from.Port() == to.Port() && from.Scheme == to.Scheme {
		return true
	}
	defaultPort := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	if from.Scheme == to.Scheme {
		return defaultPort(from) == defaultPort(to)
	}
	return from.Scheme == "http" && to.Scheme == "https" && defaultPort(from) == "80" && defaultPort(to) == "443"
}

// redirectedRequest builds the request to send after a redirect response,
// keeping the method, headers and body. It refuses redirects that cannot
// be followed safely or faithfully.
func redirectedRequest(req *http.Request, resp *http.Response) (*http.Request, error) {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		// 303 See Other asks for a GET of a different resource; that is
		// not a delivery.
		return nil, errors.New("update the URL to the final address")
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return nil, errors.New("no Location header")
	}
	target, err := req.URL.Parse(loc)
	if err != nil {
		return nil, errors.New("unparseable Location header")
	}
	if req.URL.Scheme == "https" && target.Scheme != "https" {
		return nil, errors.New("it downgrades from https to http")
	}
	if !sameWebhookHost(req.URL, target) {
		return nil, fmt.Errorf("it points at a different host (%s); update the URL to the final address", target.Host)
	}
	if req.GetBody == nil {
		return nil, errors.New("the request body cannot be replayed")
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, errors.New("the request body cannot be replayed")
	}
	next := req.Clone(req.Context())
	next.URL = target
	next.Host = ""
	next.Body = body
	return next, nil
}

const (
	maxErrorBodyBytes = 2048
	maxErrorBodyChars = 200
)

// summarizeBody collapses whitespace in an error response and truncates it.
func summarizeBody(body []byte) string {
	text := strings.Join(strings.Fields(string(body)), " ")
	if len(text) > maxErrorBodyChars {
		text = text[:maxErrorBodyChars] + "…"
	}
	return text
}

// redactURLError drops the request URL from a transport error. *url.Error
// formats as `Post "https://host/secret-path": cause`; only the operation
// and the cause are kept.
func redactURLError(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s request failed: %w", strings.ToLower(uerr.Op), uerr.Err)
	}
	return err
}

// seeAll follows the line that says how many findings did not fit.
const seeAll = "Open NAS Doctor to see them all."

// firstFindings returns as many findings as fit in a message and, if there are
// more, a line saying how many were left out, such as
// "…and 26 more (3 critical, 23 info)".
func firstFindings(findings []internal.Finding, limit int) (shown []internal.Finding, more string) {
	if len(findings) <= limit {
		return findings, ""
	}
	rest := findings[limit:]
	critical, warnings, infos := countBySeverity(rest)
	var parts []string
	if critical > 0 {
		parts = append(parts, fmt.Sprintf("%d critical", critical))
	}
	if warnings == 1 {
		parts = append(parts, "1 warning")
	} else if warnings > 1 {
		parts = append(parts, fmt.Sprintf("%d warnings", warnings))
	}
	if infos > 0 {
		parts = append(parts, fmt.Sprintf("%d info", infos))
	}
	more = fmt.Sprintf("…and %d more", len(rest))
	if len(parts) > 0 {
		more += " (" + strings.Join(parts, ", ") + ")"
	}
	return findings[:limit], more
}

// worstFirst returns the findings in order of severity, leaving the caller's
// slice alone. Messages have room for the first few only.
func worstFirst(findings []internal.Finding) []internal.Finding {
	rank := map[internal.Severity]int{
		internal.SeverityCritical: 3,
		internal.SeverityWarning:  2,
		internal.SeverityInfo:     1,
	}
	sorted := append([]internal.Finding(nil), findings...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return rank[sorted[i].Severity] > rank[sorted[j].Severity]
	})
	return sorted
}

func countBySeverity(findings []internal.Finding) (critical, warnings, infos int) {
	for _, f := range findings {
		switch f.Severity {
		case internal.SeverityCritical:
			critical++
		case internal.SeverityWarning:
			warnings++
		case internal.SeverityInfo:
			infos++
		}
	}
	return
}

func severityEmoji(s internal.Severity) string {
	switch s {
	case internal.SeverityCritical:
		return "🔴"
	case internal.SeverityWarning:
		return "🟡"
	case internal.SeverityInfo:
		return "🔵"
	default:
		return "⚪"
	}
}

func discordColor(findings []internal.Finding) int {
	for _, f := range findings {
		if f.Severity == internal.SeverityCritical {
			return 0xDC2626 // red
		}
	}
	for _, f := range findings {
		if f.Severity == internal.SeverityWarning {
			return 0xD97706 // amber
		}
	}
	return 0x16A34A // green
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}
