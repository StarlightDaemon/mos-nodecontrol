package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A missing interpreter is named before any helper runs (HARDENING H6,
// platform review D4).
func TestMissingPythonIsNamed(t *testing.T) {
	old := Python
	t.Cleanup(func() { Python = old })
	dir := testutil.TempDir(t)
	Python = filepath.Join(dir, "python3")
	if err := HelperPython(); err == nil || !strings.Contains(err.Error(), "Python 3 is missing at "+Python) {
		t.Fatal(err)
	}
	if err := os.WriteFile(Python, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if HelperPython() == nil {
		t.Fatal("a file that cannot run was accepted")
	}
	if err := os.Chmod(Python, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := HelperPython(); err != nil {
		t.Fatal(err)
	}
	Python = filepath.Join(dir, "missing")
	r := runtimeAdapter{s: &Service{}, p: Profile{Kind: "lxc"}}
	if err := r.invoke("export", migration.Grant{}, nil, nil); err == nil || !strings.Contains(err.Error(), "Python 3 is missing") {
		t.Fatal("runtime step:", err)
	}
}
