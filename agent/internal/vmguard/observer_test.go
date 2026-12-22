package vmguard

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The requesting process and the observed process have distinct lifetimes.
// The requester's only input is an advisory confirmation. Exit evidence
// must survive its departure and still require a separate stopped review.
func TestObserverSurvivesRequesterExit(t *testing.T) {
	x := newObservation(t)
	b := x.b
	before, err := b.guard.Outstanding()
	must(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client := exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'orbit\\n'; read -r state && test \"$state\" = watching")
	client.Env = []string{"LC_ALL=C"}
	status, err := client.StdinPipe()
	must(t, err)
	request, err := client.StdoutPipe()
	must(t, err)
	must(t, client.Start())
	defer func() {
		status.Close()
		if client.ProcessState == nil {
			client.Wait()
		}
	}()
	name, err := bufio.NewReader(request).ReadString('\n')
	must(t, err)

	finished := make(chan error, 1)
	go func() {
		defer close(finished)
		finished <- x.h.watchReady(ctx, strings.TrimSuffix(name, "\n"), func() {
			_, _ = io.WriteString(status, "watching\n")
		})
	}()
	defer func() {
		cancel()
		<-finished
	}()
	must(t, client.Wait())

	// Reopen from the durable registration as a replacement controller would.
	guard, err := b.g.Registration.Guard(b.l, b.g.Workload, b.f.read(t))
	must(t, err)
	if current, err := guard.Outstanding(); err != nil || current != before {
		t.Fatal("requester exit changed ownership")
	}
	if _, err := guard.StoppedCandidate(); err == nil || b.call("prepare") == nil {
		t.Fatal("requester exit mistaken for process exit")
	}
	must(t, x.release.Close())
	err = <-finished
	must(t, err)
	if b.call("prepare") == nil {
		t.Fatal("exit alone released the hold")
	}
	x.off = true
	review := x.review(t)
	if review.Attempt != before.Attempt || review.Revision != before.Revision+1 {
		t.Fatal("wrong exit recorded")
	}
	_, err = x.h.stopped(ctx, "orbit", review)
	must(t, err)
	must(t, b.call("prepare"))
}

func TestObserverRequiresContinuousEvidence(t *testing.T) {
	for _, mode := range []string{"canceled", "catalog replaced", "wrong name", "changed process", "process vanished"} {
		t.Run(mode, func(t *testing.T) {
			x := newObservation(t)
			before, err := x.b.guard.Outstanding()
			must(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			name := "orbit"
			want := 1
			switch mode {
			case "wrong name":
				name = "other"
				want = 0
			case "changed process":
				x.b.process.Since++
				want = 0
			case "process vanished":
				must(t, x.release.Close())
				must(t, x.child.Wait())
				want = 0
			}
			confirmed := 0
			err = x.h.watchReady(ctx, name, func() {
				confirmed++
				switch mode {
				case "catalog replaced":
					path := x.b.file()
					body, err := os.ReadFile(path)
					must(t, err)
					must(t, os.Rename(path, path+".retained"))
					must(t, os.WriteFile(path, body, 0600))
					must(t, x.release.Close())
				default:
					cancel()
				}
			})
			if err == nil || confirmed != want {
				t.Fatal("incorrect attachment or exit", confirmed, err)
			}
			if current, e := x.b.guard.Outstanding(); e != nil || current != before {
				t.Fatal("changed reservation")
			}
			if _, e := x.b.guard.StoppedCandidate(); e == nil || x.b.call("prepare") == nil {
				t.Fatal("cleared hold without exit evidence")
			}
		})
	}
}
