package storage

import (
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openSizeCapDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "nas-doctor.db"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedSnapshots adds count snapshots, one every 30 minutes and ending now,
// each with kb kilobytes of data. It returns the time of the oldest one.
func seedSnapshots(t *testing.T, db *DB, count, kb int) time.Time {
	t.Helper()
	tx, err := db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	start := time.Now().UTC().Add(-time.Duration(count) * 30 * time.Minute)
	data := `{"pad":"` + strings.Repeat("x", kb*1024) + `"}`
	for i := 0; i < count; i++ {
		if _, err := tx.Exec(
			"INSERT INTO snapshots (id, timestamp, duration_seconds, data) VALUES (?, ?, 1, ?)",
			fmt.Sprintf("snap-%05d", i), start.Add(time.Duration(i)*30*time.Minute), data,
		); err != nil {
			t.Fatalf("insert snapshot: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return start
}

func mustSize(t *testing.T, db *DB) DBSize {
	t.Helper()
	size, err := db.Size()
	if err != nil {
		t.Fatalf("Size: %v", err)
	}
	return size
}

// The size cap used to watch the file, which doesn't shrink until VACUUM runs,
// and deleted 10% of the snapshots up to 20 times over: 90 days became 11.
func TestPruneToSizeMB_StopsJustUnderTheCap(t *testing.T) {
	db := openSizeCapDB(t)
	seedSnapshots(t, db, 1000, 8)
	before := mustSize(t, db)
	capMB := before.UsedMB * 0.98

	pruned, err := db.PruneToSizeMB(capMB)
	if err != nil {
		t.Fatalf("PruneToSizeMB: %v", err)
	}

	after := mustSize(t, db)
	if after.UsedMB > capMB {
		t.Errorf("data is %.1f MB, still over the %.1f MB cap", after.UsedMB, capMB)
	}
	if after.UsedMB < capMB*0.90 {
		t.Errorf("data fell to %.1f MB, far under the %.1f MB cap", after.UsedMB, capMB)
	}
	if left := countRows(t, db, "snapshots"); left < 900 || left != 1000-pruned {
		t.Errorf("%d of 1000 snapshots left after pruning %d, want at least 900", left, pruned)
	}
	var newest string
	if err := db.db.QueryRow("SELECT id FROM snapshots ORDER BY timestamp DESC LIMIT 1").Scan(&newest); err != nil || newest != "snap-00999" {
		t.Errorf("newest snapshot is %q (err %v), want snap-00999", newest, err)
	}

	// Under the cap now, so the next scan must leave the history alone.
	if again, err := db.PruneToSizeMB(capMB); err != nil || again != 0 {
		t.Errorf("second run pruned %d (err %v), want 0", again, err)
	}
}

// A file can be over the cap only because it has empty pages. That is a job
// for VACUUM, and no reason to delete history.
func TestPruneToSizeMB_IgnoresEmptyPages(t *testing.T) {
	db := openSizeCapDB(t)
	seedSnapshots(t, db, 400, 8)
	if _, err := db.db.Exec("DELETE FROM snapshots WHERE id < 'snap-00200'"); err != nil {
		t.Fatal(err)
	}
	size := mustSize(t, db)
	if size.UsedMB > size.FileMB*0.7 {
		t.Fatalf("precondition: want plenty of empty pages, got %+v", size)
	}

	pruned, err := db.PruneToSizeMB(size.FileMB * 0.8)
	if err != nil || pruned != 0 {
		t.Errorf("pruned %d snapshots (err %v), want 0", pruned, err)
	}
}

// Container rows belong to no snapshot. When they fill the cap, they have to
// go along with the snapshots from the same days, or every snapshot is lost
// without the data ever fitting.
func TestPruneToSizeMB_TrimsContainerRowsOfTheSamePeriod(t *testing.T) {
	db := openSizeCapDB(t)
	start := seedSnapshots(t, db, 500, 1)
	tx, err := db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 500*20; i++ {
		ts := start.Add(time.Duration(i) * 90 * time.Second)
		if _, err := tx.Exec(
			"INSERT INTO container_stats_history (snapshot_id, container_id, name, image, timestamp) VALUES (?, ?, ?, ?, ?)",
			fmt.Sprintf("cstats-%d", i), strings.Repeat("c", 64), fmt.Sprintf("container-%d", i%20), strings.Repeat("i", 64), ts,
		); err != nil {
			t.Fatalf("insert container row: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	capMB := mustSize(t, db).UsedMB * 0.5

	if _, err := db.PruneToSizeMB(capMB); err != nil {
		t.Fatalf("PruneToSizeMB: %v", err)
	}

	if after := mustSize(t, db); after.UsedMB > capMB {
		t.Errorf("data is %.1f MB, still over the %.1f MB cap", after.UsedMB, capMB)
	}
	if left := countRows(t, db, "snapshots"); left < 150 {
		t.Errorf("only %d of 500 snapshots left, want the cut shared with the container rows", left)
	}
	var orphans int
	if err := db.db.QueryRow(
		"SELECT COUNT(*) FROM container_stats_history WHERE timestamp < (SELECT MIN(timestamp) FROM snapshots)",
	).Scan(&orphans); err != nil || orphans != 0 {
		t.Errorf("%d container rows are older than the oldest snapshot (err %v), want 0", orphans, err)
	}
}

func TestPruneToSizeMB_KeepsTheNewestSnapshots(t *testing.T) {
	db := openSizeCapDB(t)
	seedSnapshots(t, db, 50, 8)
	if _, err := db.PruneToSizeMB(0.001); err != nil {
		t.Fatalf("PruneToSizeMB: %v", err)
	}
	if left := countRows(t, db, "snapshots"); left != sizeCapKeepSnapshots {
		t.Errorf("%d snapshots left, want %d", left, sizeCapKeepSnapshots)
	}
}
