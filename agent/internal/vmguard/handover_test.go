package vmguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

type skip struct{ err error }

func (s skip) WithStopped(context.Context, Approval, func() error) error { return s.err }

func TestHandoverRequiresMatchingPreparationAndSource(t *testing.T) {
	for _, kind := range []string{"changed", "stale-manifest", "changed-intent", "wrong-peer", "missing", "denied", "no-callback", "canceled", "error", "retry"} {
		t.Run(kind, func(t *testing.T) {
			x := newStaging(t)
			r := x.verified(t)
			ready, err := x.prepare(t, r)
			must(t, err)
			dst := x.inspectFinal(t, ready)
			s := x.stopped()
			peer := x.receiver.Node
			var native NativeExclusion = exclusive{a: x.src.a}
			offer := x.offer
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch kind {
			case "changed":
				update(t, x.src.d.disk, 501, "late write")
			case "stale-manifest":
				offer.Manifest.SHA256 = strings.Repeat("e", 64)
			case "changed-intent":
				s.intent.Epoch++
			case "wrong-peer":
				peer = x.owner.Node
			case "missing":
				native = nil
			case "denied":
				native = exclusive{x.src.a, true}
			case "no-callback":
				native = skip{}
			case "canceled":
				cancel()
			case "error":
				native = skip{errors.New("sensitive-marker")}
			case "retry":
				first, err := s.Handover(ctx, peer, native, offer)
				must(t, err)
				if first != offer.Grant {
					t.Fatal("incorrect grant")
				}
			}
			g, err := s.Handover(ctx, peer, native, offer)
			if kind == "retry" {
				if err != nil || g != offer.Grant {
					t.Fatal("grant retransmit failed")
				}
				if x.guard.WithFenced(x.intent, func() error { return nil }) == nil {
					t.Fatal("export allowed after release")
				}
			} else {
				if g != (migration.Grant{}) || err == nil || strings.Contains(err.Error(), "sensitive-marker") {
					t.Fatal("unsafe handover")
				}
				must(t, x.guard.WithFenced(x.intent, func() error { return nil }))
			}
			for _, v := range []migration.VMGuard{x.guard, dst} {
				if _, err := v.ReserveStart(); err == nil {
					t.Fatal("start after attempted handover")
				}
			}
		})
	}
}

func TestExportOnlyToAuthenticatedDestinationUnderExclusion(t *testing.T) {
	x := newStaging(t)
	src := x.stopped()
	for _, tc := range []struct {
		peer   string
		native NativeExclusion
	}{
		{x.owner.Node, exclusive{a: x.src.a}}, {x.receiver.Node, nil}, {x.receiver.Node, skip{}}, {x.receiver.Node, exclusive{x.src.a, true}},
	} {
		o, err := src.Export(t.Context(), tc.peer, tc.native, func(DiskOffer, *io.SectionReader) error { t.Fatal("unauthorized read"); return nil })
		if o != (DiskOffer{}) || err == nil {
			t.Fatal("accepted missing native proof or identity")
		}
	}
	old := Retained{x.src.d, x.src.a, x.approved, x.offer.Grant}
	for _, item := range []any{old, src} {
		raw, err := json.Marshal(item)
		must(t, err)
		if string(raw) != "{}" {
			t.Fatal("private data serialized")
		}
		out := fmt.Sprintf("%v %+v %#v", item, item, item)
		for _, v := range []string{x.intent.Workload, x.owner.Node, x.src.a.Name, x.src.d.disk, x.owner.Dir, x.offer.Manifest.SHA256} {
			if strings.Contains(out, v) {
				t.Fatal("private data formatted")
			}
		}
	}
}
