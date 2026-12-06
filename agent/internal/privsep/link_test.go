package privsep

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

// pair returns the dialling and the accepting end of a fresh channel.
func pair(t *testing.T) (*Link, *Link) {
	t.Helper()
	df, af, err := NewPair()
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewLink(df)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewLink(af)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close(); a.Close() })
	return d, a
}

func TestLinkCarriesConcurrentHTTP(t *testing.T) {
	d, a := pair(t)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s", r.Method, r.URL.Path, body)
	})}
	go srv.Serve(a)
	defer srv.Close()
	client := d.Client()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Post(fmt.Sprintf("http://x/n/%d", i), "text/plain", io.NopCloser(io.LimitReader(zeros{}, 1<<16)))
			if err != nil {
				t.Error(err)
				return
			}
			out, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if want := fmt.Sprintf("POST /n/%d ", i); len(out) != len(want)+1<<16 || string(out[:len(want)]) != want {
				t.Errorf("request %d: %d bytes, %q", i, len(out), out[:min(len(out), 20)])
			}
		}()
	}
	wg.Wait()
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = '0'
	}
	return len(p), nil
}

// Each side learns that the other has gone: Accept fails and Done closes
// when the dialling end closes, and Dial fails when the accepting end did.
func TestLinkNoticesTheOtherSideGoing(t *testing.T) {
	d, a := pair(t)
	failed := make(chan error, 1)
	go func() { _, err := a.Accept(); failed <- err }()
	d.Close()
	select {
	case err := <-failed:
		if err == nil {
			t.Fatal("Accept succeeded on a closed channel")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept did not notice the closed channel")
	}
	select {
	case <-a.Done():
	default:
		t.Fatal("Done not closed")
	}

	d2, a2 := pair(t)
	a2.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if c, err := d2.Dial(ctx); err == nil {
		c.Close()
		t.Fatal("Dial succeeded although nobody can accept")
	}
}
