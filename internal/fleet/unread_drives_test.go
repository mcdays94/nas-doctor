package fleet

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

// Another server's silent drive still has the "passed" from its last reading.
func TestFetchSummary_SilentDriveIsCritical(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"smart": [
			{"health_passed": true},
			{"health_passed": true, "unread": {"state": "asleep"}},
			{"health_passed": true, "unread": {"state": "missing", "since": "2027-01-02T09:30:00Z"}}
		]}`)
	}))
	defer srv.Close()

	s := New(slog.New(slog.DiscardHandler)).fetchSummary(internal.RemoteServer{URL: srv.URL})
	if s == nil {
		t.Fatal("no summary")
	}
	if s.DriveCount != 3 || s.DrivesHealthy != 2 || s.DrivesCritical != 1 {
		t.Errorf("%d drives, %d healthy, %d critical; want 3, 2 and 1", s.DriveCount, s.DrivesHealthy, s.DrivesCritical)
	}
}
