package scheduler

import (
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

func TestEvalProcess(t *testing.T) {
	tests := []struct {
		name      string
		cond      string
		target    string
		val       float64
		procs     []internal.ProcessInfo
		wantCount int
		wantTitle string // if wantCount==1, check title substring
	}{
		{
			name: "cpu_above_triggered",
			cond: "cpu_above", target: "", val: 80,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 95.0, Mem: 10.0, ContainerName: "home-assistant"},
			},
			wantCount: 1,
			wantTitle: "High CPU: python (home-assistant)",
		},
		{
			name: "cpu_below_threshold_no_finding",
			cond: "cpu_above", target: "", val: 80,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 50.0, Mem: 10.0},
			},
			wantCount: 0,
		},
		{
			name: "mem_above_triggered",
			cond: "mem_above", target: "", val: 70,
			procs: []internal.ProcessInfo{
				{PID: 2, Command: "java", CPU: 10.0, Mem: 85.0, ContainerName: "minecraft"},
			},
			wantCount: 1,
			wantTitle: "High memory: java (minecraft)",
		},
		{
			name: "target_filter_matches",
			cond: "cpu_above", target: "python", val: 50,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 90.0, Mem: 10.0},
				{PID: 2, Command: "java", CPU: 95.0, Mem: 10.0}, // higher CPU but wrong name
			},
			wantCount: 1,
			wantTitle: "High CPU: python (host)",
		},
		{
			name: "target_empty_checks_all",
			cond: "cpu_above", target: "", val: 50,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 90.0, Mem: 10.0},
				{PID: 2, Command: "java", CPU: 60.0, Mem: 10.0},
				{PID: 3, Command: "nginx", CPU: 30.0, Mem: 10.0}, // below threshold
			},
			wantCount: 2,
		},
		{
			name: "no_processes_no_findings",
			cond: "cpu_above", target: "", val: 50,
			procs:     nil,
			wantCount: 0,
		},
		{
			name: "host_process_label",
			cond: "cpu_above", target: "", val: 50,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 90.0, Mem: 10.0, ContainerName: ""},
			},
			wantCount: 1,
			wantTitle: "High CPU: python (host)",
		},
		{
			name: "container_label_in_title",
			cond: "mem_above", target: "", val: 50,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "node", CPU: 10.0, Mem: 75.0, ContainerName: "grafana"},
			},
			wantCount: 1,
			wantTitle: "High memory: node (grafana)",
		},
		{
			name: "target_filter_case_insensitive",
			cond: "cpu_above", target: "Python", val: 50,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 90.0, Mem: 10.0},
			},
			wantCount: 1,
		},
		{
			name: "unknown_condition_no_findings",
			cond: "disk_above", target: "", val: 50,
			procs: []internal.ProcessInfo{
				{PID: 1, Command: "python", CPU: 90.0, Mem: 90.0},
			},
			wantCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := &internal.Snapshot{
				System: internal.SystemInfo{
					TopProcesses: tc.procs,
				},
			}
			findings := evalProcess(tc.cond, tc.target, tc.val, snap)
			if len(findings) != tc.wantCount {
				t.Fatalf("expected %d findings, got %d: %+v", tc.wantCount, len(findings), findings)
			}
			if tc.wantCount == 1 && tc.wantTitle != "" {
				if findings[0].Title != tc.wantTitle {
					t.Errorf("expected title %q, got %q", tc.wantTitle, findings[0].Title)
				}
			}
		})
	}
}

// TestEvaluateRule_ProcessCategory verifies the top-level evaluateRule dispatch
// routes "process" category to evalProcess.
func TestEvaluateRule_ProcessCategory(t *testing.T) {
	rule := internal.NotificationRule{
		ID:        "test-1",
		Name:      "High CPU process",
		Enabled:   true,
		Category:  "process",
		Condition: "cpu_above",
		Value:     "80",
	}
	snap := &internal.Snapshot{
		System: internal.SystemInfo{
			TopProcesses: []internal.ProcessInfo{
				{PID: 1, Command: "ffmpeg", CPU: 95.0, Mem: 5.0, ContainerName: "plex"},
			},
		},
	}
	findings := evaluateRule(rule, snap)
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding from evaluateRule with process category, got %d", len(findings))
	}
	if findings[0].Category != internal.CategorySystem {
		t.Errorf("expected category %q, got %q", internal.CategorySystem, findings[0].Category)
	}
}

// TestEvalSMART_ZeroMeansAny: the "Disk health" preset saves a limit of 0,
// and the form says "0 = any". A limit of 0 used to switch the rule off, so
// the preset never alerted on reallocated sectors.
func TestEvalSMART_ZeroMeansAny(t *testing.T) {
	bad := internal.SMARTInfo{Device: "/dev/sdb", Serial: "BAD1", HealthPassed: true, Reallocated: 5000, Pending: 3, UDMACRC: 1, PowerOnHours: 50000}
	clean := internal.SMARTInfo{Device: "/dev/sdc", Serial: "OK1", HealthPassed: true, PowerOnHours: 50000}
	snap := &internal.Snapshot{SMART: []internal.SMARTInfo{bad, clean}}

	for _, cond := range []string{"reallocated_above", "pending_above", "crc_above"} {
		for _, value := range []string{"0", ""} {
			rule := internal.NotificationRule{Enabled: true, Category: "smart", Condition: cond, Value: value}
			got := evaluateRule(rule, snap)
			if len(got) != 1 {
				t.Errorf("%s with value %q: %d findings, want 1 (only the drive with errors)", cond, value, len(got))
				continue
			}
			if !strings.Contains(got[0].Title, bad.Device) {
				t.Errorf("%s with value %q: wrong drive: %q", cond, value, got[0].Title)
			}
		}
		rule := internal.NotificationRule{Enabled: true, Category: "smart", Condition: cond, Value: "5000"}
		if got := evaluateRule(rule, snap); len(got) != 0 {
			t.Errorf("%s above 5000: %d findings, want 0 (5000 is not above 5000)", cond, len(got))
		}
	}

	// Drive age has no "any": without a number of hours there is nothing to
	// compare with.
	rule := internal.NotificationRule{Enabled: true, Category: "smart", Condition: "power_hours_above", Value: "0"}
	if got := evaluateRule(rule, snap); len(got) != 0 {
		t.Errorf("power_hours_above with 0: %d findings, want 0", len(got))
	}
}

// A drive that was not read keeps its last reading. Its temperature is no news,
// its bad sectors still are, and a drive that stopped answering is as bad as one
// that fails its own check.
func TestRules_UnreadDrives(t *testing.T) {
	drive := func(device string, temp int, state string) internal.SMARTInfo {
		d := internal.SMARTInfo{Device: device, Serial: device[5:], Model: "WD80", HealthPassed: true, Temperature: temp, Pending: 1}
		if state != "" {
			d.Unread = &internal.UnreadDrive{State: state, Reason: "Input/output error"}
		}
		return d
	}
	snap := &internal.Snapshot{SMART: []internal.SMARTInfo{
		drive("/dev/sda", 58, ""),
		drive("/dev/sdb", 60, internal.DriveAsleep),
		drive("/dev/sdc", 20, internal.DriveNoAnswer),
		drive("/dev/sdd", 20, internal.DriveMissing),
	}}
	fired := func(category, condition, target, value string) string {
		var ids []string
		for _, f := range evaluateRule(internal.NotificationRule{Enabled: true, Category: category, Condition: condition, Target: target, Value: value}, snap) {
			ids = append(ids, f.ID)
		}
		return strings.Join(ids, " ")
	}
	for _, tc := range []struct{ name, got, want string }{
		{"hot drives", fired("disk_temp", "above", "", "55"), "rule:disk-temp:sda"},
		{"average of the one drive that was read", fired("disk_temp", "avg_above", "", "55"), "rule:avg-disk-temp"},
		{"pending sectors", fired("smart", "pending_above", "", "0"), "rule:smart-pending:sda rule:smart-pending:sdb rule:smart-pending:sdc rule:smart-pending:sdd"},
		{"failing drives", fired("smart", "health_fails", "", ""), "rule:smart-silent:sdc rule:smart-silent:sdd"},
		{"one failing drive", fired("smart", "health_fails", "sdd", ""), "rule:smart-silent:sdd"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	snap.SMART = snap.SMART[1:]
	if got := fired("disk_temp", "avg_above", "", "1"); got != "" {
		t.Errorf("with no drive read there is no average, got %q", got)
	}
}
