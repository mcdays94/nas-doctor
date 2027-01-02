package storage

import (
	"testing"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
)

// A drive that was not read stays in the snapshot with its last reading. That
// must not become a new point in its history.
func TestDB_LastSMARTReading(t *testing.T) {
	db := newTestDB(t)
	start := time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)
	save := func(id string, hours int, drives ...internal.SMARTInfo) {
		t.Helper()
		if err := db.SaveSnapshot(&internal.Snapshot{ID: id, Timestamp: start.Add(time.Duration(hours) * time.Hour), SMART: drives}); err != nil {
			t.Fatal(err)
		}
	}
	// Saved by v0.11.1, which did not note when a drive was read.
	save("old", 0, internal.SMARTInfo{Device: "/dev/sdb", Serial: "S1", Reallocated: 4}, internal.SMARTInfo{Device: "/dev/sdc", Serial: "S2"})
	// The drives swapped names.
	read := internal.SMARTInfo{Device: "/dev/sdc", Serial: "S1", Reallocated: 5, ReadAt: start.Add(time.Hour)}
	save("read", 1, read)
	asleep := read
	asleep.Unread = &internal.UnreadDrive{State: internal.DriveAsleep}
	save("asleep", 2, asleep)
	save("SMART not due", 3, read)

	history, err := db.GetDiskHistory("S1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Errorf("%d points in the history, want 2: one for each time the drive was read", len(history))
	}

	for _, tc := range []struct {
		name, serial, device string
		want                 *internal.SMARTInfo
	}{
		{"by serial number", "S1", "/dev/sdb", &read},
		{"by device name", "", "/dev/sdb", &internal.SMARTInfo{Device: "/dev/sdb", Serial: "S1", Reallocated: 4, ReadAt: start}},
		{"unknown serial number", "S3", "/dev/sdb", nil},
		{"unknown device name", "", "/dev/sdz", nil},
	} {
		got, err := db.GetLastSMARTReading(tc.serial, tc.device)
		switch {
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case got == nil || tc.want == nil:
			if got != tc.want {
				t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
			}
		case got.Device != tc.want.Device || got.Serial != tc.want.Serial || got.Reallocated != tc.want.Reallocated ||
			!got.ReadAt.Equal(tc.want.ReadAt) || got.Unread != nil:
			t.Errorf("%s: got %+v, want %+v", tc.name, *got, *tc.want)
		}
	}
}
