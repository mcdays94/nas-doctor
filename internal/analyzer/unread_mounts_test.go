package analyzer

import (
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

func TestAnalyze_NamesTheMountThatDidNotAnswer(t *testing.T) {
	snap := &internal.Snapshot{
		Disks:        []internal.DiskInfo{{MountPoint: "/mnt/disk1", UsedPct: 98}},
		UnreadMounts: []internal.UnreadMount{{MountPoint: "/mnt/remotes/nas", Reason: "Host is down"}},
	}
	var unknown, full bool
	for _, f := range Analyze(snap) {
		if f.Title == "Free Space Unknown: /mnt/remotes/nas" {
			unknown = true
			if f.Severity != internal.SeverityWarning || !strings.Contains(strings.Join(f.Evidence, " "), "Host is down") {
				t.Errorf("got severity %s and evidence %v", f.Severity, f.Evidence)
			}
		}
		full = full || strings.HasPrefix(f.Title, "Disk Almost Full: /mnt/disk1")
	}
	if !unknown || !full {
		t.Errorf("named the unread mount: %v, still warned about the full disk: %v", unknown, full)
	}
}

// A volume that is mounted but not answering is no reason to tell people
// that they forgot to mount it.
func TestAnalyze_UnreadSynologyVolumeIsMounted(t *testing.T) {
	snap := &internal.Snapshot{
		System:       internal.SystemInfo{Platform: "synology"},
		Disks:        []internal.DiskInfo{{MountPoint: "/boot"}},
		UnreadMounts: []internal.UnreadMount{{MountPoint: "/volume1", Reason: "no answer"}},
	}
	for _, f := range analyzeStorageMounts(snap) {
		t.Errorf("unexpected finding %q", f.Title)
	}
}
