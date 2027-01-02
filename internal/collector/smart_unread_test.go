package collector

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

// simDrives replaces the server's drives with simulated ones. answer plays
// smartctl, in the words of version 7.5, which the image has.
func simDrives(t *testing.T, devices []string, answer func(argv string) (string, error)) {
	t.Helper()
	oldDiscover, oldSys := discoverDrives, sysBlock
	discoverDrives = func() []string { return devices }
	sysBlock = t.TempDir()
	restore := swapExecCmd(func(name string, args ...string) (string, error) {
		if name != "smartctl" {
			return "", exec.ErrNotFound
		}
		return answer(strings.Join(args, " "))
	})
	t.Cleanup(func() { discoverDrives, sysBlock = oldDiscover, oldSys; restore() })
}

// attach adds a drive to the simulated kernel.
func attach(t *testing.T, name, bus, serialFile, serial string) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(sysBlock), filepath.Base(sysBlock)+"-devices", bus, name)
	if err := os.MkdirAll(filepath.Join(dir, "device"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "device", serialFile), []byte(serial), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(sysBlock, name)); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T) []internal.SMARTInfo {
	t.Helper()
	drives, _, _ := collectSMART(SMARTConfig{}, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	return drives
}

func saysMode(mode string) string {
	return `{"json_format_version":[1,0],"smartctl":{"version":[7,5],"messages":[{"string":"Device is in ` + mode +
		` mode, exit(2)","severity":"information"}],"exit_status":2},"device":{"name":"/dev/sdc","type":"sat","protocol":"ATA"},"power_mode":{"ata_value":0,"name":"` + mode + `"}}`
}

func saysError(line string) string {
	return `{"json_format_version":[1,0],"smartctl":{"version":[7,5],"messages":[{"string":"` + line + `","severity":"error"}],"exit_status":2}}`
}

const goodSATA = `{"json_format_version":[1,0],"smartctl":{"version":[7,5],"exit_status":0},"model_name":"WDC WD80EFZX","serial_number":"VK0ABCDE","smart_status":{"passed":true},"temperature":{"current":31},"power_on_time":{"hours":900}}`

func TestCollectSMART_EveryKindOfSleep(t *testing.T) {
	for _, mode := range []string{"STANDBY", "STANDBY_Y", "STANDBY (OS)", "STANDBY BY TIMER", "STANDBY_Y BY COMMAND", "LOW POWER"} {
		t.Run(mode, func(t *testing.T) {
			simDrives(t, []string{"/dev/sdc"}, func(string) (string, error) { return saysMode(mode), nil })
			got := readAll(t)
			if len(got) != 1 || got[0].Unread == nil || got[0].Unread.State != internal.DriveAsleep {
				t.Errorf("a drive in %s mode should be listed as asleep, got %+v", mode, got)
			}
		})
	}
}

// smartctl reports "SLEEP mode" for any drive that does not say how awake it
// is, so that alone does not mean that the drive is fine.
func TestCollectSMART_SleepModeIsCheckedTwice(t *testing.T) {
	var second string
	simDrives(t, []string{"/dev/sdc"}, func(argv string) (string, error) {
		if strings.Contains(argv, "-n standby") {
			return saysMode("SLEEP"), nil
		}
		return second, nil
	})

	second = goodSATA
	if got := readAll(t); len(got) != 1 || got[0].Unread != nil || got[0].Serial != "VK0ABCDE" {
		t.Errorf("a drive that answers the second time was read, got %+v", got)
	}

	second = `{"json_format_version":[1,0],"smartctl":{"version":[7,5],"output":["","Read Device Identity failed: Input/output error","","If this is a USB connected device, look at the various --device=TYPE variants","A mandatory SMART command failed: exiting. To continue, add one or more '-T permissive' options."],"exit_status":2}}`
	got := readAll(t)
	if len(got) != 1 || got[0].Unread == nil || got[0].Unread.State != internal.DriveNoAnswer || got[0].Unread.Reason != "Input/output error" {
		t.Errorf("a dead drive is not asleep, got %+v", got)
	}
}

// Some USB adapters do not answer that question while their drive sleeps.
// Asking any further would wake it at every scan.
func TestCollectSMART_SleepingUSBDriveIsLeftAlone(t *testing.T) {
	simDrives(t, []string{"/dev/sdd"}, func(argv string) (string, error) {
		if !strings.Contains(argv, "-n standby") {
			t.Errorf("this wakes the drive: smartctl %s", argv)
		}
		return saysMode("SLEEP"), nil
	})
	attach(t, "sdd", "pci0000:00/usb2/2-1", "vpd_pg80", "\x00\x80\x00\x08USB12345")
	if got := readAll(t); len(got) != 1 || got[0].Unread == nil || got[0].Unread.State != internal.DriveAsleep {
		t.Errorf("want the drive listed as asleep, got %+v", got)
	}
}

func TestCollectSMART_WhyADriveWasNotRead(t *testing.T) {
	const (
		dead   = "\nRead Device Identity failed: Input/output error\n\nA mandatory SMART command failed: exiting.\n"
		denied = `{"json_format_version":[1,0],"smartctl":{"output":["Read Device Identity failed: Operation not permitted"],"exit_status":2}}`
	)
	timedOut := fmt.Errorf("smartctl %w after 1m0s", errTimedOut)

	tests := []struct {
		name          string
		device        string
		inKernel      bool
		answer        func(argv string) (string, error)
		state, reason string
		maxCalls      int
	}{
		{
			name: "hangs: asked once, not five times", device: "/dev/sdc", inKernel: true,
			answer: func(string) (string, error) { return "", timedOut },
			state:  internal.DriveNoAnswer, reason: "no answer within 60 seconds", maxCalls: 1,
		},
		{
			name: "dead behind a storage card", device: "/dev/sdc", inKernel: true,
			answer: func(argv string) (string, error) {
				switch {
				case !strings.Contains(argv, "-d "):
					return saysError("Smartctl open device: /dev/sdc failed: INQUIRY failed"), nil
				case strings.Contains(argv, "-n standby"):
					return saysMode("SLEEP"), nil
				}
				return `{"json_format_version":[1,0],"smartctl":{"output":["Read Device Identity failed: Input/output error"],"exit_status":2}}`, nil
			},
			state: internal.DriveNoAnswer, reason: "Input/output error", maxCalls: 3,
		},
		{
			name: "only the plain output has the reason", device: "/dev/sdc", inKernel: true,
			answer: func(argv string) (string, error) {
				if strings.Contains(argv, "--json") {
					return `{"json_format_version":[1,0],"smartctl":{"version":[7,5],"exit_status":2}}`, nil
				}
				return dead, nil
			},
			state: internal.DriveNoAnswer, reason: "Input/output error", maxCalls: 2,
		},
		{
			name: "still listed by the server but switched off", device: "/dev/sdc", inKernel: true,
			answer: func(string) (string, error) {
				return saysError("Smartctl open device: /dev/sdc failed: No such device or address"), nil
			},
			state: internal.DriveNoAnswer, reason: "No such device or address", maxCalls: 1,
		},
		{
			name: "gone, but the container still has its entry in /dev", device: "/dev/sdc",
			answer: func(string) (string, error) {
				return saysError("Smartctl open device: /dev/sdc [SAT] failed: No such device"), nil
			},
			state: internal.DriveMissing, reason: "No such device", maxCalls: 1,
		},
		{
			name: "container may not send commands to drives", device: "/dev/sdc", inKernel: true,
			answer: func(argv string) (string, error) {
				if strings.Contains(argv, "-n standby") {
					return saysMode("SLEEP"), nil
				}
				return denied, nil
			},
			state: internal.DriveNoAccess, reason: "Operation not permitted", maxCalls: 2,
		},
		{
			name: "container may not read NVMe drives", device: "/dev/nvme0n1", inKernel: true,
			answer: func(string) (string, error) {
				return saysError("Read NVMe Identify Controller failed: NVME_IOCTL_ADMIN_CMD: Permission denied"), nil
			},
			state: internal.DriveNoAccess, reason: "Permission denied", maxCalls: 1,
		},
		{
			name: "smartctl is missing", device: "/dev/sdc", inKernel: true,
			answer: func(string) (string, error) { return "", &exec.Error{Name: "smartctl", Err: exec.ErrNotFound} },
			state:  internal.DriveNoAccess, reason: "smartctl is not installed", maxCalls: 1,
		},
		{
			name: "smartctl crashes", device: "/dev/sdc", inKernel: true,
			answer: func(string) (string, error) { return "", errors.New("signal: killed") },
			state:  internal.DriveNoAccess, reason: "smartctl printed nothing", maxCalls: 5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			simDrives(t, []string{tt.device}, func(argv string) (string, error) { calls++; return tt.answer(argv) })
			if tt.inKernel {
				attach(t, filepath.Base(tt.device), "pci0000:00/ata3", "vpd_pg80", "")
			}
			got := readAll(t)
			if len(got) != 1 || got[0].Unread == nil {
				t.Fatalf("the drive should be listed as unread, got %+v", got)
			}
			if u := got[0].Unread; u.State != tt.state || u.Reason != tt.reason {
				t.Errorf("got %s %q, want %s %q", u.State, u.Reason, tt.state, tt.reason)
			}
			if calls > tt.maxCalls {
				t.Errorf("smartctl ran %d times, want at most %d", calls, tt.maxCalls)
			}
		})
	}
}

// The kernel knows which drive is which without waking it.
func TestCollectSMART_NamesUnreadDrives(t *testing.T) {
	simDrives(t, []string{"/dev/sdc", "/dev/sdd", "/dev/nvme0n1"}, func(string) (string, error) { return saysMode("STANDBY"), nil })
	attach(t, "sdc", "pci0000:00/ata3", "vpd_pg80", "\x00\x80\x00\x14            VK0ABCDE")
	attach(t, "sdd", "pci0000:00/usb2/2-1", "vpd_pg80", "\x00\x80\x00\x08USB12345")
	attach(t, "nvme0n1", "pci0000:00/nvme/nvme0", "serial", "S5GXNX0T123456X     \n")

	got := readAll(t)
	var serials []string
	var usb []bool
	for _, d := range got {
		serials, usb = append(serials, d.Serial), append(usb, d.USB)
	}
	if want := []string{"VK0ABCDE", "USB12345", "S5GXNX0T123456X"}; !slices.Equal(serials, want) {
		t.Errorf("serial numbers %q, want %q", serials, want)
	}
	if want := []bool{false, true, false}; !slices.Equal(usb, want) {
		t.Errorf("on USB %v, want %v", usb, want)
	}
}

// A drive that is due for its weekly read but does not wake up has a problem.
func TestCollectSMARTForced_ListsDrivesThatDoNotWakeUp(t *testing.T) {
	simDrives(t, nil, func(argv string) (string, error) {
		if strings.Contains(argv, "/dev/sdc") {
			return "", fmt.Errorf("smartctl %w after 1m0s", errTimedOut)
		}
		return goodSATA, nil
	})
	got, err := CollectSMARTForced([]string{"/dev/sdc", "/dev/sdd"}, nil)
	if err == nil {
		t.Error("the caller logs the error, so there should be one")
	}
	if len(got) != 2 || got[0].Unread == nil || got[0].Unread.State != internal.DriveNoAnswer || got[1].Unread != nil {
		t.Errorf("want /dev/sdc without an answer and /dev/sdd read, got %+v", got)
	}
}
