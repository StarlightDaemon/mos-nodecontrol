package control

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
)

type moveWorkerKey struct{}

// The worker runs one command at a time. A resume has a new task ID
// and an old grant. An evacuation uses one task for multiple grants.
// Keep one observation only for the lifetime of the current move.
type archiveWatch struct {
	mu     sync.Mutex
	active *copyAttempt
}

type copyAttempt struct {
	task          string
	grant         migration.Grant
	stream        *archiveWriter
	started, last time.Time
	value         tasks.Transfer
}

func (w *archiveWatch) begin(ctx context.Context, o offer) *copyAttempt {
	task, _ := ctx.Value(moveWorkerKey{}).(string)
	if !id(task) || vmGrant(o.Grant) || o.Manifest.Length <= 0 || o.Manifest.Length >= 1<<53 ||
		o.Manifest.SHA256 == "" || o.Manifest.SHA256 != o.Grant.Digest {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active != nil {
		return nil
	}
	w.active = &copyAttempt{task: task, grant: o.Grant, value: tasks.Transfer{Length: o.Manifest.Length, Stage: "waiting"}}
	return w.active
}

func (w *archiveWatch) end(a *copyAttempt) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active == a {
		w.active = nil
	}
}

func (w *archiveWatch) prepared(a *copyAttempt) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a != nil && w.active == a {
		a.stream = nil
		a.value.Stage = "handover"
	}
}

func (w *archiveWatch) snapshot(t tasks.Task) *tasks.Transfer {
	w.mu.Lock()
	defer w.mu.Unlock()
	a := w.active
	if a == nil || a.task != t.ID || a.grant.Destination != t.Destination ||
		(t.WorkloadID != "" && t.WorkloadID != a.grant.Workload) ||
		(t.Transaction != "" && t.Transaction != a.grant.Transaction) {
		return nil
	}
	v := a.sample(time.Now())
	return &v
}

func (a *copyAttempt) sample(now time.Time) tasks.Transfer {
	v := a.value
	if v.Stage != "sending" || now.Before(a.last) {
		return v
	}
	v.IdleSeconds = int64(now.Sub(a.last) / time.Second)
	// The average is only for this response. Do not count an old prefix
	// as new traffic, or keep projecting a rate for a stalled sender.
	if elapsed := now.Sub(a.started); elapsed >= time.Second && v.IdleSeconds < 10 && v.Sent > 0 {
		v.BytesPerSecond = int64(float64(v.Sent) / elapsed.Seconds())
		if left := v.Length - v.Offset - v.Sent; left > 0 && v.BytesPerSecond > 0 {
			v.SecondsLeft = (left-1)/v.BytesPerSecond + 1
		}
	}
	return v
}

// Observe only the whole response or the single suffix requested by
// the archive receiver. Any other HTTP response remains untouched.
func (w *archiveWatch) observe(dst http.ResponseWriter, r *http.Request, g migration.Grant, m artifact.Manifest) *archiveWriter {
	if r.Method != http.MethodGet || len(r.Header.Values("If-Match")) != 1 || r.Header.Get("If-Match") != strconv.Quote(m.SHA256) ||
		(g.Digest != "" && g.Digest != m.SHA256) {
		return nil
	}
	var offset int64
	if header := r.Header.Values("Range"); len(header) > 0 {
		value := strings.TrimSuffix(strings.TrimPrefix(header[0], "bytes="), "-")
		n, err := strconv.ParseInt(value, 10, 64)
		if len(header) != 1 || err != nil || n <= 0 || n >= m.Length || header[0] != fmt.Sprintf("bytes=%d-", n) {
			return nil
		}
		offset = n
	}
	g.Digest = m.SHA256
	w.mu.Lock()
	defer w.mu.Unlock()
	a := w.active
	if a == nil || a.grant != g || a.value.Length != m.Length || a.value.Stage == "handover" || a.stream != nil {
		return nil
	}
	return &archiveWriter{ResponseWriter: dst, watch: w, attempt: a, offset: offset}
}

type archiveWriter struct {
	http.ResponseWriter
	watch   *archiveWatch
	attempt *copyAttempt
	offset  int64
}

func (s *archiveWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *archiveWriter) WriteHeader(code int) {
	h := s.Header()
	w, a := s.watch, s.attempt
	w.mu.Lock()
	n := a.value.Length
	valid := code == http.StatusOK && s.offset == 0 && h.Get("Content-Range") == ""
	if s.offset > 0 {
		valid = code == http.StatusPartialContent && h.Get("Content-Range") == fmt.Sprintf("bytes %d-%d/%d", s.offset, n-1, n)
	}
	if valid && w.active == a && a.stream == nil && a.value.Stage != "handover" &&
		h.Get("Content-Length") == strconv.FormatInt(n-s.offset, 10) && h.Get("ETag") == strconv.Quote(a.grant.Digest) {
		a.stream = s
		a.started = time.Now()
		a.last = a.started
		a.value = tasks.Transfer{Stage: "sending", Length: n, Offset: s.offset}
	}
	w.mu.Unlock()
	s.ResponseWriter.WriteHeader(code)
}

func (s *archiveWriter) Write(p []byte) (int, error) {
	n, err := s.ResponseWriter.Write(p)
	w, a := s.watch, s.attempt
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active == a && a.stream == s {
		if n > 0 && n <= len(p) && int64(n) <= a.value.Length-a.value.Offset-a.value.Sent {
			a.value.Sent += int64(n)
			a.last = time.Now()
		}
		if err != nil || n != len(p) {
			a.value.Stage = "incomplete"
		}
	}
	return n, err
}

func (s *archiveWriter) finish() {
	w, a := s.watch, s.attempt
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active == a && a.stream == s {
		a.stream = nil
		if a.value.Stage == "sending" && a.value.Sent == a.value.Length-a.value.Offset {
			a.value.Stage = "verifying"
		} else {
			a.value.Stage = "incomplete"
		}
	}
}
