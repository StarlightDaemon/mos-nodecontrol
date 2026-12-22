package vmcheck

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestKVMRuntimeIdentity(t *testing.T) {
	const label = `<baselabel type="kvm">+120:+121</baselabel>`
	const model = `<secmodel><model>dac</model><doi>0</doi>` + label + `<baselabel type="qemu">+120:+121</baselabel></secmodel>`
	host := func(models string) string { return "<host>" + models + "</host>" }
	caps := func(hosts string) string { return "<capabilities>" + hosts + "</capabilities>" }
	valid := caps(host(model))
	p, replies := simulated(t)
	replies["capabilities"] = valid
	ok := func() bool { return p.RuntimeMatches(t.Context(), 120, 121) }
	if !ok() {
		t.Fatal("unrecognized account")
	}
	for _, bad := range []string{
		"", caps(host(model) + host("")), caps(host(model + model)), caps(host("")), caps(host(strings.Replace(model, label, label+label, 1))),
		strings.Replace(valid, "<model>", "<model>dac</model><model>", 1),
		strings.Replace(valid, "+120", "+121", 1), strings.Replace(valid, ":+121", ":+122", 1), strings.Replace(valid, "+120", "+0120", 1),
		strings.Replace(valid, "kvm", "qemu", 1), strings.Replace(valid, "dac", "none", 1), strings.Replace(valid, "+120", "<text>+120</text>", 1),
		strings.Replace(valid, `type="kvm"`, `type="kvm" type="qemu"`, 1),
	} {
		replies["capabilities"] = bad
		if ok() {
			t.Fatal("ambiguous runtime")
		}
	}
	calls := 0
	p.Run = func(context.Context, ...string) (string, error) {
		calls++
		return valid, errors.New("sensitive service diagnostic")
	}
	if ok() || calls != 1 {
		t.Fatal("failed command accepted")
	}
	if p.RuntimeMatches(t.Context(), 0, 121) || p.RuntimeMatches(t.Context(), 120, 65534) || calls != 1 {
		t.Fatal("invalid IDs")
	}
	p.Platform = func() (bool, bool) { return true, false }
	if ok() || calls != 1 {
		t.Fatal("called libvirt without a local socket")
	}
}
