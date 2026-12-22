package vmguard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func TestStoppedCatalogRecordIntegrity(t *testing.T) {
	for _, name := range []string{"copied", "link", "symbolic", "fifo", "mode", "xattr", "oversize", "truncated", "corrupt", "relabeled", "misplaced", "moved vault", "restored vault", "disk", "parent", "mount", "wrong boot", "wrong node", "runtime group"} {
		t.Run(name, func(t *testing.T) {
			p := permissionCase(t, "source")
			a, b := p.localBooks(t)
			if name == "parent" {
				a = b
			}
			o, ctx := p.source.Order, t.Context()
			c := a.open(t)
			must(t, c.remember(ctx, o))
			path := filepath.Join(a.ledger.Dir, orderName(o.Request))
			other := path + ".saved"
			data, err := os.ReadFile(path)
			must(t, err)
			switch name {
			case "copied":
				must(t, os.Rename(path, other))
				must(t, os.WriteFile(path, data, 0600))
			case "link":
				must(t, os.Link(path, other))
			case "symbolic":
				must(t, os.Rename(path, other))
				must(t, os.Symlink(other, path))
			case "fifo":
				must(t, os.Rename(path, other))
				must(t, unix.Mkfifo(path, 0600))
			case "mode":
				must(t, os.Chmod(path, 0640))
			case "xattr":
				must(t, unix.Setxattr(path, "user.changed", []byte("test"), 0))
			case "oversize":
				must(t, os.Truncate(path, stoppedRecordLimit+1))
			case "truncated":
				must(t, os.Truncate(path, int64(len(data)-1)))
			case "corrupt":
				data[len(data)-1] ^= 1
				must(t, os.WriteFile(path, data, 0600))
			case "relabeled":
				o.Request = uuid.NewString()
				must(t, os.Rename(path, filepath.Join(a.ledger.Dir, orderName(o.Request))))
			case "misplaced":
				o.Initiator = uuid.NewString()
				if c.Current(ctx, o) == nil || c.remember(ctx, o) == nil {
					t.Fatal("overwrote same request")
				}
				if got, err := c.Resolve(ctx, o.Request); err != nil || got != p.source.Order {
					t.Fatal("original lost")
				}
				return
			case "moved vault", "restored vault":
				old := a.ledger.Dir + ".old"
				must(t, os.Rename(a.ledger.Dir, old))
				must(t, os.Mkdir(a.ledger.Dir, 0700))
				must(t, os.Rename(filepath.Join(old, filepath.Base(path)), path))
				if name == "restored vault" {
					c = a.open(t)
				}
			case "disk":
				must(t, os.Rename(p.src.d.disk, p.src.d.disk+".saved"))
				rawFile(t, p.src.d.disk, p.src.a)
			case "parent":
				dir := filepath.Dir(p.dst.d.disk)
				must(t, os.Rename(dir, dir+".saved"))
				must(t, os.Mkdir(dir, 0700))
				must(t, unix.Setxattr(dir, access, aclBytes(p.dst.a.RuntimeUID, true), 0))
				c = a.open(t)
			case "mount":
				must(t, os.WriteFile(p.src.s.mountinfo, nil, 0600))
			case "wrong boot":
				a.host.boot = uuid.NewString()
				c = a.open(t)
			case "wrong node":
				a.ledger.Node = uuid.NewString()
				c = a.open(t)
			case "runtime group":
				c, err = a.host.stoppedCatalog(a.ledger, 61003, []StoppedLocation{a.loc})
				must(t, err)
			}
			if got, err := c.Resolve(ctx, o.Request); err != ErrTransfer || got != (StoppedOrder{}) {
				t.Fatal("unsafe record resolved")
			}
			if c.Current(ctx, o) == nil || c.remember(ctx, o) == nil {
				t.Fatal("unsafe record replaced")
			}
			if name == "moved vault" || name == "restored vault" {
				// The original ledger moved with the directory. Check it
				// there, and verify the replacement acquired no ownership.
				old := p.owner
				old.Dir += ".old"
				phase, _, g, err := old.Inspect(p.intent.Workload)
				if err != nil || phase != "fenced" || g != p.intent {
					t.Fatal("lost original fence", err)
				}
				if phase, _, _, err := p.owner.Inspect(p.intent.Workload); err != nil || phase != "" {
					t.Fatal("created replacement ledger")
				}
				return
			}
			p.positions(t, "fenced", "")
		})
	}
}

func TestStoppedCatalogNoDecisionOrSecrets(t *testing.T) {
	p := permissionCase(t, "dashboard")
	a, b := p.localBooks(t)
	o, ctx := p.source.Order, t.Context()
	for _, book := range []localBook{a, b} {
		c := book.open(t)
		must(t, c.remember(ctx, o))
		path := filepath.Join(book.ledger.Dir, orderName(o.Request))
		data, err := os.ReadFile(path)
		must(t, err)
		if len(data) > stoppedRecordLimit {
			t.Fatal("unbounded record")
		}
		info, err := os.Stat(path)
		must(t, err)
		if info.Mode() != 0600 {
			t.Fatal("record permissions")
		}
		for _, private := range []string{book.ledger.Dir, book.loc.Definition.disk, book.loc.Approval.Name, book.loc.Approval.UUID, book.host.boot, p.source.Principal, "<domain", "private-disk-marker"} {
			if bytes.Contains(data, []byte(private)) {
				t.Fatal("unneeded data in order")
			}
		}
		for _, obj := range []any{*c, c, book.loc, o} {
			raw, err := json.Marshal(obj)
			must(t, err)
			if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %+v %#v", obj, obj, obj), o.Offer.Grant.Workload) {
				t.Fatal("catalog exposed")
			}
		}
		if _, err := os.Stat(filepath.Join(book.ledger.Dir, ".vm-"+o.Offer.Grant.Transaction+".decision")); !os.IsNotExist(err) {
			t.Fatal("order made a decision")
		}
	}
	p.positions(t, "fenced", "")
}

func TestStoppedCatalogConcurrentRequests(t *testing.T) {
	p := permissionCase(t, "dashboard")
	a, _ := p.localBooks(t)
	c, ctx := a.open(t), t.Context()
	type result struct {
		o   StoppedOrder
		err error
	}
	ready := make(chan struct{})
	out := make(chan result, 12)
	for i := range cap(out) {
		o := p.source.Order
		if i%2 != 0 {
			o.Initiator = p.owner.Node
		}
		go func() { <-ready; out <- result{o, c.remember(ctx, o)} }()
	}
	close(ready)
	success, refused := map[StoppedOrder]int{}, map[StoppedOrder]int{}
	for range cap(out) {
		resp := <-out
		if resp.err == nil {
			success[resp.o]++
		} else {
			refused[resp.o]++
		}
	}
	o, err := c.Resolve(ctx, p.source.Order.Request)
	must(t, err)
	if len(success) != 1 || len(refused) != 1 || success[o] != cap(out)/2 || refused[o] != 0 {
		t.Fatal("ambiguous order publication")
	}
	must(t, p.guard.WithFenced(p.intent, func() error { return c.Current(ctx, o) }))
	canceled, stop := context.WithCancel(ctx)
	stop()
	if c.Current(canceled, o) == nil || c.remember(canceled, o) == nil {
		t.Fatal("ignored cancellation")
	}
	files, err := filepath.Glob(filepath.Join(a.ledger.Dir, ".vm-*"))
	must(t, err)
	if len(files) != 1 {
		t.Fatal("left intermediate files")
	}
}
