package vmguard

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

func requestConflictingWriter(t *testing.T, path string) {
	t.Helper()
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err == nil {
		unix.Close(fd)
		t.Fatal("writer entered while lease was held")
	}
	if err != unix.EWOULDBLOCK {
		t.Fatal("wrong refusal", err)
	}
}

func TestDiskLeaseAlreadyOpenWriter(t *testing.T) {
	p := newPair(t)
	must(t, p.guard.Fence(p.intent, inert{}))
	// No flock and no write. Both the contents and observed stamps stay
	// unchanged. An advisory lock and a before/after hash cannot see this.
	writable, err := os.OpenFile(p.src.d.disk, os.O_WRONLY, 0)
	must(t, err)
	defer writable.Close()
	offer, err := p.stream(t.Context(), func(DiskOffer, *io.SectionReader) error {
		t.Fatal("disclosed data to a transport while busy")
		return nil
	})
	if err != ErrBusy || offer != (DiskOffer{}) {
		t.Fatal("writer was not detected", err)
	}
	must(t, p.guard.WithFenced(p.intent, func() error { return nil }))
	must(t, writable.Close())
	reader, err := os.Open(p.src.d.disk)
	must(t, err)
	defer reader.Close()
	p.seal(t)
}

func TestDiskLeaseWriterDuringStalledStream(t *testing.T) {
	if os.Getenv("NC_TEST_LEASE_WRITER") == "yes" {
		// Open only the synthetic raw disk in the test child's working
		// directory. Never create a file or modify the contents.
		f, err := os.OpenFile("root.raw", os.O_WRONLY, 0)
		must(t, err)
		must(t, f.Close())
		return
	}
	p := newPair(t)
	must(t, p.guard.Fence(p.intent, inert{}))
	path := p.src.d.disk
	if filepath.Base(path) != "root.raw" {
		t.Fatal("unexpected synthetic path")
	}
	exe, err := os.Executable()
	must(t, err)
	called := false
	offer, err := p.stream(t.Context(), func(_ DiskOffer, r *io.SectionReader) error {
		called = true
		var b [16]byte
		_, err := r.ReadAt(b[:], 0)
		must(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDiskLeaseWriterDuringStalledStream$")
		cmd.Dir = filepath.Dir(path)
		cmd.Env = []string{"NC_TEST_LEASE_WRITER=yes", "NODECONTROL_LAN=off", "GORACE=atexit_sleep_ms=0"}
		must(t, cmd.Run())
		if n, err := r.ReadAt(b[:], 0); err == nil || n != 0 {
			t.Fatal("read after writer conflict")
		}
		// A transport ignoring the failed read cannot validate the offer.
		return nil
	})
	if !called || err == nil || offer != (DiskOffer{}) {
		t.Fatal("verified contested transfer")
	}
	must(t, p.guard.WithFenced(p.intent, func() error { return nil }))
	if _, err := p.guard.ReserveStart(); err == nil {
		t.Fatal("conflict allowed a start")
	}
	p.seal(t)
}

func TestDiskLeaseHandover(t *testing.T) {
	x := newStaging(t)
	ready, err := x.prepare(t, x.verified(t))
	must(t, err)
	dst := x.inspectFinal(t, ready)
	writer, err := os.OpenFile(x.src.d.disk, os.O_RDWR, 0)
	must(t, err)
	defer writer.Close()
	if g, err := x.handover(t.Context(), x.offer); err == nil || g != (migration.Grant{}) {
		t.Fatal("granted despite busy source")
	}
	must(t, writer.Close())
	called := false
	g, err := x.stopped().handover(t.Context(), x.receiver.Node, exclusive{a: x.src.a}, x.offer, func() error {
		called = true
		requestConflictingWriter(t, x.src.d.disk)
		return nil
	})
	if err == nil || g != (migration.Grant{}) || !called {
		t.Fatal("granted during conflict")
	}
	must(t, x.guard.WithFenced(x.intent, func() error { return nil }))
	for _, guard := range []migration.VMGuard{x.guard, dst} {
		if _, err := guard.ReserveStart(); err == nil {
			t.Fatal("unexpected start permission")
		}
	}
	g, err = x.handover(t.Context(), x.offer)
	must(t, err)
	if g != x.offer.Grant {
		t.Fatal("lost decision")
	}
	// Once committed, replay of this exact decision needs no fresh read.
	held, err := os.OpenFile(x.src.d.disk, os.O_WRONLY, 0)
	must(t, err)
	defer held.Close()
	if again, err := x.handover(t.Context(), x.offer); err != nil || again != g {
		t.Fatal("lost acknowledged release")
	}
}

func TestDiskLeaseIndependentFiles(t *testing.T) {
	acquire := func(ctx context.Context) (fixture, *diskLease) {
		x := newFixture(t)
		f, err := os.Open(x.d.disk)
		must(t, err)
		d, err := leaseDisk(ctx, f, int64(x.a.Bytes))
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		t.Cleanup(d.close)
		return x, d
	}
	first, one := acquire(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	second, two := acquire(ctx)
	requestConflictingWriter(t, first.d.disk)
	select {
	case <-one.done:
	case <-time.After(3 * time.Second):
		t.Fatal("conflict left a pending writer")
	}
	if one.current() || !two.current() {
		t.Fatal("notification crossed disks")
	}
	if _, err := two.section().Read(make([]byte, 10)); err != nil {
		t.Fatal("unrelated disk refused")
	}
	cancel()
	select {
	case <-two.done:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled lease held open")
	}
	if n, err := two.ReadAt(make([]byte, 1), 0); err == nil || n != 0 {
		t.Fatal("canceled lease returned bytes")
	}
	f, err := os.OpenFile(second.d.disk, os.O_WRONLY|unix.O_NONBLOCK, 0)
	must(t, err)
	must(t, f.Close())
}

func TestDiskLeaseForcedLoss(t *testing.T) {
	x := newFixture(t)
	f, err := os.Open(x.d.disk)
	must(t, err)
	d, err := leaseDisk(t.Context(), f, int64(x.a.Bytes))
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	defer d.close()
	if n, err := d.ReadAt(make([]byte, 1), d.size); err == nil || n != 0 {
		t.Fatal("out-of-bounds read")
	}
	_, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
	must(t, err)
	if n, err := d.section().Read(make([]byte, 1)); err == nil || n != 0 || d.current() {
		t.Fatal("relied on signal alone")
	}
}
