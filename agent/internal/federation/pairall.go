package federation

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// AllResult is the outcome of Pair all: one request per unpaired server.
type AllResult struct {
	Requested []OutgoingView `json:"requested"`
	Failed    []AllFailure   `json:"failed"`
}

// AllFailure names a server that could not be asked and why.
type AllFailure struct {
	Hostname string `json:"hostname"`
	Endpoint string `json:"endpoint"`
	Error    string `json:"error"`
}

// PairAll sends an ordinary pairing request to every discovered server that
// is not paired and has no request waiting in either direction. Each request
// is the same exchange as a single Pair, so each server gets its own code and
// its own approval. Servers shown as key changed, clock differs or
// incompatible are left alone.
func (o *Overview) PairAll(ctx context.Context) (AllResult, error) {
	res := AllResult{Requested: []OutgoingView{}, Failed: []AllFailure{}}
	if o.Pair == nil || o.Discovery == nil {
		return res, errors.New("pairing is not available on this server")
	}
	if o.Pair.Locked() {
		return res, errLocked
	}
	var targets []ServerView
	for _, row := range o.State(o.report().PluginVersion).Servers {
		if row.State == "not_paired" {
			targets = append(targets, row)
		}
	}
	if len(targets) == 0 {
		return res, errors.New("No unpaired server is listed, so nothing was sent. If a server is missing, choose Scan network, then Pair all again.")
	}
	if len(targets) > maxOutbound {
		targets = targets[:maxOutbound]
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	// All at once: the reply must fit the local socket's 10-second limit.
	slots := make(chan struct{}, maxOutbound)
	for _, row := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			one, cancel := context.WithTimeout(ctx, 7*time.Second)
			defer cancel()
			view, err := o.Pair.Request(one, row.Fingerprint, row.Endpoint, "")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.Failed = append(res.Failed, AllFailure{row.Hostname, row.Endpoint, err.Error()})
				return
			}
			res.Requested = append(res.Requested, view)
		}()
	}
	wg.Wait()
	sort.Slice(res.Requested, func(i, j int) bool { return res.Requested[i].Hostname < res.Requested[j].Hostname })
	sort.Slice(res.Failed, func(i, j int) bool { return res.Failed[i].Hostname < res.Failed[j].Hostname })
	return res, nil
}
