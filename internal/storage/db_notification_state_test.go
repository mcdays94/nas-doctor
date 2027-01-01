package storage

import (
	"log/slog"
	"testing"
	"time"
)

// TestNotificationStates covers what the scheduler needs to tell a problem
// that is still open from one that cleared and came back.
func TestNotificationStates(t *testing.T) {
	db, err := Open(t.TempDir()+"/test.db", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for name, store := range map[string]NotificationStore{"db": db, "fake": NewFakeStore()} {
		t.Run(name, func(t *testing.T) {
			sent := time.Unix(1_800_000_000, 0)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(store.SaveNotificationState("disk", "a", "sent", sent))
			must(store.SaveNotificationState("ups", "a", "sent", sent))
			must(store.SaveNotificationState("disk", "b", "sent", sent))

			// Clearing touches one route, keeps the time, and ignores
			// problems it has never heard of.
			must(store.MarkNotificationsCleared("a", []string{"disk", "unknown"}))
			must(store.MarkNotificationsCleared("a", nil))

			check := func(route string, want map[string]bool) {
				t.Helper()
				got, err := store.NotificationStates(route)
				must(err)
				if len(got) != len(want) {
					t.Errorf("route %s: %d problems, want %d", route, len(got), len(want))
				}
				for key, cleared := range want {
					if state, ok := got[key]; !ok || state.Cleared != cleared || !state.SentAt.Equal(sent) {
						t.Errorf("route %s, %s: got %+v (found %v), want cleared=%v sent at %v", route, key, state, ok, cleared, sent)
					}
				}
			}
			check("a", map[string]bool{"disk": true, "ups": false})
			check("b", map[string]bool{"disk": false})
			check("never used", nil)

			// Sending it again opens it again.
			sent = sent.Add(time.Hour)
			must(store.SaveNotificationState("disk", "b", "sent", sent))
			check("b", map[string]bool{"disk": false})
		})
	}
}
