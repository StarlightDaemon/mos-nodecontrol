package migration

import (
	"slices"
	"strings"
	"testing"
)

// A published port stops a move only where Docker certainly cannot bind it
// (D-091). Every other case is left to the plan's note.
func TestPortsTaken(t *testing.T) {
	for _, c := range []struct {
		name               string
		published, listens []string
		want               []string
	}{
		// The control: nothing listens on the port.
		{"free", []string{"tcp//8080"}, []string{"tcp/0.0.0.0/22"}, nil},
		// A listener on all addresses holds the port, whatever the project names.
		{"no address against all", []string{"tcp//8080"}, []string{"tcp/0.0.0.0/8080"}, []string{"tcp/8080"}},
		// No address named: Docker's default address is not known here, so a
		// listener on one address is not certain to hold the port.
		{"no address against loopback", []string{"tcp//8080"}, []string{"tcp/127.0.0.1/8080"}, nil},
		// All addresses, written out: any IPv4 listener on the port holds it.
		{"all, written out, against one address", []string{"tcp/0.0.0.0/8080"}, []string{"tcp/10.0.0.5/8080"}, []string{"tcp/8080"}},
		// Published on one address: a listener on all addresses or on that address holds it.
		{"loopback against all", []string{"tcp/127.0.0.1/8080"}, []string{"tcp/0.0.0.0/8080"}, []string{"tcp/8080"}},
		{"loopback against loopback", []string{"tcp/127.0.0.1/8080"}, []string{"tcp/127.0.0.1/8080"}, []string{"tcp/8080"}},
		// Two different addresses share a port number without a collision.
		{"loopback against another address", []string{"tcp/127.0.0.1/8080"}, []string{"tcp/10.0.0.5/8080"}, nil},
		// Not judged: UDP, a port published on IPv6, a listener that is not IPv4.
		{"udp", []string{"udp//53"}, []string{"udp/0.0.0.0/53", "tcp/0.0.0.0/53"}, nil},
		{"published on IPv6", []string{"tcp/::1/8080", "tcp/::/8080"}, []string{"tcp/0.0.0.0/8080"}, nil},
		{"an IPv6 listener", []string{"tcp//8080"}, []string{"tcp/::/8080"}, nil},
		// What has another form is passed over, on either side.
		{"other forms", []string{"tcp//80-90", "tcp/host/80", "sctp//80", "tcp//80/x", ""}, []string{"tcp/0.0.0.0/80", "tcp/0.0.0.0/85"}, nil},
		{"a listener of another form", []string{"tcp//80"}, []string{"tcp/all/80", "80", ""}, nil},
		// Each port is named once, in the order published.
		{"two services, one port", []string{"tcp//8080", "tcp/127.0.0.1/8080", "tcp//9090"}, []string{"tcp/0.0.0.0/9090", "tcp/0.0.0.0/8080"}, []string{"tcp/8080", "tcp/9090"}},
	} {
		if got := PortsTaken(c.published, c.listens); !slices.Equal(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPlacementRefusesAComposeProjectWhosePortIsTaken(t *testing.T) {
	compose := func() Request {
		q := candidate()
		q.Guest.Kind, q.Guest.VolumeMappingsVerified = "compose", true
		q.Target.Published = []string{"tcp/127.0.0.1/8080"}
		return q
	}
	q := compose()
	q.Target.Listening = []string{"tcp/10.0.0.5/8080", "tcp/0.0.0.0/22"}
	if r := Evaluate(q); !r.Eligible {
		t.Fatalf("a port held on another address only: %v", r.Reasons)
	}
	q.Target.Listening = []string{"tcp/0.0.0.0/8080"}
	r := Evaluate(q)
	if r.Eligible || len(r.Reasons) != 1 || r.Reasons[0] != PortInUse+"tcp/8080" {
		t.Fatalf("a port that is held: %+v", r)
	}
	// The rule is for Compose projects: an LXC container publishes nothing.
	lxc := candidate()
	lxc.Target.Published, lxc.Target.Listening = []string{"tcp//8080"}, []string{"tcp/0.0.0.0/8080"}
	if r := Evaluate(lxc); !r.Eligible || strings.Contains(strings.Join(r.Reasons, " "), "port") {
		t.Fatalf("an LXC container: %+v", r)
	}
}
