package scheduler

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/mcdays94/nas-doctor/internal"
	"github.com/mcdays94/nas-doctor/internal/analyzer"
	"github.com/mcdays94/nas-doctor/internal/storage"
)

// driveReader asks the server's drives for their SMART data.
type driveReader interface {
	CollectSMART(platform string) (drives []internal.SMARTInfo, asleep []string, err error)
	CollectSMARTForced(devices []string) ([]internal.SMARTInfo, error)
}

// rememberDrives adds to a drive scan what earlier scans know:
//
//   - A drive that was not read keeps its last reading, so that its problems
//     stay open while it sleeps.
//   - A drive that stopped answering, or that is gone, stays in the list and is
//     marked as such.
//
// noDrives says that the scan did not find a single drive.
func (s *Scheduler) rememberDrives(snap *internal.Snapshot, noDrives bool) {
	known, knownAt := s.knownDrives()
	found := snap.SMART
	if noDrives {
		// All of them at once means that the container lost sight of them.
		for _, k := range known {
			found = append(found, unreadAs(k, internal.DriveNoAccess, "there are no drives in /dev"))
		}
	}
	pairs := pairDrives(found, known)

	// A drive can miss one question and answer the next. Ask again before
	// raising an alarm.
	var again []string
	for i, f := range found {
		if j := pairs[i]; j >= 0 && !known[j].Silent() && (f.Silent() || lostData(f, known[j])) {
			again = append(again, f.Device)
		}
	}
	if len(again) > 0 {
		answers, _ := s.drives.CollectSMARTForced(again) // it logs what goes wrong
		for _, answer := range answers {
			for i := range found {
				if found[i].Device == answer.Device {
					found[i] = answer
				}
			}
		}
	}

	// What is still in /dev but not in the server is as good as not found.
	found = slices.DeleteFunc(found, func(f internal.SMARTInfo) bool {
		return f.Unread != nil && f.Unread.State == internal.DriveMissing
	})
	pairs = pairDrives(found, known)

	var drives []internal.SMARTInfo
	var noAccess []internal.UnreadDevice
	for i, f := range found {
		var last *internal.SMARTInfo
		if j := pairs[i]; j >= 0 {
			last = &known[j]
			if lostData(f, *last) {
				f = unreadAs(f, internal.DriveNoAnswer, "it no longer reports SMART data")
			}
		}
		if f.Unread == nil {
			f.ReadAt = snap.Timestamp
			drives = append(drives, f)
			continue
		}
		if f.Unread.State == internal.DriveNoAccess {
			noAccess = append(noAccess, internal.UnreadDevice{Device: f.Device, Reason: f.Unread.Reason})
			if last != nil && last.Silent() {
				f.Unread = last.Unread // that it did not answer is still the last news
			}
		}
		if last == nil {
			last = s.olderReading(f)
		}
		if last != nil {
			drives = append(drives, keepReading(*last, knownAt, f, snap.Timestamp))
		}
	}

	for j, k := range known {
		if slices.Contains(pairs, j) || !missed(k, found, pairs) {
			continue
		}
		gone := keepReading(k, knownAt, unreadAs(k, internal.DriveMissing, "the server no longer lists it"), snap.Timestamp)
		if slices.Contains(s.dismissedFindings(), analyzer.SilentDriveTitle(gone)) {
			s.logger.Info("drive forgotten: its finding was dismissed", "device", k.Device, "serial", k.Serial)
			continue
		}
		if !k.Silent() {
			s.logger.Warn("drive is gone", "device", k.Device, "model", k.Model, "serial", k.Serial)
		}
		drives = append(drives, gone)
	}

	snap.SMART, snap.SMARTNoAccess = drives, noAccess
}

// knownDrives returns the drives of the last scan and when that was.
func (s *Scheduler) knownDrives() ([]internal.SMARTInfo, time.Time) {
	s.mu.RLock()
	prev := s.latest
	s.mu.RUnlock()
	if prev == nil { // first scan after a restart
		var err error
		if prev, err = s.store.GetLatestSnapshot(); err != nil {
			s.logger.Warn("cannot tell which drives were here before", "error", err)
		}
	}
	if prev == nil {
		return nil, time.Time{}
	}
	return prev.SMART, prev.Timestamp
}

// olderReading looks for the last reading of a drive that the last scan did not
// list. Versions up to v0.11.1 left out sleeping drives.
func (s *Scheduler) olderReading(f internal.SMARTInfo) *internal.SMARTInfo {
	if f.Serial == "" && f.Unread.State != internal.DriveAsleep {
		// Another drive may have had this device name. That is not enough to
		// raise an alarm.
		return nil
	}
	last, err := s.store.GetLastSMARTReading(f.Serial, f.Device)
	if err != nil {
		s.logger.Warn("cannot look up the last reading of a drive", "device", f.Device, "error", err)
	}
	return last
}

// dismissedFindings returns the titles of the findings that the user dismissed.
func (s *Scheduler) dismissedFindings() []string {
	raw, err := s.store.GetConfig("settings")
	var settings struct {
		Dismissed []string `json:"dismissed_findings"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &settings)
	}
	if err != nil && !errors.Is(err, storage.ErrConfigNotFound) {
		s.logger.Warn("cannot read the dismissed findings", "error", err)
	}
	return settings.Dismissed
}

// pairDrives returns, for each drive that was found, the index of the known
// drive that it is, or -1. Each known drive is used once. Device names can move
// to other drives when the server restarts, so serial numbers go first.
func pairDrives(found, known []internal.SMARTInfo) []int {
	pairs := slices.Repeat([]int{-1}, len(found))
	pair := func(same func(f, k internal.SMARTInfo) bool) {
		for i, f := range found {
			for j, k := range known {
				if pairs[i] < 0 && !slices.Contains(pairs, j) && same(f, k) {
					pairs[i] = j
				}
			}
		}
	}
	sameSerial := func(f, k internal.SMARTInfo) bool { return f.Serial != "" && f.Serial == k.Serial }
	pair(func(f, k internal.SMARTInfo) bool { return sameSerial(f, k) && f.Device == k.Device })
	pair(sameSerial)
	pair(func(f, k internal.SMARTInfo) bool {
		// For an unread drive on USB, the serial number can be the adapter's.
		return f.Device == k.Device && (f.Serial == "" || k.Serial == "" || (f.Unread != nil && f.USB))
	})
	return pairs
}

// lostData reports whether a drive still says who it is, but no longer how it is.
func lostData(f, known internal.SMARTInfo) bool {
	return f.Unread == nil && !f.DataAvailable && known.DataAvailable
}

// missed reports whether a known drive that was not found should have been.
func missed(k internal.SMARTInfo, found []internal.SMARTInfo, pairs []int) bool {
	if k.USB && k.ArraySlot == "" {
		return false // unplugged
	}
	if k.ReadAt.IsZero() {
		return false // from v0.11.1 or earlier, which did not note what is on USB
	}
	for i, f := range found {
		switch {
		case k.Serial != "" && f.Serial == k.Serial:
			return false // one of two paths to the same drive
		case k.ArraySlot != "" && f.ArraySlot == k.ArraySlot:
			return false // replaced
		case f.Device == k.Device && pairs[i] < 0 && f.Unread == nil:
			return false // replaced: this drive is new here
		}
	}
	return true
}

// unreadAs describes a drive that was not read.
func unreadAs(d internal.SMARTInfo, state, reason string) internal.SMARTInfo {
	return internal.SMARTInfo{Device: d.Device, Serial: d.Serial, ArraySlot: d.ArraySlot, USB: d.USB,
		Unread: &internal.UnreadDrive{State: state, Reason: reason}}
}

// keepReading returns the last reading of a drive that was found unread at now.
func keepReading(last internal.SMARTInfo, lastScan time.Time, found internal.SMARTInfo, now time.Time) internal.SMARTInfo {
	kept := last
	kept.Device = found.Device
	kept.ArraySlot = cmp.Or(found.ArraySlot, last.ArraySlot)
	kept.USB = found.USB || last.USB
	if kept.ReadAt.IsZero() {
		kept.ReadAt = lastScan
	}
	unread := *found.Unread
	kept.Unread = &unread
	if unread.State != internal.DriveAsleep {
		unread.Since = now
		if last.Unread != nil && (last.Unread.State == unread.State || last.Silent() && kept.Silent()) {
			unread.Since = last.Unread.Since
		}
	}
	return kept
}
