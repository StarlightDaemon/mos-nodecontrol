package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func vmTask() StoppedVM {
	g := migration.Grant{VM: true, KeepStopped: true, Transaction: uuid.NewString(), Workload: uuid.NewString(), Source: uuid.NewString(), Destination: uuid.NewString(), Epoch: 2, Digest: strings.Repeat("3", 64)}
	offer := vmguard.DiskOffer{Grant: g, Manifest: artifact.Manifest{Length: 1 << 20, SHA256: strings.Repeat("4", 64)}}
	o := vmguard.StoppedOrder{Request: uuid.NewString(), Initiator: uuid.NewString(), Offer: offer, From: [32]byte{1}, To: [32]byte{2}}
	return StoppedVM{g.Destination, strings.Repeat("5", 64), strings.Repeat("6", 64), o, [32]byte{7}}
}

func vmOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestStoppedVMTaskRejectsUnexpectedInputs(t *testing.T) {
	j := vmTask()
	payload, err := j.payload()
	vmOK(t, err)
	job, err := stoppedInput(payload)
	if err != nil || job != j {
		t.Fatal("failed round trip", err)
	}
	for _, raw := range []string{"", payload + " ", payload[:len(payload)-1], strings.Repeat(" ", 5000), `{"Version":1,` + payload[1:], `{"extra":true,` + payload[1:], strings.Replace(payload, "Version", "version", 1), strings.Replace(payload, "move-stopped-vm", "move", 1)} {
		if _, err = stoppedInput(raw); err != ErrVMTask {
			t.Fatal("accepted noncanonical job")
		}
	}
	for _, edit := range []func(*StoppedVM){
		func(v *StoppedVM) { v.Order.Offer.Grant.KeepStopped = false },
		func(v *StoppedVM) { v.Order.Offer.Grant.VM = false },
		func(v *StoppedVM) { v.Order.Offer.Grant.Epoch = 1 },
		func(v *StoppedVM) { v.Order.Offer.Grant.Digest = "opaque" },
		func(v *StoppedVM) { v.Order.Offer.Manifest.Length = 123 },
		func(v *StoppedVM) { v.Order.Offer.Manifest.SHA256 = "marker" },
		func(v *StoppedVM) { v.Node = v.Order.Initiator },
		func(v *StoppedVM) { v.Principal = "test operator" },
		func(v *StoppedVM) { v.AccessReview = "" },
		func(v *StoppedVM) { v.Order.Initiator = v.Node },
		func(v *StoppedVM) { v.Order.Request = uuid.Nil.String() },
		func(v *StoppedVM) { v.Order.From = v.Order.To },
		func(v *StoppedVM) { v.Order.To = [32]byte{} },
		func(v *StoppedVM) { v.Revision = [32]byte{} },
	} {
		changed := j
		edit(&changed)
		if _, err = changed.payload(); err != ErrVMTask {
			t.Fatal("accepted invalid task")
		}
	}
	var absent *Service
	if _, err = absent.EnqueueStoppedVM(t.Context(), j); err != ErrVMTask {
		t.Fatal("missing pool accepted")
	}
	if _, err = absent.RunningStoppedVM(t.Context(), Task{}, payload); err != ErrVMTask {
		t.Fatal("missing task verified")
	}
	if _, err = absent.Enqueue(j.actor(), j.Order.Request, MoveStoppedVM, payload); err != ErrVMTask {
		t.Fatal("generic queue accepted VM job")
	}
}

func TestStoppedVMTaskLinksAndPrivacy(t *testing.T) {
	for _, from := range []string{"dashboard", "source", "local"} {
		t.Run(from, func(t *testing.T) {
			j := vmTask()
			g := j.Order.Offer.Grant
			switch from {
			case "local":
				j.Order.Initiator = j.Node
				j.AccessReview = ""
			case "source":
				j.Order.Initiator = g.Source
			}
			raw, err := j.payload()
			vmOK(t, err)
			db, err := Open(storeDir(t))
			vmOK(t, err)
			defer db.Close()
			task, err := db.submit(j.actor(), j.Order.Request, MoveStoppedVM, raw)
			vmOK(t, err)
			for _, actor := range []string{g.Source, g.Destination, j.Order.Initiator} {
				rows, err := db.linkTasks(t.Context(), actor)
				if err != nil || len(rows) != 1 || rows[0].ID != task.ID || !rows[0].Move || rows[0].Profile != g.Workload {
					t.Fatal("unreported affected task", err)
				}
			}
			if rows, err := db.linkTasks(t.Context(), uuid.NewString()); err != nil || len(rows) > 0 {
				t.Fatal("unrelated peer")
			}
			tasks, err := db.List()
			vmOK(t, err)
			detail, err := db.Get(task.ID)
			vmOK(t, err)
			if len(tasks) != 1 || tasks[0].Destination != g.Destination || tasks[0].WorkloadID != g.Workload || tasks[0].Transaction != g.Transaction || detail.WorkloadID != g.Workload {
				t.Fatal("incomplete task projection")
			}
			for _, v := range []any{j, tasks, detail} {
				data, err := json.Marshal(v)
				vmOK(t, err)
				text := string(data) + fmt.Sprintf("%v %+v %#v", v, v, v)
				for _, s := range []string{j.Principal, j.AccessReview, g.Digest, j.Order.Offer.Manifest.SHA256, "Revision", "Manifest"} {
					if s != "" && strings.Contains(text, s) {
						t.Fatal("private job input disclosed")
					}
				}
			}
			vmOK(t, db.Cancel(task.ID))
			if rows, err := db.linkTasks(t.Context(), g.Source); err != nil || len(rows) != 0 {
				t.Fatal("completed task still active")
			}
		})
	}
}

func vmPool(t *testing.T) *config.Config {
	t.Helper()
	root := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.PoolsRoot = root
	cfg.LogPool = "pool"
	cfg.MountInfoPath = filepath.Join(root, "mountinfo")
	pool := cfg.PoolMountPath()
	vmOK(t, os.Mkdir(pool, 0700))
	var st unix.Statx_t
	vmOK(t, unix.Statx(unix.AT_FDCWD, pool, 0, unix.STATX_MNT_ID, &st))
	testutil.WriteFile(t, cfg.MountInfoPath, fmt.Sprintf("%d 1 1:1 / %s rw - ext4 pool rw\n", st.Mnt_id, pool))
	return cfg
}

func TestStoppedVMTaskRecoversOnlyWhileCurrent(t *testing.T) {
	j := vmTask()
	raw, err := j.payload()
	vmOK(t, err)
	cfg := vmPool(t)
	ctx := t.Context()
	open := func() *Service {
		s := NewService(cfg, nil)
		s.db, s.anchor, err = s.openPool()
		vmOK(t, err)
		vmOK(t, s.db.recover())
		return s
	}
	closeDB := func(s *Service) { vmOK(t, s.db.Close()); s.anchor.Close() }
	s := open()
	task, err := s.EnqueueStoppedVM(ctx, j)
	vmOK(t, err)
	same, err := s.EnqueueStoppedVM(ctx, j)
	if err != nil || same.Fresh || same.ID != task.ID {
		t.Fatal("lost idempotency", err)
	}
	query := j
	query.Revision = [32]byte{}
	if found, ok, err := s.FindStoppedVM(ctx, query); err != nil || !ok || found.ID != task.ID {
		t.Fatal("lost task not found", err)
	}
	query.Principal = strings.Repeat("b", 64)
	if _, _, err := s.FindStoppedVM(ctx, query); err != ErrConflict {
		t.Fatal("account substitution")
	}
	query.Order.Request = uuid.NewString()
	if _, found, err := s.FindStoppedVM(ctx, query); err != nil || found {
		t.Fatal("new request matched unrelated job")
	}
	changed := j
	changed.Revision[1] = 9
	if _, err = s.EnqueueStoppedVM(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatal("changed inputs reused a request")
	}
	task.State = "running"
	blocked := func(s *Service, task Task, raw string) {
		t.Helper()
		if _, err := s.RunningStoppedVM(ctx, task, raw); err != ErrVMTask {
			t.Fatal("accepted stale approval")
		}
	}
	blocked(s, task, raw)
	vmOK(t, s.db.change(task.ID, "queued", "running", 10, "worker started"))
	blocked(s, task, raw)
	ctx, stop := vmContext(t.Context(), s.db, task.ID)
	defer stop()
	if got, err := s.RunningStoppedVM(ctx, task, raw); err != nil || got != j {
		t.Fatal("missing current job", err)
	}
	closeDB(s)
	s = open()
	defer closeDB(s)
	blocked(s, task, raw)
	vmOK(t, s.db.change(task.ID, "queued", "running", 10, "worker restarted"))
	blocked(s, task, raw)
	ctx, finish := vmContext(t.Context(), s.db, task.ID)
	defer finish()
	if got, err := s.RunningStoppedVM(ctx, task, raw); err != nil || got != j {
		t.Fatal("missing recovered job", err)
	}
	other, err := changed.payload()
	vmOK(t, err)
	blocked(s, task, other)
	_, err = s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", other, task.ID)
	vmOK(t, err)
	blocked(s, task, raw)
	_, err = s.db.db.Exec("UPDATE inputs SET payload=? WHERE task=?", raw, task.ID)
	vmOK(t, err)
	expired, cancel := context.WithTimeout(ctx, -time.Second)
	defer cancel()
	if _, err = s.RunningStoppedVM(expired, task, raw); err != ErrVMTask {
		t.Fatal("expired context")
	}
	finish()
	ctx = context.WithoutCancel(ctx)
	blocked(s, task, raw)
	ctx, done := vmContext(t.Context(), s.db, task.ID)
	defer done()
	testutil.WriteFile(t, cfg.MountInfoPath, "")
	blocked(s, task, raw)
	if _, err = s.EnqueueStoppedVM(ctx, j); err != ErrVMTask {
		t.Fatal("detached task pool accepted")
	}
}
