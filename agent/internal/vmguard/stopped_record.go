package vmguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

const stoppedRecordLimit = 2048
const orderProtocol = "nodecontrol/stopped-vm-record/1"

// Strictly private on-disk format. No address, path, XML or session.
type recordedOrder struct {
	Request, Initiator string
	Offer              DiskOffer
	From, To           string
}

func (recordedOrder) String() string     { return "[private stopped VM record]" }
func (r recordedOrder) GoString() string { return r.String() }

func orderName(request string) string { return ".vm-" + request + ".order" }

// Both modes bind local records to the protected boot enrollment.
// Each record type has its own protocol, filename and payload.
type vmRecords struct {
	layout catalog
	system localSystem
}

func (c *StoppedCatalog) records() vmRecords { return vmRecords{c.layout, c.system} }

// This checksum detects corruption and records copied into a different
// context. Trust requires the independent enrollment and protected vault.
// Both endpoint decisions and live authorization are still mandatory.
func (c vmRecords) encodeRecord(protocol string, record any, id object) ([]byte, error) {
	raw, err := json.Marshal(record)
	if err != nil || len(raw)+sha256.Size > stoppedRecordLimit {
		return nil, ErrTransfer
	}
	header, err := json.Marshal(struct {
		Protocol, Boot, Node, Authority string
		RuntimeGID                      uint32
		File                            object
	}{protocol, c.layout.Boot, c.layout.Node, c.layout.Authority, c.layout.RuntimeGID, id})
	if err != nil {
		return nil, ErrTransfer
	}
	sum := sha256.Sum256(append(header, raw...))
	return append(raw, sum[:]...), nil
}

func (c *StoppedCatalog) readOrder(dir *os.File, request string) (StoppedOrder, error) {
	var r recordedOrder
	if !canonical(request) || c.records().readRecord(dir, orderName(request), orderProtocol, &r) != nil || r.Request != request {
		return StoppedOrder{}, ErrTransfer
	}
	from, a := digest32(r.From)
	to, b := digest32(r.To)
	if !a || !b {
		return StoppedOrder{}, ErrTransfer
	}
	return StoppedOrder{r.Request, r.Initiator, r.Offer, from, to}, nil
}

func (c vmRecords) readRecord(dir *os.File, name, protocol string, record any) error {
	fd := int(dir.Fd())
	var st unix.Statx_t
	if unix.Statx(fd, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_SIZE, &st) != nil ||
		st.Mask&unix.STATX_SIZE == 0 || st.Size <= sha256.Size || st.Size > stoppedRecordLimit {
		return ErrTransfer
	}
	f, id, err := heldChild(fd, name, false, st.Size)
	if err != nil {
		return ErrTransfer
	}
	defer f.Close()
	before, err := diskStamp(f, st.Size)
	if err != nil || !privateObject(f, id, c.system, 0600) || before.Object != id {
		return ErrTransfer
	}
	raw, err := io.ReadAll(io.LimitReader(f, stoppedRecordLimit+1))
	if err != nil || len(raw) != int(st.Size) || json.Unmarshal(raw[:len(raw)-sha256.Size], record) != nil {
		return ErrTransfer
	}
	exact, err := c.encodeRecord(protocol, record, id)
	if err != nil || !bytes.Equal(exact, raw) {
		return ErrTransfer
	}
	again, now, err := heldChild(fd, name, false, st.Size)
	if err != nil {
		return ErrTransfer
	}
	defer again.Close()
	after, err := diskStamp(again, st.Size)
	if err != nil || now != id || after != before {
		return ErrTransfer
	}
	return nil
}

// remember records a locally agreed order before confirmation. The source
// must already be fenced. The receiving slot must still be empty, even on
// return. A retry can confirm the exact published record, never replace it.
func (c *StoppedCatalog) remember(ctx context.Context, o StoppedOrder) error {
	if c == nil || ctx.Err() != nil || !c.layout.valid() || !canonical(o.Request) {
		return ErrTransfer
	}
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return ErrTransfer
	}
	defer v.dir.Close()
	selection, err := c.selectLocal(o)
	if err != nil {
		return ErrTransfer
	}
	fd := int(v.dir.Fd())
	var st unix.Stat_t
	switch unix.Fstatat(fd, orderName(o.Request), &st, unix.AT_SYMLINK_NOFOLLOW) {
	case nil:
		if v.dir.Sync() != nil {
			return ErrTransfer
		}
		return c.Current(ctx, o)
	case unix.ENOENT:
	default:
		return ErrTransfer
	}
	return selection.beforeTransfer(v, func() error { return c.publishOrder(ctx, v, o) })
}

func (c *StoppedCatalog) publishOrder(ctx context.Context, v vault, o StoppedOrder) error {
	record := recordedOrder{o.Request, o.Initiator, o.Offer, hex.EncodeToString(o.From[:]), hex.EncodeToString(o.To[:])}
	if ctx.Err() != nil || c.records().publishRecord(ctx, v.dir, orderName(o.Request), orderProtocol, record, false) != nil {
		return ErrTransfer
	}
	return c.Current(ctx, o)
}

// Agreement is allowed only before preparation. Resume requires a different
// position check against the original, already agreed order.
func (selection stoppedSelection) beforeTransfer(v vault, fn func() error) error {
	e := selection.endpoint
	phase, _, grant, err := (migration.Ledger{Dir: v.path(), Node: e.ledger.Node}).Inspect(e.intent.Workload)
	if err != nil {
		return ErrTransfer
	}
	if e.sending {
		if phase != "fenced" || grant != e.intent {
			return ErrTransfer
		}
	} else {
		if e.prior == (migration.Grant{}) {
			if phase != "" {
				return ErrTransfer
			}
		} else if phase != "transferred" || grant != e.prior {
			return ErrTransfer
		}
		slot := selection.target.Slot
		dir, err := slot.holdDirectory()
		if err != nil {
			return ErrTransfer
		}
		defer dir.Close()
		if !slot.vacant(dir) {
			return ErrTransfer
		}
	}
	return fn()
}

// Only a withdrawal under the exclusive directory lock may replace a record.
// Every other caller must read back the winner and verify the exact contents.
func (c vmRecords) publishRecord(ctx context.Context, dir *os.File, name, protocol string, record any, withdraw bool) error {
	if filepath.Base(name) != name || name == "." || name == ".." {
		return ErrTransfer
	}
	fd := int(dir.Fd())
	f, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", fd), ".vm-order-")
	if err != nil {
		return ErrTransfer
	}
	published := false
	defer func() {
		if !published {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	id, err := identify(int(f.Fd()), false, 0)
	if err != nil || !privateObject(f, id, c.system, 0600) {
		return ErrTransfer
	}
	payload, err := c.encodeRecord(protocol, record, id)
	if err != nil {
		return ErrTransfer
	}
	n, err := f.Write(payload)
	if err != nil || n != len(payload) || f.Sync() != nil || f.Close() != nil || ctx.Err() != nil {
		return ErrTransfer
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if withdraw {
		flags = 0
	}
	if err := unix.Renameat2(fd, filepath.Base(f.Name()), fd, name, flags); err != nil {
		if withdraw || err != unix.EEXIST {
			return ErrTransfer
		}
	} else {
		published = true
	}
	return dir.Sync()
}
