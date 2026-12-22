package vmguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

const (
	vmLabels  = `<seclabel type="dynamic" model="dac" relabel="yes"><label>+61001:+61002</label><imagelabel>+61001:+61002</imagelabel></seclabel>`
	partition = `<resource><partition>/machine</partition></resource>`
	diskAlias = `<alias name="virtio-disk0"/>`
)

func callbackXML(start bool) string {
	early := strings.Replace(layout, `<domain type="kvm">`, `<domain type="kvm" id="7">`, 1)
	if !start {
		return early
	}
	return strings.NewReplacer(
		"<devices>", partition+"<devices>",
		"<source file=", `<source index="1" file=`,
		"</disk>", "<backingStore/>"+diskAlias+"</disk>",
		"</controller>", `<alias name="usb"/></controller>`,
		`model="pci-root"/>`, `model="pci-root"><alias name="pci.0"/></controller>`,
		"</serial>", `<alias name="serial0"/></serial>`,
		"</console>", `<alias name="serial0"/></console>`,
		"</input>", `<alias name="input0"/></input>`,
		"</memballoon>", `<alias name="balloon0"/></memballoon>`,
		"</domain>", vmLabels+"</domain>",
	).Replace(early)
}

func TestLaunchDomainClosedRuntimeAnnotations(t *testing.T) {
	for _, start := range []bool{false, true} {
		raw := callbackXML(start)
		got, id, err := parseLaunch(raw, start, 61001, 61002)
		if err != nil || got != parsed(t, layout) || id != "7" {
			t.Fatal(start, err, id)
		}
		if _, err := Parse(raw); err == nil {
			t.Fatal("active form allowed as registration")
		}
	}
	raw := callbackXML(true)
	if _, _, err := parseLaunch(raw, false, 61001, 61002); err == nil {
		t.Fatal("annotations accepted before preparation")
	}
	for _, x := range [][2]string{
		{`id="7"`, `id="0"`}, {`id="7"`, `id="07"`}, {`id="7"`, ""},
		{vmLabels, vmLabels + vmLabels}, {"+61001", "+61003"}, {"dynamic", "static"}, {"relabel=\"yes\"", "relabel=\"no\""},
		{partition, partition + partition}, {"/machine", "/foreign"},
		{diskAlias, diskAlias + diskAlias}, {"virtio-disk0", "foreign"}, {"input0", "input7"}, {"balloon0", "ua-new"},
		{`index="1"`, `index="2"`}, {"<backingStore/>", "<backingStore><source/></backingStore>"},
		{"<backingStore/>", "<backingStore/><backingStore/>"},
		{"<serial ", `<serial path="/dev/pts/4" `}, {"</serial>", `<source path="/dev/pts/4"/></serial>`},
		{"</devices>", nic + "</devices>"}, {"</devices>", "<hostdev/></devices>"},
		{"</domain>", "<commandline/></domain>"},
	} {
		alt := strings.Replace(raw, x[0], x[1], 1)
		if _, _, err := parseLaunch(alt, true, 61001, 61002); err == nil || alt == raw {
			t.Fatal("annotation accepted", x[0])
		}
	}
}

type hookCase struct {
	p      pair
	caller launchProcess
	g      LaunchGuest
	s      LaunchSet
}

func newHookCase(t *testing.T) *hookCase {
	t.Helper()
	return hookForPair(t, newPair(t))
}
func hookForPair(t *testing.T, p pair) *hookCase {
	t.Helper()
	a := approved()
	a.RuntimeUID = p.src.a.RuntimeUID
	g := LaunchGuest{p.intent.Workload, a, p.approved}
	h := &hookCase{p: p, g: g, caller: launchProcess{uuid.NewString(), 42, 99, "/usr/sbin/virtqemud"}}
	h.restart(t)
	return h
}
func (h *hookCase) restart(t *testing.T) {
	t.Helper()
	var err error
	h.s, err = NewLaunchSet(h.p.owner, []LaunchGuest{h.g}, h.g.Approval.RuntimeUID, 61002)
	must(t, err)
	h.s.caller = func() (launchProcess, error) { return h.caller, nil }
	// Map the approved virtual pool into a private test directory. Retain
	// the digest of the exact domain presented and check actual inode/ACLs.
	h.s.inspect = func(d Definition, a Approval) (Registration, error) {
		if !d.approved(a) || a != h.g.Approval {
			return Registration{}, ErrLaunch
		}
		d.disk = h.p.src.d.disk
		return d.inspect(h.p.src.a, h.p.src.s)
	}
}
func event(op string) []string { return []string{"orbit", op, "begin", "-"} }
func (h *hookCase) call(op string) error {
	xml := strings.ReplaceAll(callbackXML(op == "start"), "+61001:", fmt.Sprintf("+%d:", h.g.Approval.RuntimeUID))
	return h.s.Hook(event(op), strings.NewReader(xml))
}

func TestLaunchHookRestartAndFence(t *testing.T) {
	h := newHookCase(t)
	if h.call("start") != ErrLaunch {
		t.Fatal("admitted without preparation")
	}
	must(t, h.call("prepare"))
	if h.call("prepare") != ErrLaunch || h.p.guard.Fence(h.p.intent, inert{}) == nil {
		t.Fatal("preparation overlap")
	}
	before, err := h.p.guard.Outstanding()
	must(t, err)
	h.restart(t)
	for _, edit := range []func(*launchProcess){
		func(p *launchProcess) { p.Boot = uuid.NewString() }, func(p *launchProcess) { p.PID++ },
		func(p *launchProcess) { p.Since++ }, func(p *launchProcess) { p.Daemon = "/usr/sbin/libvirtd" },
	} {
		old := h.caller
		edit(&h.caller)
		if h.call("start") != ErrLaunch {
			t.Fatal("unrelated hypervisor")
		}
		h.caller = old
	}
	if h.s.Hook(event("start"), strings.NewReader(strings.Replace(callbackXML(true), `id="7"`, `id="8"`, 1))) != ErrLaunch {
		t.Fatal("other domain")
	}
	must(t, h.call("start"))
	if h.call("start") != ErrLaunch || h.p.guard.Fence(h.p.intent, inert{}) == nil {
		t.Fatal("double admission")
	}
	run, err := h.p.guard.Outstanding()
	must(t, err)
	if before.Attempt != run.Attempt || run.Revision != before.Revision+1 {
		t.Fatal("reservation changed")
	}
	for _, args := range [][]string{event("started"), event("reconnect"), {"orbit", "stopped", "end", "-"}, {"orbit", "release", "end", "shutdown"}} {
		for _, s := range []LaunchSet{h.s, {}} {
			must(t, s.Hook(args, strings.NewReader("unavailable")))
		}
		if got, err := h.p.guard.Outstanding(); err != nil || got != run {
			t.Fatal("callback changed authority", args)
		}
	}
	if h.p.guard.FinishRun(run, func(migration.VMRun) error { return errors.New("no stop proof") }) == nil {
		t.Fatal("unknown exit allowed")
	}
	watch, err := h.p.guard.WatchNative(h.caller.binding("7", 61002))
	must(t, err)
	must(t, watch.RecordExit(func() error { return nil }))
	run, err = h.p.guard.Outstanding()
	must(t, err)
	must(t, h.p.guard.FinishRun(run, func(migration.VMRun) error { return nil }))
	must(t, h.p.guard.Fence(h.p.intent, inert{}))
	if h.call("prepare") != ErrLaunch || h.call("start") != ErrLaunch {
		t.Fatal("fenced guest started")
	}
}

func TestLaunchAcrossStoppedHandover(t *testing.T) {
	x := newStaging(t)
	incoming := x.verified(t)
	registration, err := x.prepare(t, incoming)
	must(t, err)
	dst := x.inspectFinal(t, registration)
	source := hookForPair(t, x.pair)
	receiver := hookForPair(t, pair{src: x.dst, owner: x.receiver, intent: x.intent, approved: registration, guard: dst})
	assertBothStopped := func() {
		t.Helper()
		if source.call("prepare") != ErrLaunch || receiver.call("prepare") != ErrLaunch {
			t.Fatal("a launch was admitted in the ownership gap")
		}
	}
	assertBothStopped()
	g, err := x.handover(t.Context(), x.offer)
	must(t, err)
	assertBothStopped()
	must(t, x.slot.AcceptStopped(t.Context(), x.receiver, x.owner.Node, x.intent, incoming, exclusive{a: x.dst.a}, g))
	must(t, receiver.call("prepare"))
	receiver.restart(t)
	must(t, receiver.call("start"))
	must(t, x.guard.ConfirmActivation(g))
	source.restart(t)
	if source.call("prepare") != ErrLaunch || receiver.call("start") != ErrLaunch {
		t.Fatal("admitted a retained guest or duplicate launch")
	}
}

func TestLaunchUnknownAndModifiedGuests(t *testing.T) {
	h := newHookCase(t)
	for _, op := range []string{"restore", "migrate", "attach", "unknown", ""} {
		if h.call(op) != ErrLaunch {
			t.Fatal(op)
		}
	}
	for _, args := range [][]string{nil, {"orbit", "prepare"}, {"orbit", "prepare", "end", "-"}, {"renamed", "prepare", "begin", "-"}, {"orbit", "prepare", "begin", "other"}} {
		if h.s.Hook(args, strings.NewReader(callbackXML(false))) != ErrLaunch {
			t.Fatal("unknown event")
		}
	}
	for _, raw := range []string{"", strings.Repeat("x", 1<<17+1), strings.Replace(callbackXML(false), sampleID, uuid.NewString(), 1),
		strings.Replace(callbackXML(false), "orbit", "renamed", 1), strings.Replace(callbackXML(false), "root.raw", "other.raw", 1),
		strings.ReplaceAll(callbackXML(false), "131072", "262144")} {
		if h.s.Hook(event("prepare"), strings.NewReader(raw)) != ErrLaunch {
			t.Fatal("wrong guest")
		}
	}
	if h.s.Hook(event("prepare"), io.MultiReader(strings.NewReader(callbackXML(false)), brokenInput{})) != ErrLaunch {
		t.Fatal("incomplete XML input")
	}
	if run, err := h.p.guard.Outstanding(); err != nil || run != (migration.VMRun{}) {
		t.Fatal("spurious reservation")
	}
	must(t, h.call("prepare"))
	must(t, os.Rename(h.p.src.d.disk, h.p.src.d.disk+".other"))
	rawFile(t, h.p.src.d.disk, h.p.src.a)
	if h.call("start") != ErrLaunch || h.p.guard.Fence(h.p.intent, inert{}) == nil {
		t.Fatal("changed disk accepted or hold lost")
	}
}

type brokenInput struct{}

func (brokenInput) Read([]byte) (int, error) { return 0, errors.New("sensitive native error") }

func TestLaunchCatalogAndSecondObservation(t *testing.T) {
	h := newHookCase(t)
	for _, v := range []any{h.g, h.s, ErrLaunch} {
		b, _ := json.Marshal(v)
		s := string(b) + fmt.Sprintf("%v %#v", v, v)
		for _, private := range []string{"orbit", "root.raw", sampleID, h.g.Workload, "61001"} {
			if strings.Contains(s, private) {
				t.Fatal("guest leaked")
			}
		}
	}
	for _, which := range []string{"name", "uuid", "disk", "workload", "runtime", "bridge"} {
		other := h.g
		other.Workload = uuid.NewString()
		other.Approval.UUID = uuid.NewString()
		other.Approval.Name = "different"
		other.Approval.RelativeDisk = "guests/different/root.raw"
		switch which {
		case "name":
			other.Approval.Name = h.g.Approval.Name
		case "uuid":
			other.Approval.UUID = h.g.Approval.UUID
		case "disk":
			other.Approval.RelativeDisk = h.g.Approval.RelativeDisk
		case "workload":
			other.Workload = h.g.Workload
		case "runtime":
			other.Approval.RuntimeUID = 0
		case "bridge":
			other.Approval.Bridge = "br0"
		}
		if _, err := NewLaunchSet(h.p.owner, []LaunchGuest{h.g, other}, h.g.Approval.RuntimeUID, 61002); err != ErrLaunch {
			t.Fatal(which)
		}
	}
	real := h.s.inspect
	var n int
	h.s.inspect = func(d Definition, a Approval) (Registration, error) {
		n++
		if n == 2 {
			return Registration{}, errors.New("private disk error")
		}
		return real(d, a)
	}
	if h.call("prepare") != ErrLaunch || n != 2 {
		t.Fatal("no final preflight")
	}
	if run, err := h.p.guard.Outstanding(); err != nil || run != (migration.VMRun{}) {
		t.Fatal("reserved after failed preparation")
	}
}

func TestLaunchCallerProcessFields(t *testing.T) {
	line := "42 (vm) (helper)) S " + strings.Repeat("12 ", 18) + "99 0 1"
	if processTicks(line, 42) != 99 || processTicks(line, 41) != 0 || processTicks("42 (short) S", 42) != 0 || processTicks(strings.Replace(line, ") S ", ") Z ", 1), 42) != 0 {
		t.Fatal("process identity")
	}
	if !rootIDs("Name:\tservice\nUid:\t0 0 0 0\n") || rootIDs("Uid: 0 1 0 0") || rootIDs("Uid: 0 0 0 0\nUid: 0 0 0 0") {
		t.Fatal("process owner")
	}
	if _, err := callingHypervisor(); err == nil {
		t.Fatal("test executable mistaken for hypervisor")
	}
}
