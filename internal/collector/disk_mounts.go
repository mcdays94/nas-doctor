package collector

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// df reads the mounts one after the other, so a share whose server is gone
// can hang it before it prints a single line. This file is for that case: it
// reads every mount on its own and leaves the dead one behind.

// Variables so that tests can stand in for the kernel.
var (
	mountTable   = "/proc/self/mounts"
	mountTimeout = 10 * time.Second
	statMount    = statfs
)

// mountSpace is the size of a filesystem in bytes. avail is what users other
// than root can still write.
type mountSpace struct{ total, free, avail uint64 }

// mountsWaiting holds the mounts whose last read has not come back. Nothing
// can cancel such a read, so a mount never gets a second one.
var mountsWaiting sync.Map

func anyMountWaiting() bool {
	waiting := false
	mountsWaiting.Range(func(_, _ any) bool {
		waiting = true
		return false
	})
	return waiting
}

// statEachMount returns the table that df would print, in the layout of
// dfColumns, and the mounts that failed or did not answer.
func statEachMount() (string, unreadMounts, error) {
	data, err := os.ReadFile(mountTable)
	if err != nil {
		return "", nil, err
	}
	type mount struct{ source, fstype, target string }
	var mounts []mount
	index := make(map[string]int)
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || isVirtualFS(fields[0]) || isVirtualMount(fields[1]) ||
			isContainerRootOrBind(fields[0], fields[1]) {
			continue // not shown when df works either
		}
		m := mount{unescape.Replace(fields[0]), fields[2], unescape.Replace(fields[1])}
		if i, ok := index[m.target]; ok {
			mounts[i] = m // mounted over the earlier one
			continue
		}
		index[m.target] = len(mounts)
		mounts = append(mounts, m)
	}

	type answer struct {
		mount int
		space mountSpace
		err   error
	}
	answers := make(chan answer, len(mounts))
	reading := 0
	for i, m := range mounts {
		if _, waiting := mountsWaiting.LoadOrStore(m.target, true); waiting {
			continue
		}
		reading++
		go func() {
			space, err := statMount(m.target)
			mountsWaiting.Delete(m.target)
			answers <- answer{i, space, err}
		}()
	}
	got := make([]*answer, len(mounts))
	deadline := time.After(mountTimeout)
wait:
	for range reading {
		select {
		case a := <-answers:
			got[a.mount] = &a
		case <-deadline:
			break wait
		}
	}

	var table strings.Builder
	table.WriteString("Filesystem Type Size Used Avail Use% Mounted on\n")
	var unread unreadMounts
	for i, m := range mounts {
		a := got[i]
		switch {
		case a == nil:
			unread = unread.add(m.target, "no answer")
		case a.err != nil:
			unread = unread.add(m.target, a.err.Error())
		case a.space.total > 0:
			used := a.space.total - a.space.free
			percent := 0.0
			if used+a.space.avail > 0 {
				percent = float64(used) / float64(used+a.space.avail) * 100
			}
			fmt.Fprintf(&table, "%s %s %dK %dK %dK %.0f%% %s\n", m.source, m.fstype,
				a.space.total/1024, used/1024, a.space.avail/1024, percent, m.target)
		}
	}
	return table.String(), unread, nil
}
