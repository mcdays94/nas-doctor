package collector

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
)

// One mount that can't be read used to empty the whole disk list, and with
// it every "disk almost full" alert.

const busyBoxUsage = `df: unrecognized option: output=source,fstype,size,used,avail,pcent,target
BusyBox v1.37.0 (2025-08-05 16:40:33 UTC) multi-call binary.

Usage: df [-PkmhTai] [-B SIZE] [-t TYPE] [FILESYSTEM]...

Print filesystem usage statistics

	-P	POSIX output format
	-t TYPE	Print only mounts of this type
`

var errExit1 = errors.New("exit status 1")

// runCollectDisks returns the used percentage of every disk by mount point,
// and the mounts that could not be read.
func runCollectDisks(t *testing.T) (map[string]float64, unreadMounts) {
	t.Helper()
	disks, err := collectDisks()
	var unread unreadMounts
	if err != nil && !errors.As(err, &unread) {
		t.Fatalf("collectDisks: %v", err)
	}
	used := make(map[string]float64)
	for _, d := range disks {
		used[d.MountPoint] = d.UsedPct
	}
	return used, unread
}

func TestCollectDisks_DeadShareKeepsTheOtherDisks(t *testing.T) {
	cases := []struct {
		name   string
		gnu    bool
		out    string
		want   map[string]float64
		unread string
	}{
		{
			name: "BusyBox",
			out: `Filesystem                Size      Used Available Use% Mounted on
/dev/md1p1               14.0T     13.6T    400.0G  97% /host/mnt/disk1
df: /host/mnt/remotes/nas: Host is down
/dev/mapper/a-very-long-device-name
                          1.0T    100.0G    900.0G  10% /host/mnt/cache
`,
			want:   map[string]float64{"/mnt/disk1": 97, "/mnt/cache": 10},
			unread: "[{/mnt/remotes/nas Host is down}]",
		},
		{
			// GNU df complains first and quotes names with spaces. "No such
			// file or directory" has as many words as a table row.
			name: "GNU",
			gnu:  true,
			out: `df: '/mnt/my share': Stale file handle
df: /mnt/gone: No such file or directory
Filesystem     Type  Size  Used Avail Use% Mounted on
/dev/sda1      ext4  100G   50G   50G  50% /
/dev/md1p1     xfs    14T  13.6T  400G  97% /host/mnt/disk1
`,
			want:   map[string]float64{"/": 50, "/mnt/disk1": 97},
			unread: "[{/mnt/my share Stale file handle} {/mnt/gone No such file or directory}]",
		},
		{
			name: "mounts that are never shown",
			out: `Filesystem                Size      Used Available Use% Mounted on
df: /run/user/1000/doc: Operation not permitted
df: /sys/kernel/debug: Permission denied
/dev/md1p1               14.0T     13.6T    400.0G  97% /host/mnt/disk1
`,
			want:   map[string]float64{"/mnt/disk1": 97},
			unread: "[]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer swapExecCmd(func(_ string, args ...string) (string, error) {
				if !tc.gnu && strings.Contains(strings.Join(args, " "), "--output=") {
					return busyBoxUsage, errExit1
				}
				return tc.out, errExit1
			})()
			used, unread := runCollectDisks(t)
			if fmt.Sprint(used) != fmt.Sprint(tc.want) {
				t.Errorf("disks = %v, want %v", used, tc.want)
			}
			if got := fmt.Sprint([]internal.UnreadMount(unread)); got != tc.unread {
				t.Errorf("unread = %s, want %s", got, tc.unread)
			}
		})
	}
}

func TestCollectDisks_BrokenDFIsAnError(t *testing.T) {
	defer swapExecCmd(func(string, ...string) (string, error) { return busyBoxUsage, errExit1 })()
	if disks, err := collectDisks(); !errors.Is(err, errExit1) || len(disks) != 0 {
		t.Errorf("got %v, %v; want no disks and df's error", disks, err)
	}
}

// A dead NFS share hangs df instead of failing it. The other disks are then
// read one by one, and the dead share gets no second reader while the first
// one is stuck.
func TestCollectDisks_HungShareKeepsTheOtherDisks(t *testing.T) {
	mounts := filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(mounts, []byte(`overlay / overlay rw 0 0
proc /proc proc rw 0 0
/dev/md1p1 /host/mnt/disk1 xfs ro 0 0
nas:/export /host/mnt/remotes/my\040share nfs4 ro 0 0
/dev/sdz1 /host/mnt/disks/usb ext4 ro 0 0
tank/media /host/mnt/tank zfs ro 0 0
/dev/loop4 /host/mnt/disks/iso iso9660 ro 0 0
`), 0o600); err != nil {
		t.Fatal(err)
	}
	const gib = 1 << 30
	release := make(chan struct{})
	var shareReads atomic.Int32
	oldTable, oldTimeout, oldStat := mountTable, mountTimeout, statMount
	defer func() { mountTable, mountTimeout, statMount = oldTable, oldTimeout, oldStat }()
	mountTable, mountTimeout = mounts, 200*time.Millisecond
	statMount = func(path string) (mountSpace, error) {
		switch path {
		case "/host/mnt/remotes/my share":
			shareReads.Add(1)
			<-release
			return mountSpace{100 * gib, 50 * gib, 50 * gib}, nil
		case "/host/mnt/disks/usb":
			return mountSpace{}, errors.New("input/output error")
		case "/host/mnt/disk1":
			return mountSpace{1000 * gib, 30 * gib, 30 * gib}, nil
		}
		return mountSpace{200 * gib, 150 * gib, 150 * gib}, nil
	}
	dfRuns := 0
	defer swapExecCmd(func(_ string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "--output=") {
			return busyBoxUsage, errExit1
		}
		dfRuns++
		return "", fmt.Errorf("df %w after 1m0s", errTimedOut)
	})()

	want := fmt.Sprint(map[string]float64{"/mnt/disk1": 97, "/mnt/tank": 25})
	wantUnread := "[{/mnt/remotes/my share no answer} {/mnt/disks/usb input/output error}]"
	for scan := 1; scan <= 2; scan++ {
		used, unread := runCollectDisks(t)
		if fmt.Sprint(used) != want {
			t.Errorf("scan %d: disks = %v, want %s", scan, used, want)
		}
		if got := fmt.Sprint([]internal.UnreadMount(unread)); got != wantUnread {
			t.Errorf("scan %d: unread = %s, want %s", scan, got, wantUnread)
		}
	}
	if dfRuns != 1 {
		t.Errorf("df ran %d times, want once: it would hang again", dfRuns)
	}
	if n := shareReads.Load(); n != 1 {
		t.Errorf("the dead share was read %d times, want once", n)
	}

	// The share is back: the stuck read returns, and df takes over again.
	close(release)
	for i := 0; anyMountWaiting() && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if anyMountWaiting() {
		t.Fatal("the stuck read is still marked as waiting")
	}
	defer swapExecCmd(func(string, ...string) (string, error) {
		dfRuns++
		return "Filesystem Type Size Used Avail Use% Mounted on\n/dev/md1p1 xfs 14T 7T 7T 50% /host/mnt/disk1\n", nil
	})()
	if used, unread := runCollectDisks(t); used["/mnt/disk1"] != 50 || len(unread) != 0 || dfRuns != 2 {
		t.Errorf("after the share came back: disks %v, unread %v, df runs %d", used, unread, dfRuns)
	}
}
