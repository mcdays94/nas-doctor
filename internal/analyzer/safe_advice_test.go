package analyzer

import (
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

// Some advice can cost people data when it is followed without looking.

func actionOf(t *testing.T, findings []internal.Finding, title string) string {
	t.Helper()
	for _, f := range findings {
		if strings.Contains(f.Title, title) {
			return f.Action
		}
	}
	t.Fatalf("no finding titled %q", title)
	return ""
}

// A correcting check trusts the data disks. When one of them is failing, it
// replaces good parity with a copy of the damage.
func TestParityErrors_CheckTheDisksBeforeCorrecting(t *testing.T) {
	action := actionOf(t, analyzeParity(&internal.ParityInfo{History: []internal.ParityCheck{
		{Date: "2026-11-01", SpeedMBs: 120},
		{Date: "2026-12-01", SpeedMBs: 120, Errors: 12},
	}}), "Parity Errors on 2026-12-01")
	disks, correct := strings.Index(action, "SMART"), strings.Index(action, "correcting parity check")
	if disks < 0 || correct < 0 || disks > correct {
		t.Errorf("the disks have to come before the correcting check: %q", action)
	}
}

// docker container prune deletes every stopped container, also the ones
// people stopped on purpose.
func TestStoppedContainers_AreRemovedOneByOne(t *testing.T) {
	docker := internal.DockerInfo{Available: true}
	for range 4 {
		docker.Containers = append(docker.Containers, internal.ContainerInfo{Name: "old", State: "exited"})
	}
	action := actionOf(t, analyzeDocker(docker), "4 Stopped Containers")
	if strings.Contains(action, "prune") || !strings.Contains(action, "one at a time") {
		t.Errorf("the advice removes more than it has to: %q", action)
	}
}
