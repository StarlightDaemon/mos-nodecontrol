package vmguard

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testSockets(t *testing.T, source bool) (*socketPair, [2]*net.UnixListener) {
	t.Helper()
	r := testSocketRoot(t)
	uid, gid := uint32(61001), uint32(61002)
	if !source {
		// Simulate the native binder with our own test process. Production
		// requires an independent non-root runtime from the boot catalog.
		uid, gid = r.host.uid, r.host.gid
	}
	p, err := r.prepare(socketRequest{request: uuid.NewString(), uid: uid, gid: gid, source: source})
	must(t, err)
	t.Cleanup(func() { _ = p.close(nil) })
	var listeners [2]*net.UnixListener
	if !source {
		for i := range p.ends {
			l := dataListener(t, p.dir.path(p.ends[i].name))
			l.SetUnlinkOnClose(false)
			listeners[i] = l
		}
	}
	return p, listeners
}

func TestSocketPairBothRoles(t *testing.T) {
	for _, source := range []bool{true, false} {
		p, listeners := testSockets(t, source)
		if source {
			must(t, p.dir.recheck(1))
		} else {
			must(t, p.dir.recheck(3))
			if p.current() == nil {
				t.Fatal("unsealed destination")
			}
			must(t, p.seal())
			must(t, p.dir.recheck(0))
		}
		if p.seal() == nil {
			t.Fatal("reused socket grant")
		}
		must(t, p.current())
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		peer := nativeTestPeer(t, os.Getpid())
		for _, i := range []int{1, 0} {
			s := &p.ends[i]
			name := p.dir.path(s.name)
			var other *net.UnixConn
			var err error
			if source {
				other, err = net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: name})
				must(t, err)
			}
			c, err := p.open(ctx, s)
			must(t, err)
			if !source {
				other, err = listeners[i].AcceptUnix()
				must(t, err)
			}
			must(t, peer.verify(c, name, source))
			_, err = other.Write([]byte{byte(i + 1)})
			must(t, err)
			must(t, c.SetReadDeadline(time.Now().Add(time.Second)))
			var b [1]byte
			_, err = io.ReadFull(c, b[:])
			must(t, err)
			if b[0] != byte(i+1) {
				t.Fatal("wrong stream")
			}
			must(t, other.Close())
			must(t, c.Close())
			if copy, err := p.open(ctx, s); err == nil || copy != nil {
				t.Fatal("duplicate open")
			}
		}
		for _, l := range listeners {
			if l != nil {
				must(t, l.Close())
			}
		}
		must(t, p.close(func() error { return nil }))
		if entries, err := os.ReadDir(p.dir.root.base); err != nil || len(entries) != 0 {
			t.Fatal("retained released request record")
		}
		if _, err := os.Lstat(filepath.Dir(p.dir.path("mem"))); !os.IsNotExist(err) {
			t.Fatal("retained released sockets")
		}
	}
}

func TestSocketPairPreserveOnUncertainty(t *testing.T) {
	for _, what := range []string{"unreleased", "changed during release", "changed directory", "extra entry", "link", "rights", "replaced socket", "abandoned"} {
		t.Run(what, func(t *testing.T) {
			p, _ := testSockets(t, true)
			d := p.dir
			dir := filepath.Dir(d.path("mem"))
			disk := d.path("disk")
			replace := func() {
				must(t, os.Rename(disk, disk+".old"))
				l := dataListener(t, disk)
				l.SetUnlinkOnClose(false)
				must(t, os.Rename(disk+".old", dir+".old-disk"))
			}
			releaseCalls := 0
			release := func() error {
				releaseCalls++
				switch what {
				case "unreleased":
					return ErrObservation
				case "changed during release":
					replace()
				}
				return nil
			}
			switch what {
			case "changed directory":
				must(t, os.Rename(dir, dir+".old"))
				must(t, os.Mkdir(dir, 0700))
				must(t, os.WriteFile(disk, []byte("keep"), 0600))
				dir += ".old"
			case "extra entry":
				must(t, os.WriteFile(d.path("other"), nil, 0600))
			case "link":
				must(t, os.Rename(disk, dir+".old-disk"))
				must(t, os.Symlink(dir+".old-disk", disk))
			case "rights":
				must(t, os.Chmod(disk, 0600))
			case "replaced socket":
				replace()
			case "abandoned":
				release = nil
			}
			err := p.close(release)
			if (err == nil) != (what == "abandoned") {
				t.Fatal("unexpected cleanup decision")
			}
			if (releaseCalls == 1) != (what == "unreleased" || what == "changed during release") {
				t.Fatal("unexpected release check")
			}
			if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0700 {
				t.Fatal("unsealed directory")
			}
			for _, path := range []string{disk, filepath.Join(dir, "mem")} {
				if _, err := os.Lstat(path); err != nil {
					t.Fatal("removed unverified name", err)
				}
			}
			if what == "changed directory" {
				if raw, err := os.ReadFile(disk); err != nil || string(raw) != "keep" {
					t.Fatal("changed replacement")
				}
			}
			if p.current() == nil || p.close(func() error { return nil }) == nil {
				t.Fatal("reopened stale pair")
			}
		})
	}
}

func TestSocketPairRejectsChangedReceiver(t *testing.T) {
	for _, what := range []string{"missing", "extra", "symlink", "same inode", "regular", "after seal"} {
		t.Run(what, func(t *testing.T) {
			p, _ := testSockets(t, false)
			dir := p.dir
			state, disk := dir.path("mem"), dir.path("disk")
			if what == "after seal" {
				must(t, p.seal())
			}
			if what == "extra" {
				must(t, os.WriteFile(dir.path("other"), nil, 0600))
			} else {
				must(t, os.Rename(disk, filepath.Dir(disk)+".outside"))
			}
			switch what {
			case "symlink":
				must(t, os.Symlink(state, disk))
			case "same inode":
				must(t, os.Link(state, disk))
			case "regular":
				must(t, os.WriteFile(disk, nil, 0600))
			}
			if what == "after seal" {
				if p.current() == nil {
					t.Fatal("accepted changed receiver")
				}
			} else if p.seal() == nil || p.current() == nil {
				t.Fatal("accepted invalid receiver")
			}
			must(t, dir.recheck(0))
		})
	}
}

func TestSocketPairBoundedAccept(t *testing.T) {
	p, _ := testSockets(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	result := make(chan error, 1)
	go func() { _, err := p.open(ctx, &p.ends[0]); result <- err }()
	cancel()
	if <-result == nil {
		t.Fatal("cancelled accept succeeded")
	}
	if _, err := p.open(ctx, &p.ends[0]); err == nil {
		t.Fatal("reused socket")
	}
	must(t, p.close(nil))
}
