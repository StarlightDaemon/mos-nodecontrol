package federation

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
)

// oldOrNewPeer is a paired server that answers /v1/metrics from a script.
type oldOrNewPeer struct {
	mu      sync.Mutex
	history []string // what it advertises; nil acts like 0.9.14
	points  map[string]int
	asked   []string // "res since" of every request
}

// series builds n points of a resolution, sequence numbers 1 to n.
func series(res string, n int) *metrics.Series {
	s := &metrics.Series{Res: res, Step: int(metrics.Step(res) / time.Second), First: 1, Full: true, T: make([]int64, n), Cols: map[string]metrics.Column{"cpu": make(metrics.Column, n)}}
	for i := range s.T {
		s.T[i] = 1_700_000_000 + int64(i)*int64(s.Step)
		s.Cols["cpu"][i] = float32(i%100) + 1
	}
	if n == 0 {
		s.First = 0
	}
	return s
}

func (p *oldOrNewPeer) count(res string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, a := range p.asked {
		if strings.HasPrefix(a, res+" ") {
			n++
		}
	}
	return n
}

func (p *oldOrNewPeer) setPoints(res string, n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.points[res] = n
}

// handler is what the fake serves. An old server knows only fine and coarse
// and refuses anything else, as 0.9.14 does.
func (p *oldOrNewPeer) handler(t *testing.T, id string, old bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metrics" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		res := q.Get("res")
		since, _ := strconv.ParseUint(q.Get("since"), 10, 64)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked = append(p.asked, res+" "+q.Get("since"))
		n := NodeMetrics{NodeID: id, Hostname: "fake", Status: "ok", PluginVersion: "0.9.14", Epoch: "e1", History: p.history}
		if res == metrics.Long || res == metrics.Hour {
			if old {
				t.Errorf("an old server was asked for %q", res)
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
		} else if res != metrics.Fine && res != metrics.Coarse {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		cur := metrics.Current{Time: time.Now().Unix(), CPU: 12.5}
		n.Current = &cur
		n.Series = series(res, p.points[res]).Since(since)
		_ = json.NewEncoder(w).Encode(n)
	}
}

// fakeBehind makes b a fake server and returns a, which asks it.
func fakeBehind(t *testing.T, old bool, history []string, points map[string]int) (*lanNode, *lanNode, *oldOrNewPeer) {
	t.Helper()
	l := newLAN()
	nodes := mesh(t, l, "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	metered(t, a)
	quick(a)
	p := &oldOrNewPeer{history: history, points: points}
	b.stop()
	serveFake(t, l, b, p.handler(t, b.id.NodeID, old))
	return a, b, p
}

func TestLongResolutionsAreServedToPeers(t *testing.T) {
	nodes := mesh(t, newLAN(), "nas-a", "nas-b")
	a, b := nodes[0], nodes[1]
	meters := metered(t, a, b)
	meters[a].tick(400) // an hour and more: both long rings have points

	for _, res := range []string{metrics.Long, metrics.Hour} {
		status, body := rawCall(t, b, a, http.MethodGet, "/v1/metrics?res="+res, nil)
		var n NodeMetrics
		if err := json.Unmarshal(body, &n); status != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %s", res, status, body)
		}
		if n.Series == nil || n.Series.Res != res || int64(n.Series.Step) != int64(metrics.Step(res)/time.Second) || n.Series.Len() == 0 || !n.Series.Valid() {
			t.Fatalf("%s: series %+v", res, n.Series)
		}
		if strings.Join(n.History, ",") != "5m,1h" {
			t.Fatalf("%s: history %v", res, n.History)
		}
	}
	// The answer for a one-minute request carries the advert too (the
	// ten-second answer is too large for the test helper to read whole).
	_, body := rawCall(t, b, a, http.MethodGet, "/v1/metrics?res=coarse", nil)
	var n NodeMetrics
	if err := json.Unmarshal(body, &n); err != nil || strings.Join(n.History, ",") != "5m,1h" || n.Series.Res != metrics.Coarse {
		t.Fatalf("default: %v, history %v, %.200s", err, n.History, body)
	}
	// A resolution that does not exist is still refused, and so is a bad cursor.
	for _, path := range []string{"/v1/metrics?res=1d", "/v1/metrics?res=5M", "/v1/metrics?res=2h", "/v1/metrics?res=1h%00", "/v1/metrics?res=5m&since=x"} {
		if status, _ := rawCall(t, b, a, http.MethodGet, path, nil); status != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", path, status)
		}
	}
}

func TestPeerWithoutLongHistoryIsOnlyAskedForCoarse(t *testing.T) {
	a, b, p := fakeBehind(t, true, nil, map[string]int{metrics.Coarse: 4})
	for i := 0; i < 2; i++ {
		c := clusterOf(a, metrics.Long, "")
		row := rowFor(t, c, b)
		if !row.Reachable || row.Legacy || row.Current == nil || row.Current.CPU != 12.5 || row.Series != nil || len(row.History) != 0 {
			t.Fatalf("call %d: reachable %v legacy %v current %v series %v history %v", i+1, row.Reachable, row.Legacy, row.Current, row.Series, row.History)
		}
	}
	c := clusterOf(a, metrics.Hour, "")
	if row := rowFor(t, c, b); !row.Reachable || row.Series != nil || row.Current == nil {
		t.Fatalf("1h: %+v", row)
	}
	if p.count(metrics.Coarse) == 0 || p.count(metrics.Long) != 0 || p.count(metrics.Hour) != 0 {
		t.Fatalf("requests: %v", p.asked)
	}
	// Whatever it was asked, it was asked for coarse only (the handler also
	// fails the test on any 5m or 1h request).
	for _, got := range p.asked {
		if !strings.HasPrefix(got, metrics.Coarse+" ") {
			t.Fatalf("unexpected request %q in %v", got, p.asked)
		}
	}
}

func TestPeerWithLongHistoryIsAskedOnTheSecondCall(t *testing.T) {
	a, b, p := fakeBehind(t, false, []string{"5m", "1h"}, map[string]int{metrics.Coarse: 2, metrics.Long: 3, metrics.Hour: 2})
	first := clusterOf(a, metrics.Long, "")
	row := rowFor(t, first, b)
	if !row.Reachable || row.Series == nil || row.Series.Res != metrics.Long || row.Series.Len() != 3 || !row.Series.Full || strings.Join(row.History, ",") != "5m,1h" {
		t.Fatalf("first call: %+v series %+v", row.History, row.Series)
	}
	// The first of the two internal asks could not know; it asked for coarse.
	if len(p.asked) < 2 || !strings.HasPrefix(p.asked[0], "coarse ") || !strings.HasPrefix(p.asked[1], "5m ") {
		t.Fatalf("requests: %v", p.asked)
	}

	// Two new points; a page with the returned cursor gets only those.
	p.setPoints(metrics.Long, 5)
	second := clusterOf(a, metrics.Long, first.Cursor)
	row = rowFor(t, second, b)
	if row.Series == nil || row.Series.Full || row.Series.Len() != 2 || row.Series.First != 4 {
		t.Fatalf("delta: %+v", row.Series)
	}
	// The cache asked the peer for the newer points only.
	p.mu.Lock()
	sinceThree := false
	for _, got := range p.asked {
		sinceThree = sinceThree || got == "5m 3"
	}
	p.mu.Unlock()
	if !sinceThree {
		t.Fatalf("the peer was not asked from the cursor: %v", p.asked)
	}
	// Nothing new: an empty delta, and a page without a cursor gets all five.
	if s := rowFor(t, clusterOf(a, metrics.Long, second.Cursor), b).Series; s == nil || s.Len() != 0 || s.Full {
		t.Fatalf("up to date: %+v", s)
	}
	if s := rowFor(t, clusterOf(a, metrics.Long, ""), b).Series; s == nil || s.Len() != 5 || !s.Full {
		t.Fatalf("whole series: %+v", s)
	}
	// The hourly series works the same way.
	if s := rowFor(t, clusterOf(a, metrics.Hour, ""), b).Series; s == nil || s.Res != metrics.Hour || s.Len() != 2 {
		t.Fatalf("hourly: %+v", s)
	}
}

func TestJunkHistoryAdvertIsReducedToKnownValues(t *testing.T) {
	junk := []string{"5m", "1d", "x", "5m"}
	for i := 0; i < 1000; i++ {
		junk = append(junk, "r"+strconv.Itoa(i), "<b>", "../1h ")
	}
	for name, tc := range map[string]struct {
		advert []string
		want   string
	}{
		"junk and a repeat":   {junk, "5m"},
		"both, out of order":  {[]string{"1h", "bogus", "5m", "1h"}, "5m,1h"},
		"only unknown values": {[]string{"1d", "fine", "coarse", ""}, ""},
		"case matters":        {[]string{"5M", "1H"}, ""},
	} {
		a, b, p := fakeBehind(t, false, tc.advert, map[string]int{metrics.Fine: 1})
		row := rowFor(t, clusterOf(a, metrics.Fine, ""), b)
		if !row.Reachable || strings.Join(row.History, ",") != tc.want {
			t.Fatalf("%s: reachable %v, history %q, want %q", name, row.Reachable, row.History, tc.want)
		}
		a.view.mc.mu.Lock()
		stored := a.view.mc.peers[b.id.Fingerprint].node.History
		a.view.mc.mu.Unlock()
		if strings.Join(stored, ",") != tc.want {
			t.Fatalf("%s: stored %q", name, stored)
		}
		// A peer that advertised nothing usable is never asked for 5m or 1h.
		if tc.want == "" {
			clusterOf(a, metrics.Long, "")
			clusterOf(a, metrics.Hour, "")
			if p.count(metrics.Long) != 0 || p.count(metrics.Hour) != 0 {
				t.Fatalf("%s: asked for a resolution it did not offer: %v", name, p.asked)
			}
		}
	}
}

func TestLongSeriesLongerThanTheRingIsRefused(t *testing.T) {
	for _, res := range []string{metrics.Long, metrics.Hour} {
		a, b, _ := fakeBehind(t, false, []string{"5m", "1h"}, map[string]int{metrics.Coarse: 2, res: metrics.Limit(res) + 1})
		row := rowFor(t, clusterOf(a, res, ""), b)
		if row.Reachable || row.Series != nil {
			t.Fatalf("%s: a series one point too long was accepted: reachable %v series %v", res, row.Reachable, row.Series != nil)
		}
		a.view.mc.mu.Lock()
		stored := a.view.mc.peers[b.id.Fingerprint].series[res]
		a.view.mc.mu.Unlock()
		if stored != nil {
			t.Fatalf("%s: %d points were stored", res, stored.Len())
		}
	}
}

func TestFullLongSeriesSurvivesTheClusterAnswer(t *testing.T) {
	for _, res := range []string{metrics.Long, metrics.Hour} {
		limit := metrics.Limit(res)
		a, b, _ := fakeBehind(t, false, []string{"5m", "1h"}, map[string]int{metrics.Coarse: 2, res: limit})
		c := clusterOf(a, res, "")
		row := rowFor(t, c, b)
		if !row.Reachable || row.Series == nil || row.Series.Len() != limit || !row.Series.Full || len(row.Series.Cols["cpu"]) != limit {
			t.Fatalf("%s: a full series was cut: %v", res, row.Series != nil && row.Series.Len() == limit)
		}
		want := series(res, limit)
		if row.Series.T[0] != want.T[0] || row.Series.T[limit-1] != want.T[limit-1] || row.Series.Last() != uint64(limit) {
			t.Fatalf("%s: first %d last %d, sequence %d..%d", res, row.Series.T[0], row.Series.T[limit-1], row.Series.First, row.Series.Last())
		}
		// And it still encodes within what the page expects.
		if raw, err := json.Marshal(c); err != nil || len(raw) == 0 {
			t.Fatal(err)
		}
	}
}
