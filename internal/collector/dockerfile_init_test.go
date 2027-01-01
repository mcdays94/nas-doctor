package collector

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestDockerfile_ClearsLeftoverProcesses pins that the image starts NAS Doctor
// through tini. Every mtr run forks a helper for DNS, even with --no-dns, and
// exits without waiting for it. If NAS Doctor is process 1 in the container it
// inherits each of them as a zombie. Once those reach the container's process
// limit (2,048 on Unraid), every traceroute check reports "down".
func TestDockerfile_ClearsLeftoverProcesses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	lines := strings.Split(string(raw), "\n")

	// -s is for pid: host, where tini isn't process 1 and would log a warning.
	const entrypoint = `ENTRYPOINT ["/sbin/tini", "-s", "--", "/app/nas-doctor"]`
	if !slices.Contains(lines, entrypoint) {
		t.Errorf("the image must start with %s", entrypoint)
	}

	// Without tini the container can't start, so a failed install has to fail
	// the build. The optional packages hide that with "|| true".
	installed := slices.ContainsFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "RUN apk add ") && !strings.Contains(l, "||") && slices.Contains(strings.Fields(l), "tini")
	})
	if !installed {
		t.Error("tini must be on the apk line of the packages the image can't do without")
	}
}
