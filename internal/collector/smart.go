package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
)

// SMARTConfig controls SMART-collector behaviour that may need to change
// based on user preference. See issue #198 for the v0.9.5 default shift.
type SMARTConfig struct {
	// WakeDrives, when true, instructs smartctl to read SMART attributes
	// even on spun-down drives — the v0.9.4 and earlier behaviour. When
	// false (the new default), smartctl is invoked with `-n standby`,
	// which causes it to skip (exit 2) any drive currently in standby.
	// Users who prefer every-cycle SMART reads can opt back in via the
	// Settings → Advanced UI.
	WakeDrives bool
}

// errDriveInStandby is returned by readSMARTDevice when smartctl reported
// that the target drive is spun down and therefore no SMART data was read.
// The SMART collector treats this as "skip silently" rather than an error
// that should create a history row or surface in logs.
var errDriveInStandby = errors.New("drive in standby; skipped SMART read")

// errDriveUnsupported is returned by readSMARTDevice when smartctl
// reported the target device cannot be read over SMART — classic
// example is an Unraid boot flash at /dev/sda presenting as
// "Unknown USB bridge", but also applies to other SMART-incapable
// devices. The collector distinguishes this from a real failure so
// the cycle summary log doesn't categorise benign non-SMART devices
// as failed drives (issue #206).
var errDriveUnsupported = errors.New("device does not support SMART")

// ErrNoDrives is returned when the server does not list a single drive, which
// on a NAS means that the container can't see them.
var ErrNoDrives = errors.New("no drives discovered")

// collectSMART asks every drive for its SMART data. The list also has the
// drives that could not be read. Those have Unread set and carry only what the
// kernel knows about them. The second value names the drives that were asleep.
func collectSMART(cfg SMARTConfig, logger *slog.Logger) ([]internal.SMARTInfo, []string, error) {
	startedAt := time.Now()
	devices := discoverDrives()
	if len(devices) == 0 {
		// Fallback: try smartctl --scan. (The --scan subcommand does not
		// itself wake drives; it just enumerates what's attached, so no
		// standby flag needed here.)
		out, _ := execCmd("smartctl", "--scan")
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 1 && strings.HasPrefix(fields[0], "/dev/") {
				devices = append(devices, fields[0])
			}
		}
	}
	if len(devices) == 0 {
		// Emit the summary even for the no-drive edge case so operators
		// see a consistent per-cycle line in the logs (issue #203).
		if logger != nil {
			logger.Info("SMART collection complete",
				"total", 0,
				"active", 0,
				"standby", 0,
				"failed", 0,
				"duration", time.Since(startedAt).Round(time.Millisecond).String(),
			)
		}
		return nil, nil, ErrNoDrives
	}

	var drives []internal.SMARTInfo
	var standbyDevices []string
	var lastErr error
	var active, failed, unsupported int
	for _, dev := range devices {
		info, err := readSMARTDevice(dev, cfg.WakeDrives)
		switch {
		case err == nil:
			drives = append(drives, info)
			active++
		case errors.Is(err, errDriveInStandby):
			// Expected when `-n standby` is in effect and the drive
			// is spun down. Not an error; no history row created.
			// Emit an INFO log so operators can see per-cycle which
			// drives were skipped for standby (issue #202).
			if logger != nil {
				logger.Info("skipped SMART read: drive in standby", "device", dev)
			}
			drives = append(drives, unreadDrive(dev, err))
			// Issue #238: surface the standby device to the caller
			// so the scheduler's StaleSMARTChecker can evaluate its
			// age against Settings.SMART.MaxAgeDays.
			standbyDevices = append(standbyDevices, dev)
		case errors.Is(err, errDriveUnsupported):
			// Classic cause: /dev/sda on Unraid is the boot flash
			// and presents as "Unknown USB bridge". Not a failure
			// — just a device that cannot expose SMART. Categorised
			// separately from `failed` so the summary log doesn't
			// alarm operators about a drive that isn't a drive
			// (issue #206). Per-drive INFO log mirrors the standby
			// pattern from #202 so operators can see which device
			// was skipped and why without cross-referencing
			// discoverDrives() output.
			if logger != nil {
				logger.Info("skipped SMART read: unsupported device",
					"device", dev,
					"reason", err.Error(),
				)
			}
			unsupported++
		default:
			if logger != nil {
				logger.Warn("SMART read failed", "device", dev, "reason", err.Error())
			}
			drives = append(drives, unreadDrive(dev, err))
			lastErr = err
			failed++
		}
	}

	// Per-cycle INFO summary (issue #203 + #206). Each drive is counted
	// once, so
	//   total = active + standby + unsupported + failed.
	// Emit this before any error-return paths below so the summary fires
	// even when the cycle ultimately fails.
	if logger != nil {
		logger.Info("SMART collection complete",
			"total", len(devices),
			"active", active,
			"standby", len(standbyDevices),
			"unsupported", unsupported,
			"failed", failed,
			"duration", time.Since(startedAt).Round(time.Millisecond).String(),
		)
	}

	// If every discovered drive is in standby / unsupported and nothing
	// else failed, that's a legitimate outcome (all disks asleep or the
	// only thing discovered was an Unraid boot flash), not an error.
	if active == 0 && lastErr != nil {
		return drives, standbyDevices, fmt.Errorf("all %d drives failed SMART read (%d failed, %d standby, %d unsupported), last error: %w", len(devices), failed, len(standbyDevices), unsupported, lastErr)
	}
	return drives, standbyDevices, nil
}

// driveError says why a drive could not be read: one of the Drive... states
// and, where there is one, smartctl's reason.
type driveError struct {
	state, reason string
}

func (e *driveError) Error() string { return e.reason }

// unreadable tells a drive that does not answer from one that NAS Doctor was
// not allowed to ask.
func unreadable(device, reason string) error {
	state := internal.DriveNoAnswer
	switch {
	case reason == "":
		reason = "smartctl could not identify it"
	case strings.Contains(reason, "Permission denied"), strings.Contains(reason, "Operation not permitted"):
		state = internal.DriveNoAccess
	case strings.Contains(reason, "No such device") && !inKernel(device):
		// /dev in the container can still have an entry for a drive that is
		// no longer there.
		state = internal.DriveMissing
	}
	return &driveError{state, reason}
}

// unreadDrive describes a drive that could not be read. The kernel still knows
// which drive it is, without having to ask or wake it.
func unreadDrive(device string, err error) internal.SMARTInfo {
	// Output that makes no sense is smartctl's fault, not the drive's.
	unread := internal.UnreadDrive{State: internal.DriveNoAccess, Reason: err.Error()}
	var failure *driveError
	if errors.Is(err, errDriveInStandby) {
		unread = internal.UnreadDrive{State: internal.DriveAsleep}
	} else if errors.As(err, &failure) {
		unread = internal.UnreadDrive{State: failure.state, Reason: failure.reason}
	}
	return internal.SMARTInfo{
		Device:    device,
		Serial:    kernelSerial(device),
		ArraySlot: resolveArraySlot(device),
		USB:       onUSB(device),
		Unread:    &unread,
	}
}

// sysBlock is where the kernel describes the drives it has. Tests point it
// elsewhere.
var sysBlock = "/sys/block"

func inKernel(device string) bool {
	_, err := os.Lstat(filepath.Join(sysBlock, filepath.Base(device)))
	return err == nil
}

// onUSB reports whether a drive is connected over USB. Those come and go.
func onUSB(device string) bool {
	path, err := os.Readlink(filepath.Join(sysBlock, filepath.Base(device)))
	return err == nil && strings.Contains(path, "/usb")
}

// kernelSerial returns the serial number the kernel noted when the drive was
// attached.
func kernelSerial(device string) string {
	dir := filepath.Join(sysBlock, filepath.Base(device), "device")
	serial, err := os.ReadFile(filepath.Join(dir, "serial")) // NVMe
	if err != nil {
		serial, err = os.ReadFile(filepath.Join(dir, "vpd_pg80")) // SATA and SAS
		if err != nil || len(serial) < 4 {
			return ""
		}
		serial = serial[4:] // after the header
	}
	return strings.Trim(string(serial), " \x00\n")
}

// CollectSMARTForced reads SMART for exactly the supplied devices,
// WITHOUT the `-n standby` guard. Returns results in the same shape
// as collectSMART's normal path. Used by the scheduler's
// StaleSMARTChecker (issue #238) to force-wake drives whose last
// SMART read is older than Settings.SMART.MaxAgeDays.
//
// A per-device INFO log ("force-read SMART") fires on each invocation
// so operators can distinguish these reads from normal scan-cycle
// reads and from standby skips.
//
// Errors from individual devices are logged at WARN and collected into
// the returned error chain via errors.Join. Every device is returned in
// the results slice regardless of peer failures — this is the "one-drive
// failure doesn't block others" requirement. The ones that could not be
// read have Unread set.
func CollectSMARTForced(devices []string, logger *slog.Logger) ([]internal.SMARTInfo, error) {
	if len(devices) == 0 {
		return nil, nil
	}
	var results []internal.SMARTInfo
	var errs []error
	for _, dev := range devices {
		if logger != nil {
			logger.Info("force-read SMART", "device", dev)
		}
		info, err := readSMARTDevice(dev, true /* wakeDrives: force read */)
		if err != nil {
			if logger != nil {
				logger.Warn("force-read SMART failed", "device", dev, "error", err)
			}
			errs = append(errs, fmt.Errorf("%s: %w", dev, err))
			info = unreadDrive(dev, err)
		}
		results = append(results, info)
	}
	return results, errors.Join(errs...)
}

// discoverDrives lists the drives in /dev. Tests put simulated drives here.
var discoverDrives = func() []string {
	var drives []string

	// Discover /dev/sd* drives (Linux SCSI/SATA)
	matches, _ := filepath.Glob("/dev/sd[a-z]")
	drives = append(drives, matches...)
	// Multi-letter (sdaa, sdab, etc.)
	matches2, _ := filepath.Glob("/dev/sd[a-z][a-z]")
	drives = append(drives, matches2...)

	// Discover /dev/da* drives (FreeBSD SCSI/SAS — TrueNAS CORE)
	daMatches, _ := filepath.Glob("/dev/da[0-9]")
	drives = append(drives, daMatches...)
	daMatches2, _ := filepath.Glob("/dev/da[0-9][0-9]")
	drives = append(drives, daMatches2...)

	// Discover /dev/ada* drives (FreeBSD ATA — TrueNAS CORE)
	adaMatches, _ := filepath.Glob("/dev/ada[0-9]")
	drives = append(drives, adaMatches...)
	adaMatches2, _ := filepath.Glob("/dev/ada[0-9][0-9]")
	drives = append(drives, adaMatches2...)

	// Synology: /dev/sata* devices (maps to internal bays)
	sataMatches, _ := filepath.Glob("/dev/sata[0-9]")
	drives = append(drives, sataMatches...)
	sataMatches2, _ := filepath.Glob("/dev/sata[0-9][0-9]")
	drives = append(drives, sataMatches2...)

	// Discover NVMe drives
	nvmeMatches, _ := filepath.Glob("/dev/nvme[0-9]n1")
	drives = append(drives, nvmeMatches...)
	nvmeMatches2, _ := filepath.Glob("/dev/nvme[0-9][0-9]n1")
	drives = append(drives, nvmeMatches2...)

	return drives
}

// readSMARTDevice uses `smartctl --json` for reliable parsing.
// Note: smartctl returns non-zero exit codes even on success (bit-masked status).
// We check the output content instead of relying on the exit code.
//
// When wakeDrives is false (the v0.9.5+ default), each smartctl invocation
// is prefixed with `-n standby` so spun-down drives are not woken by the
// scan cycle. If smartctl reports the drive is in standby, this function
// returns errDriveInStandby, which the caller (collectSMART) treats as a
// silent skip rather than a collection failure.
//
// The info it returns without an error always has a model or a serial number.
func readSMARTDevice(device string, wakeDrives bool) (internal.SMARTInfo, error) {
	info := internal.SMARTInfo{Device: device}
	identified := func(d internal.SMARTInfo) bool { return d.Model != "" || d.Serial != "" }

	// run calls smartctl, prefixing `-n standby` when the user has not
	// opted into waking spun-down drives. An error means that there is no
	// point in trying this drive another way.
	run := func(args ...string) (string, error) {
		if wakeDrives {
			return runSmartctl(args...)
		}
		// Order matters less than presence, but we keep -n standby at the
		// front so it's visible to anyone grepping the argv of a running
		// smartctl.
		out, err := runSmartctl(append([]string{"-n", "standby"}, args...)...)
		if err == nil && looksLikeStandbyOutput(out) {
			return out, errDriveInStandby
		}
		if err != nil || !strings.Contains(out, "Device is in SLEEP mode") {
			return out, err
		}
		// smartctl also says SLEEP when the drive did not say how awake it
		// is. Some USB adapters do that whenever their drive sleeps.
		if onUSB(device) {
			return out, errDriveInStandby
		}
		// Other drives always say so, unless they are dead or NAS Doctor
		// lacks a permission. Asking without the check tells these apart
		// and wakes no one. Adding "o" to the JSON includes the plain
		// output, which has the reason.
		again := slices.Clone(args)
		if i := slices.Index(again, "--json=c"); i >= 0 {
			again[i] = "--json=co"
		}
		return runSmartctl(again...)
	}

	// Try JSON output first (smartctl 7.0+)
	out, err := run("--json=c", "-a", device)
	if err != nil {
		return info, err
	}
	// Only short-circuit into parseSMARTJSON when the initial probe
	// actually got SMART data. needsSATFallback catches both the
	// classic "Unknown USB bridge" / "Please specify device type"
	// envelope (issue #206) AND the Synology DS918+ case where
	// smartctl 7.x's auto-detect lands on SCSI mode and the JSON
	// messages array carries "SMART support is: Unavailable" /
	// "device lacks SMART capability" (issue #298). Without this
	// check the parse succeeds but yields an empty SMARTInfo, which
	// collectSMART then mis-categorises as `failed`.
	if strings.Contains(out, "json_format_version") && !needsSATFallback(out) {
		parsed, err := parseSMARTJSON(device, out)
		if err != nil || identified(parsed) {
			return parsed, err
		}
		if reason := failureReason(out); reason != "" {
			return info, unreadable(device, reason)
		}
		// The plain output below says more.
	}

	// Fallback: try with SCSI-to-ATA translation (needed for some Synology/QNAP bays)
	unknownBridge := strings.Contains(out, "Unknown USB bridge") || strings.Contains(out, "Please specify device type")
	if needsSATFallback(out) {
		for _, devType := range []string{"sat", "auto", "scsi"} {
			out2, err := run("--json=c", "-a", "-d", devType, device)
			if err != nil {
				return info, err
			}
			if !strings.Contains(out2, "json_format_version") || needsSATFallback(out2) {
				continue
			}
			parsed, err := parseSMARTJSON(device, out2)
			if err != nil || identified(parsed) {
				return parsed, err
			}
			if reason := failureReason(out2); reason != "" && !unknownBridge {
				return info, unreadable(device, reason)
			}
		}
	}

	// Check for USB bridge / unsupported device
	if unknownBridge {
		return info, fmt.Errorf("%w: %s (USB bridge / requires -d option)", errDriveUnsupported, device)
	}

	// Fallback to text parsing
	out, err = run("-a", device)
	if err != nil {
		return info, err
	}
	if out == "" {
		return info, &driveError{internal.DriveNoAccess, "smartctl printed nothing"}
	}

	// Text-mode SAT retry. The JSON retry loop above always passes
	// `--json=c`, so on smartctl 6.x (which DSM 7 still ships — the
	// reporter's DS918+ has 6.5) it returns "UNRECOGNIZED OPTION"
	// for every device-type and the loop exits empty. Cover that
	// path here: when the bare `smartctl -a /dev/...` output looks
	// like a SAT-fallback case (SCSI auto-detect on a SATA drive,
	// USB bridge without -d, etc.), retry text-mode without JSON
	// and parse the first response that yields a usable model or
	// serial. Matches the behaviour the README already advertises:
	//
	//   "NAS Doctor automatically tries SCSI-to-ATA translation
	//    (--device=sat) as a fallback"
	//
	// — without this loop the README's claim wasn't true on
	// smartctl 6.x systems (issue #298).
	if needsSATFallback(out) {
		for _, devType := range []string{"sat", "auto", "scsi"} {
			out2, err := run("-a", "-d", devType, device)
			if err != nil {
				return info, err
			}
			if out2 == "" || needsSATFallback(out2) {
				continue
			}
			if parsed := parseSMARTText(device, out2); identified(parsed) {
				return parsed, nil
			}
		}
	}

	if strings.Contains(out, "Unknown USB bridge") || strings.Contains(out, "Please specify device type") {
		return info, fmt.Errorf("%w: %s (USB bridge / requires -d option)", errDriveUnsupported, device)
	}
	if parsed := parseSMARTText(device, out); identified(parsed) {
		return parsed, nil
	}
	return info, unreadable(device, failureReason(out))
}

// runSmartctl returns what smartctl printed. Its exit code is ignored because
// it is a set of flags that is often non-zero after a successful read.
func runSmartctl(args ...string) (string, error) {
	out, err := execCmd("smartctl", args...)
	switch {
	case errors.Is(err, errTimedOut):
		return out, &driveError{internal.DriveNoAnswer, fmt.Sprintf("no answer within %.0f seconds", defaultExecTimeout.Seconds())}
	case errors.Is(err, exec.ErrNotFound):
		return out, &driveError{internal.DriveNoAccess, "smartctl is not installed"}
	}
	return out, nil
}

// failureLine matches the lines in which smartctl gives up on a drive:
//
//	Smartctl open device: /dev/sdc [SAT] failed: No such device
//	Read Device Identity failed: Input/output error
//	Standard Inquiry (36 bytes) failed [Input/output error]
//	Read NVMe Identify Controller failed: NVME_IOCTL_ADMIN_CMD: Permission denied
var failureLine = regexp.MustCompile(` failed(?:: | \[)(?:[A-Z_]+: )?([^"\]\\\n]+)`)

// failureReason returns smartctl's reason for not reading a drive, like
// "Input/output error", or "" when the output has none.
func failureReason(out string) string {
	if m := failureLine.FindStringSubmatch(out); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// needsSATFallback returns true when smartctl's output indicates the
// device responded but couldn't be queried via the auto-detected
// device type. The cure is the same in every case: retry with an
// explicit `-d sat` / `-d auto` / `-d scsi`. Centralising the trigger
// strings here keeps the two retry sites (JSON and text) in lockstep
// and prevents the issue #298 class of bug — where a new "I can't
// reach this drive without help" smartctl phrase landed in only one
// of the two retry triggers.
//
// Coverage:
//   - "Unknown USB bridge" / "Please specify device type" — USB
//     enclosures and Unraid boot flash (#206).
//   - "INQUIRY failed" / "unable to detect device" — some HBAs.
//   - "device lacks SMART capability" — smartctl 6.x text-mode
//     output for the Synology DS918+ SCSI auto-detect case (#298).
//     The full smartctl line is "SMART support is:     Unavailable -
//     device lacks SMART capability." but only the trailing phrase
//     is tested here, both because smartctl emits variable whitespace
//     between fields and because "device lacks SMART capability" is
//     the unique-to-smartctl substring; "Unavailable" alone could
//     appear in user data, while the trailing phrase cannot.
//   - `"smart_support":{"available":false}` — smartctl 7.x JSON-mode
//     equivalent of the same condition. The bundled smartctl in
//     the nas-doctor Docker image is 7.4, which emits this JSON key
//     on the same DS918+ controller-topology where 6.x emits the
//     "device lacks SMART capability" text (#298). The substring is
//     specific enough that false positives on user data are
//     implausible — JSON keys with this exact byte sequence appear
//     only in smartctl envelopes.
//   - empty output — connection-level failure or smartctl crash.
//
// All matches are substring matches against the raw output. The
// substrings are specific enough to smartctl's diagnostic messages
// that false positives on user data (model names, serials) are
// implausible.
func needsSATFallback(out string) bool {
	if out == "" {
		return true
	}
	return strings.Contains(out, "Unknown USB bridge") ||
		strings.Contains(out, "Please specify device type") ||
		strings.Contains(out, "INQUIRY failed") ||
		strings.Contains(out, "unable to detect device") ||
		strings.Contains(out, "device lacks SMART capability") ||
		strings.Contains(out, `"smart_support":{"available":false}`)
}

// standbyLine matches every way smartctl says that it skipped a spun-down
// drive: "STANDBY", "STANDBY_Y" and "STANDBY (OS)" for SATA, "STANDBY BY
// TIMER", "STANDBY_Y BY COMMAND" and "LOW POWER" for SAS.
var standbyLine = regexp.MustCompile(`STANDBY[A-Z_ ()]* mode|Device is in LOW POWER mode`)

// looksLikeStandbyOutput returns true when smartctl's output indicates the
// target drive is spun down and was therefore skipped under `-n standby`.
// Covers both the banner ("Device is in STANDBY mode, exit(2)"), which the
// JSON output has among its messages, and a response where power_mode carries
// STANDBY without the json_format_version header that accompanies a full SMART
// read.
func looksLikeStandbyOutput(out string) bool {
	if out == "" {
		return false
	}
	if standbyLine.MatchString(out) || strings.Contains(out, "in standby mode") {
		return true
	}
	// JSON-mode marker: smartctl emits a small envelope with power_mode
	// set to STANDBY and no attribute table. Be conservative and require
	// the absence of json_format_version (which only appears in a full
	// read) so we don't mis-classify a model name containing "STANDBY".
	if strings.Contains(out, `"power_mode"`) &&
		strings.Contains(strings.ToUpper(out), "STANDBY") &&
		!strings.Contains(out, "json_format_version") {
		return true
	}
	return false
}

type smartctlJSON struct {
	// Smartctl envelope carries invocation metadata and error messages.
	// Present on every smartctl 7.x JSON response, even on error outputs
	// (smartctl --json=c emits the envelope before any device-specific
	// data, so we can reliably check it to distinguish a "valid JSON but
	// the drive doesn't expose SMART" case from a genuine read).
	Smartctl struct {
		ExitStatus int `json:"exit_status"`
		Messages   []struct {
			String   string `json:"string"`
			Severity string `json:"severity"`
		} `json:"messages"`
	} `json:"smartctl"`
	ModelName    string `json:"model_name"`
	SerialNumber string `json:"serial_number"`
	FirmwareVer  string `json:"firmware_version"`
	UserCapacity struct {
		Bytes int64 `json:"bytes"`
	} `json:"user_capacity"`
	SmartStatus struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	Temperature struct {
		Current int `json:"current"`
	} `json:"temperature"`
	PowerOnTime struct {
		Hours int64 `json:"hours"`
	} `json:"power_on_time"`
	ATASmartAttributes struct {
		Table []struct {
			ID    int    `json:"id"`
			Name  string `json:"name"`
			Value int    `json:"value"`
			Worst int    `json:"worst"`
			Raw   struct {
				Value int64  `json:"value"`
				Str   string `json:"string"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
	RotationRate int `json:"rotation_rate"`
	FormFactor   struct {
		Name string `json:"name"`
	} `json:"form_factor"`
}

// decodeCommandTimeout normalizes SMART attribute 188 (Command_Timeout).
// Seagate — and some other vendors — pack three 16-bit sub-counters into the
// 48-bit raw value, so a drive that saw a single timeout reports
// 0x0001_0001_0001 = 4295032833. Surfacing that raw decimal produced a false
// "4.2 billion command timeouts — drive or controller failing" CRITICAL
// (issue #330). A real Command_Timeout count is small (the analyzer's top tier
// starts at 100), so any value that cannot fit in 16 bits is treated as the
// packed form and decoded to the largest of its three sub-counters — the worst
// bucket. That yields 1 for the 0x100010001 case, can never under-report a
// genuine elevated count, and is bounded to <= 65535, killing the absurd
// reading. Plain values that already fit in 16 bits pass through unchanged, and
// this is vendor-agnostic (keyed on the value shape, not a model-string match).
func decodeCommandTimeout(raw int64) int64 {
	if raw <= 0xFFFF {
		return raw
	}
	worst := raw & 0xFFFF
	if w := (raw >> 16) & 0xFFFF; w > worst {
		worst = w
	}
	if w := (raw >> 32) & 0xFFFF; w > worst {
		worst = w
	}
	return worst
}

func parseSMARTJSON(device, out string) (internal.SMARTInfo, error) {
	info := internal.SMARTInfo{Device: device}

	// smartctl JSON output may have trailing newlines or extra content after the JSON object.
	// Find the JSON boundaries.
	start := strings.Index(out, "{")
	if start < 0 {
		return info, fmt.Errorf("no JSON object found in smartctl output for %s", device)
	}
	// Find matching closing brace
	depth := 0
	end := -1
	for i := start; i < len(out); i++ {
		if out[i] == '{' {
			depth++
		} else if out[i] == '}' {
			depth--
			if depth == 0 {
				end = i + 1
				break
			}
		}
	}
	if end < 0 {
		return info, fmt.Errorf("incomplete JSON in smartctl output for %s", device)
	}
	jsonStr := out[start:end]

	var data smartctlJSON
	if err := json.Unmarshal([]byte(jsonStr), &data); err != nil {
		return info, fmt.Errorf("JSON parse error for %s: %w", device, err)
	}

	// Classic cause (issue #206): on Unraid, /dev/sda is the boot flash
	// and smartctl --json=c returns a JSON envelope whose smartctl.messages
	// array carries the "Unknown USB bridge" error — NOT a text-mode error
	// we'd catch in readSMARTDevice's fallback paths. Without this check,
	// we'd parse the JSON successfully but get an empty info{} struct
	// (ModelName=="" && SerialNumber==""), which collectSMART then
	// categorises as `failed` via the empty-model short-circuit. The rc1
	// of v0.9.7 added the collector-layer errDriveUnsupported branch but
	// missed THIS path, so /dev/sda still landed in `failed`. Return
	// errDriveUnsupported here so the caller routes this through the
	// unsupported counter and emits the per-drive INFO log.
	for _, msg := range data.Smartctl.Messages {
		if strings.Contains(msg.String, "Unknown USB bridge") || strings.Contains(msg.String, "Please specify device type") {
			return info, fmt.Errorf("%w: %s (smartctl.messages: %s)", errDriveUnsupported, device, msg.String)
		}
	}

	info.Model = data.ModelName
	info.Serial = data.SerialNumber
	info.Firmware = data.FirmwareVer
	// Default to true if smart_status is not present in JSON output (some platforms
	// like Synology DSM omit it). A drive without explicit failure is assumed healthy.
	info.HealthPassed = true
	if data.SmartStatus.Passed == false {
		// Only mark as failed if smartctl explicitly included smart_status in the JSON.
		// Check if the JSON actually contained the key by looking for it in the raw string.
		if strings.Contains(jsonStr, "\"smart_status\"") {
			info.HealthPassed = false
		}
	}
	info.Temperature = data.Temperature.Current
	info.PowerOnHours = data.PowerOnTime.Hours
	info.SizeGB = float64(data.UserCapacity.Bytes) / (1024 * 1024 * 1024)
	// Mark data as available if we got meaningful attributes (a powered drive
	// always has temperature > 0 or power-on hours > 0)
	info.DataAvailable = info.Temperature > 0 || info.PowerOnHours > 0 ||
		strings.Contains(jsonStr, "\"ata_smart_attributes\"") ||
		strings.Contains(jsonStr, "\"nvme_smart_health_information_log\"")

	// Determine disk type
	if strings.Contains(device, "nvme") {
		info.DiskType = "nvme"
	} else if data.RotationRate == 0 {
		info.DiskType = "ssd"
	} else {
		info.DiskType = "hdd"
	}

	// Parse SMART attributes
	for _, attr := range data.ATASmartAttributes.Table {
		switch attr.ID {
		case 5:
			info.Reallocated = attr.Raw.Value
		case 187:
			// Reported Uncorrectable - use as fallback for reallocated
		case 188:
			info.CommandTimeout = decodeCommandTimeout(attr.Raw.Value)
		case 194:
			info.Temperature = int(attr.Raw.Value & 0xFF) // lower byte is current temp
		case 196:
			// Reallocation Event Count
		case 197:
			info.Pending = attr.Raw.Value
		case 198:
			info.Offline = attr.Raw.Value
		case 199:
			info.UDMACRC = attr.Raw.Value
		case 10:
			info.SpinRetry = attr.Raw.Value
		case 1:
			info.RawReadError = attr.Raw.Value
		case 7:
			info.SeekError = attr.Raw.Value
		}
	}

	// ATA port mapping
	info.ATAPort = resolveATAPort(device)
	info.ArraySlot = resolveArraySlot(device)
	info.USB = onUSB(device)

	return info, nil
}

func parseSMARTText(device, out string) internal.SMARTInfo {
	info := internal.SMARTInfo{Device: device}

	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)

		// Device info
		if strings.HasPrefix(line, "Device Model:") || strings.HasPrefix(line, "Model Number:") {
			info.Model = extractValue(line)
		}
		if strings.HasPrefix(line, "Serial Number:") {
			info.Serial = extractValue(line)
		}
		if strings.HasPrefix(line, "Firmware Version:") {
			info.Firmware = extractValue(line)
		}
		// Only match the overall-health self-assessment line, not arbitrary lines
		// that may contain "FAILED" in attribute thresholds or other contexts.
		// Typical format: "SMART overall-health self-assessment test result: PASSED"
		if strings.Contains(line, "self-assessment") || strings.Contains(line, "overall-health") || strings.Contains(line, "SMART Health Status") {
			if strings.Contains(line, "PASSED") || strings.Contains(line, "OK") {
				info.HealthPassed = true
			} else if strings.Contains(line, "FAILED") {
				info.HealthPassed = false
			}
		}

		// Parse attribute lines (ID# ATTRIBUTE_NAME FLAGS VALUE WORST THRESH TYPE UPDATED RAW)
		fields := strings.Fields(line)
		if len(fields) >= 10 {
			id, err := strconv.Atoi(fields[0])
			if err != nil {
				continue
			}
			rawVal, _ := strconv.ParseInt(fields[9], 10, 64)

			switch id {
			case 5:
				info.Reallocated = rawVal
			case 9:
				info.PowerOnHours = rawVal
			case 10:
				info.SpinRetry = rawVal
			case 188:
				info.CommandTimeout = decodeCommandTimeout(rawVal)
			case 194:
				info.Temperature = int(rawVal)
			case 197:
				info.Pending = rawVal
			case 198:
				info.Offline = rawVal
			case 199:
				info.UDMACRC = rawVal
			case 1:
				info.RawReadError = rawVal
			case 7:
				info.SeekError = rawVal
			}
		}
	}

	if strings.Contains(device, "nvme") {
		info.DiskType = "nvme"
	} else {
		info.DiskType = "hdd" // default; hard to detect SSD from text
	}

	info.ATAPort = resolveATAPort(device)
	info.ArraySlot = resolveArraySlot(device)
	info.USB = onUSB(device)

	return info
}

func extractValue(line string) string {
	parts := strings.SplitN(line, ":", 2)
	if len(parts) == 2 {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

// resolveATAPort maps /dev/sdX to its SATA/ATA port via sysfs.
func resolveATAPort(device string) string {
	devName := filepath.Base(device)
	link, err := os.Readlink(fmt.Sprintf("/sys/block/%s/device", devName))
	if err != nil {
		return ""
	}
	// Link looks like: ../../../0:0:0:0 or points through ataX
	parts := strings.Split(link, "/")
	for _, p := range parts {
		if strings.HasPrefix(p, "ata") {
			return p
		}
	}
	return ""
}

// resolveArraySlot maps /dev/sdX to its Unraid array slot via emhttp.
// Only reads Unraid-specific files when running on Unraid.
func resolveArraySlot(device string) string {
	if !GetPlatform().IsUnraid() {
		return ""
	}
	devName := filepath.Base(device) // "sdb"

	// Primary: Unraid's emhttp disk assignments (host file)
	for _, path := range []string{"/var/local/emhttp/disks.ini", "/host/var/local/emhttp/disks.ini"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		currentSlot := ""
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				currentSlot = strings.Trim(line, "[]\"'")
			}
			if strings.Contains(line, "device=") && strings.Contains(line, devName) {
				return currentSlot
			}
		}
	}

	// Fallback: resolve via /sys/block/md*/slaves/ (works inside Docker with /sys mounted)
	mdMap := buildMDToPhysicalMap()
	if mdNum, ok := mdMap[devName]; ok {
		return "disk" + mdNum
	}
	// Check if this is the cache drive (mounted at /mnt/cache on a partition of this device)
	if out, err := execCmd("findmnt", "-n", "-o", "SOURCE", "/mnt/cache"); err == nil {
		cacheDev := strings.TrimRight(strings.TrimSpace(out), "0123456789") // "/dev/sdc1" -> "/dev/sdc"
		cacheDev = filepath.Base(cacheDev)                                  // "sdc"
		if cacheDev == devName {
			return "cache"
		}
	}

	return ""
}
