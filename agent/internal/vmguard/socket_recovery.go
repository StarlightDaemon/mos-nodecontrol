package vmguard

import (
	"crypto/sha256"
	"encoding/json"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

type socketRequest struct {
	request  string
	plan     migration.LivePlan
	uid, gid uint32
	source   bool
}

func (socketRequest) String() string     { return "[local VM socket request]" }
func (q socketRequest) GoString() string { return q.String() }

func (e LiveEndpoint) socketRequest(uid, gid uint32, source bool) socketRequest {
	return socketRequest{e.Approval.Request, e.Approval.Plan, uid, gid, source}
}

func (q socketRequest) access() uint16 {
	if q.source {
		return 1
	}
	return 3
}

// Keep the record outside the receiver's writable directory. Its integrity
// relies on service ownership of the root and file. The digest binds the
// original file itself and avoids storing guest, peer or approval details.
func (d *socketDirectory) recordName() string { return d.folder + ".hold" }

func (d *socketDirectory) digest(file object) ([sha256.Size]byte, error) {
	raw, err := json.Marshal(struct {
		Version         int
		Request         string
		Plan            migration.LivePlan
		UID, GID        uint32
		Source          bool
		Root, Job, File object
	}{1, d.request, d.plan, d.uid, d.gid, d.source, d.base, d.job, file})
	if err != nil {
		return [sha256.Size]byte{}, ErrObservation
	}
	return sha256.Sum256(raw), nil
}

func (d *socketDirectory) writeRecord() error {
	fd, err := unix.Openat2(int(d.parent.Fd()), d.recordName(), &unix.OpenHow{
		Flags: unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC | unix.O_NOFOLLOW, Mode: 0600,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return ErrObservation
	}
	f := os.NewFile(uintptr(fd), "VM socket access record")
	defer f.Close()
	file, err := identify(fd, false, 0)
	if err != nil || file.Mount != d.base.Mount || !privateObject(f, file, d.root.host, 0600) {
		return ErrObservation
	}
	sum, err := d.digest(file)
	if err != nil {
		return ErrObservation
	}
	if n, err := f.Write(sum[:]); err != nil || n != len(sum) || f.Sync() != nil || d.parent.Sync() != nil {
		return ErrObservation
	}
	d.record = file
	return nil
}

func (d *socketDirectory) readRecord() (object, error) {
	f, file, err := heldChild(int(d.parent.Fd()), d.recordName(), false, sha256.Size)
	if err != nil {
		return object{}, ErrObservation
	}
	defer f.Close()
	if file.Mount != d.base.Mount || !privateObject(f, file, d.root.host, 0600) {
		return object{}, ErrObservation
	}
	want, err := d.digest(file)
	if err != nil {
		return object{}, ErrObservation
	}
	var got [sha256.Size]byte
	if n, err := f.ReadAt(got[:], 0); err != nil || n != len(got) || got != want {
		return object{}, ErrObservation
	}
	return file, nil
}

func (d *socketDirectory) recordOK() bool {
	file, err := d.readRecord()
	return err == nil && file == d.record
}

// RevokeInterruptedSockets removes one recorded directory grant after a
// worker has exited. This local operation confers no migration authority.
// It neither disconnects an existing stream nor proves native release.
func (e LiveEndpoint) RevokeInterruptedSockets(source bool) error {
	host, err := localLaunchHost()
	if err != nil || !vmName.MatchString(e.Name) {
		return ErrObservation
	}
	return e.revokeInterrupted(host, nativeRoot, source)
}

func (e LiveEndpoint) revokeInterrupted(host launchHost, base string, source bool) error {
	scope, err := host.scope()
	if err != nil {
		return ErrObservation
	}
	defer scope.close()
	g, _, err := scope.approved(e.Name)
	if err != nil || g.Workload != e.Approval.Plan.Workload || g.Approval.Bytes != e.Approval.Plan.Bytes {
		return ErrObservation
	}
	r := socketRoot{host.system, base}
	return r.revokeInterrupted(e.socketRequest(g.Approval.RuntimeUID, scope.set.gid, source), scope.recheck)
}

func (r socketRoot) revokeInterrupted(q socketRequest, current func() error) error {
	d, err := r.lock(q, false)
	if err != nil {
		return ErrObservation
	}
	defer d.release()
	if current == nil || current() != nil {
		return ErrObservation
	}
	// A second interruption may have left either a private directory
	// or the original named entry with its effective mask already clear.
	if d.recheck(0) != nil {
		if d.recheck(q.access()) != nil && d.checkMask(q.access(), 0) != nil {
			return ErrObservation
		}
		if d.revoke() != nil {
			return ErrObservation
		}
	}
	if d.dir.Sync() != nil || current() != nil {
		return ErrObservation
	}
	return d.recheck(0)
}
