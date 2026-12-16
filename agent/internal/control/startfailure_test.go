package control

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The status reports only a known word for the last failed start, and the
// path of LXC's log, never anything read from the log itself (OL-064).
func TestStartFailureWord(t *testing.T) {
	dir := testutil.TempDir(t)
	s := &Service{Config: &config.Config{StateDir: dir}}
	lxc := Profile{ID: "11111111-1111-4111-8111-111111111111", Kind: "lxc"}
	compose := Profile{ID: "22222222-2222-4222-8222-222222222222", Kind: "compose"}
	if c, l := s.startFailure(lxc); c != "" || l != "" {
		t.Fatalf("no record: got %q %q", c, l)
	}
	logs := filepath.Join(dir, "startlogs")
	if err := os.Mkdir(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(p Profile, text string) {
		if err := os.WriteFile(filepath.Join(logs, p.ID+".start"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(lxc, "network")
	if c, l := s.startFailure(lxc); c != "network" || l != filepath.Join(logs, lxc.ID+".log") {
		t.Fatalf("lxc: got %q %q", c, l)
	}
	write(compose, "port")
	if c, l := s.startFailure(compose); c != "port" || l != "" {
		t.Fatalf("a taken port: %q %q", c, l)
	}
	write(compose, "unhealthy")
	if c, l := s.startFailure(compose); c != "unhealthy" || l != "" {
		t.Fatalf("compose: got %q %q", c, l)
	}
	write(lxc, "<b>pw=x</b>")
	if c, _ := s.startFailure(lxc); c != "unknown" {
		t.Fatalf("an unknown word is reported as unknown, got %q", c)
	}
	write(lxc, "network                 and more text past the limit")
	if c, _ := s.startFailure(lxc); c != "" {
		t.Fatalf("an oversized record is not read, got %q", c)
	}
	// A link in place of the record is not followed.
	os.Remove(filepath.Join(logs, lxc.ID+".start"))
	target := filepath.Join(dir, "elsewhere")
	os.WriteFile(target, []byte("gate"), 0o600)
	os.Symlink(target, filepath.Join(logs, lxc.ID+".start"))
	if c, _ := s.startFailure(lxc); c != "" {
		t.Fatalf("a link is not followed, got %q", c)
	}
	if c, _ := s.startFailure(Profile{ID: "../x", Kind: "lxc"}); c != "" {
		t.Fatal("an invalid ID is not used in a path")
	}
}
