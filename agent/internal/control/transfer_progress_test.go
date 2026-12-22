package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

func TestTransferProgressOnAuthorizedDashboards(t *testing.T) {
	x := newReceivedBox(t)
	a, b, c := x.a, x.b, newPeer(t, 3)
	link(t, a, c)
	routeAll(a, b, c)
	routeAll(b, a)
	routeAll(c, a)
	preparing, commit := make(chan struct{}), make(chan struct{})
	finish, release := make(chan struct{}), make(chan struct{})
	var once, twice sync.Once
	advance := func() { once.Do(func() { close(release) }) }
	complete := func() { twice.Do(func() { close(finish) }) }
	defer complete()
	defer advance()
	native := b.s.native
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "prepare":
			close(preparing)
			<-release
		case "activate":
			close(commit)
			<-finish
		}
		return native(r, op, g, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var job tasks.Task
	send := Command{Node: a.id.NodeID, Operation: "move", Workload: x.workload, Destination: b.id.NodeID, Key: uuid.NewString()}
	waitFor(t, func() bool { return b.s.rpc(ctx, a.id.NodeID, "command", send, &job) == nil })
	inspect := func(n testPeer) tasks.Detail {
		t.Helper()
		var d tasks.Detail
		must(t, n.s.rpc(ctx, a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "detail", Name: job.ID}, &d))
		return d
	}
	history := func(n testPeer) tasks.Task {
		t.Helper()
		var list []tasks.Task
		must(t, n.s.rpc(ctx, a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "history"}, &list))
		for _, row := range list {
			if row.ID == job.ID {
				return row
			}
		}
		t.Fatal("running move missing from history")
		return tasks.Task{}
	}
	select {
	case <-preparing:
	case <-ctx.Done():
		t.Fatal("never reached destination")
	}
	for _, task := range []tasks.Task{history(c), inspect(c).Task, history(b), inspect(b).Task} {
		p := task.Transfer
		if p == nil || p.Stage != "verifying" || p.Sent != int64(len("offline fixture")) || p.Length != p.Sent || p.Offset != 0 || task.State != "running" {
			t.Fatalf("missing or premature report %v %v", task.State, p)
		}
	}
	// An inventory grant still sees normal history. A fresh query must
	// not reveal the additional byte counts after permission is revoked.
	allowLink(t, a, c, federation.Permissions{Inventory: true})
	if inspect(c).Transfer != nil || history(c).Transfer != nil {
		t.Fatal("inventory-only read disclosed live byte counts")
	}
	req := httptest.NewRequest("GET", "/tasks/"+job.ID, nil)
	res := httptest.NewRecorder()
	mux := http.NewServeMux()
	a.s.Jobs.Register(mux)
	mux.ServeHTTP(res, req)
	if res.Code != 200 || strings.Contains(res.Body.String(), `"transfer":`) {
		t.Fatal("journal exposed transient statistics")
	}
	if a.s.ledger().MayStart(x.workload) {
		t.Fatal("sender could run during verification")
	}
	advance()
	select {
	case <-commit:
	case <-ctx.Done():
		t.Fatal("never reached activation")
	}
	if p := inspect(b).Transfer; p == nil || p.Stage != "handover" {
		t.Fatal("handover was mistaken for successful completion")
	}
	complete()
	waitFor(t, func() bool {
		d := inspect(b)
		if d.State == "failed" {
			t.Fatal(d.Events)
		}
		return d.State == "succeeded" && d.Transfer == nil
	})
	if history(b).Transfer != nil || a.s.ledger().MayStart(x.workload) || !b.s.ledger().MayStart(x.workload) {
		t.Fatal("stale byte counts or unexpected final owner")
	}
}

func TestTransferProgressEstimates(t *testing.T) {
	start := time.Now()
	a := copyAttempt{started: start, last: start.Add(2 * time.Second), value: tasks.Transfer{Stage: "sending", Length: 10001, Offset: 5000, Sent: 2000}}
	if got := a.sample(start.Add(2 * time.Second)); got.BytesPerSecond != 1000 || got.SecondsLeft != 4 || got.IdleSeconds != 0 || a.value.BytesPerSecond != 0 {
		t.Fatal("estimated an old prefix as new data or rounded down", got)
	}
	if got := a.sample(start.Add(12 * time.Second)); got.BytesPerSecond != 0 || got.SecondsLeft != 0 || got.IdleSeconds != 10 {
		t.Fatal("reported a stale rate")
	}
	a.last = start
	if got := a.sample(start.Add(time.Millisecond)); got.BytesPerSecond != 0 || got.SecondsLeft != 0 {
		t.Fatal("estimated a very short sample")
	}
	a.value.Stage = "handover"
	if got := a.sample(start.Add(5 * time.Second)); got != a.value {
		t.Fatal("estimated the time to hand over")
	}
}

func observedCopy(t *testing.T) (*archiveWatch, tasks.Task, offer, *copyAttempt) {
	t.Helper()
	g := migration.Grant{Transaction: uuid.NewString(), Source: uuid.NewString(), Destination: uuid.NewString(), Workload: uuid.NewString(), Epoch: 2, Digest: strings.Repeat("e", 64)}
	o := offer{Grant: g, Manifest: artifact.Manifest{Length: 64, SHA256: g.Digest}}
	task := tasks.Task{State: "running", ID: uuid.NewString(), Operation: "resume-move", Destination: g.Destination, Transaction: g.Transaction, WorkloadID: g.Workload}
	var w archiveWatch
	ctx := context.WithValue(t.Context(), moveWorkerKey{}, task.ID)
	a := w.begin(ctx, o)
	if a == nil || w.begin(ctx, o) != nil || w.snapshot(task).Stage != "waiting" {
		t.Fatal("missing or duplicate observer")
	}
	return &w, task, o, a
}

func observationRequest(o offer, offset int64) *http.Request {
	r := httptest.NewRequest("GET", "/artifact", nil)
	r.Header.Set("If-Match", strconv.Quote(o.Manifest.SHA256))
	if offset != 0 {
		r.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	return r
}

func TestTransferProgressResumesAndRefusals(t *testing.T) {
	w, task, o, a := observedCopy(t)
	other := task
	other.ID = uuid.NewString()
	stale := task
	stale.Transaction = uuid.NewString()
	if w.snapshot(other) != nil || w.snapshot(stale) != nil {
		t.Fatal("wrong task")
	}
	g := o.Grant
	g.Digest = ""
	for _, value := range []string{"bytes=64-", "bytes=-8", "bytes=0-7,12-19", "bytes=04-", "bytes=0-", "bytes=3-8"} {
		r := observationRequest(o, 0)
		r.Header.Set("Range", value)
		if w.observe(httptest.NewRecorder(), r, g, o.Manifest) != nil {
			t.Fatal("counted a non-receiver range")
		}
	}
	r := observationRequest(o, 8)
	bad := g
	bad.Epoch++
	if w.observe(httptest.NewRecorder(), r, bad, o.Manifest) != nil {
		t.Fatal("attributed a different grant")
	}
	noTag := observationRequest(o, 0)
	noTag.Header.Del("If-Match")
	if w.observe(httptest.NewRecorder(), noTag, g, o.Manifest) != nil {
		t.Fatal("unbound fetch")
	}
	for _, offset := range []int64{8, 0, 21} {
		res := httptest.NewRecorder()
		req := observationRequest(o, offset)
		res.Header().Set("ETag", req.Header.Get("If-Match"))
		s := w.observe(res, req, g, o.Manifest)
		if s == nil {
			t.Fatal("eligible range ignored")
		}
		http.ServeContent(s, req, "workload.tar", time.Time{}, bytes.NewReader(make([]byte, 64)))
		s.finish()
		p := w.snapshot(task)
		if p.Stage != "verifying" || p.Sent != 64-offset || p.Offset != offset || int64(res.Body.Len()) != p.Sent {
			t.Fatal(p)
		}
		raw, err := json.Marshal(p)
		must(t, err)
		for _, secret := range []string{task.ID, task.Destination, g.Source, g.Workload, g.Transaction, o.Manifest.SHA256, "workload.tar"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("private field in byte counts")
			}
		}
	}
	w.end(a)
	if w.snapshot(task) != nil || w.observe(httptest.NewRecorder(), r, g, o.Manifest) != nil {
		t.Fatal("stale task retained")
	}
}

type shortTransfer struct{ http.ResponseWriter }

func (s shortTransfer) Write(p []byte) (int, error) { return len(p) / 2, errors.New("interrupted") }

func TestTransferProgressAcceptedBytesOnly(t *testing.T) {
	w, task, o, a := observedCopy(t)
	defer w.end(a)
	for _, code := range []int{http.StatusPreconditionFailed, http.StatusOK, http.StatusPartialContent} {
		dst := shortTransfer{httptest.NewRecorder()}
		s := w.observe(dst, observationRequest(o, 12), o.Grant, o.Manifest)
		dst.Header().Set("ETag", strconv.Quote(o.Manifest.SHA256))
		dst.Header().Set("Content-Range", "bytes 12-63/64")
		dst.Header().Set("Content-Length", "52")
		s.WriteHeader(code)
		n, err := s.Write(make([]byte, 20))
		if n != 10 || err == nil {
			t.Fatal("lost write error")
		}
		s.finish()
		p := w.snapshot(task)
		if code == http.StatusPartialContent {
			if p.Sent != 10 || p.Stage != "incomplete" || p.Offset != 12 {
				t.Fatal("counted bytes that were not written", p)
			}
		} else if p.Stage != "waiting" || p.Sent != 0 {
			t.Fatal("counted error page")
		}
	}
}

func TestTransferProgressDoesNotBlockOrMixStreams(t *testing.T) {
	w, task, o, a := observedCopy(t)
	received, release := make(chan struct{}), make(chan struct{})
	response := &archiveResponse{ResponseWriter: httptest.NewRecorder(), afterFirst: func() { close(received); <-release }}
	r := observationRequest(o, 0)
	response.Header().Set("ETag", r.Header.Get("If-Match"))
	s := w.observe(response, r, o.Grant, o.Manifest)
	if s == nil {
		t.Fatal("stream unavailable")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer s.finish()
		http.ServeContent(s, r, "workload.tar", time.Time{}, bytes.NewReader(make([]byte, 64)))
	}()
	unblock := sync.OnceFunc(func() { close(release); <-done })
	defer unblock()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("write did not start")
	}
	if got := w.snapshot(task); got.Stage != "sending" || got.Sent != 0 {
		t.Fatal("network write has not returned", got)
	}
	if w.observe(httptest.NewRecorder(), r, o.Grant, o.Manifest) != nil {
		t.Fatal("counted two requests")
	}
	w.end(a)
	// A later task can request the same immutable archive. A delayed
	// response for the previous attempt must never advance it.
	task.ID = uuid.NewString()
	newAttempt := w.begin(context.WithValue(t.Context(), moveWorkerKey{}, task.ID), o)
	defer w.end(newAttempt)
	w.prepared(a)
	w.end(a)
	unblock()
	if newAttempt == nil || w.snapshot(task).Stage != "waiting" {
		t.Fatal("old worker affected the next task")
	}
}
