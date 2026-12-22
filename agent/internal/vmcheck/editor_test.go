package vmcheck

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMOSEditInventory(t *testing.T) {
	const edit = `<metadata><mos:config xmlns:mos="mos:1"><mos:xmlEdited>true</mos:xmlEdited><mos:editedAt>2026-01-02T01:02:03.456Z</mos:editedAt></mos:config></metadata>`
	const live = "dumpxml " + testID
	const saved = live + " --inactive"
	p, data := simulated(t)
	insert := func(marker string) string { return strings.Replace(sampleXML, "</uuid>", "</uuid>"+marker, 1) }
	data[live], data[saved] = insert(edit), insert(edit)
	g, err := p.Guest(t.Context(), "guest-a")
	if err != nil || g.changed || g.CPU != "Sample-CPU" {
		t.Fatal("rejected matching editor marker", err)
	}
	raw, err := json.Marshal(g)
	if err != nil || strings.Contains(string(raw), "2026-") || strings.Contains(string(raw), "editedAt") {
		t.Fatal("edit leaked")
	}
	for _, marker := range []string{"", strings.Replace(edit, ".456Z", ".457Z", 1)} {
		data[live] = insert(marker)
		g, err := p.Guest(t.Context(), "guest-a")
		if err != nil || !g.changed {
			t.Fatal("changed edit marker missed")
		}
	}
	for _, marker := range []string{edit + edit, strings.Replace(edit, "mos:1", "other", 1), strings.Replace(edit, "true", "false", 1), strings.Replace(edit, "</metadata>", "<other/></metadata>", 1)} {
		data[saved] = insert(marker)
		if _, err := p.Guest(t.Context(), "guest-a"); err != ErrGuest {
			t.Fatal("unknown metadata accepted")
		}
	}
	if decodeXML(strings.Replace(capsXML, "<host>", edit+"<host>", 1), &capabilities{}) {
		t.Fatal("allowed marker in host capabilities")
	}
}

func TestMOSEditHostDependentCPU(t *testing.T) {
	for _, name := range []string{"host", "MAX", "Native", "default", "Host-Model", "host-passthrough"} {
		p, data := simulated(t)
		for _, suffix := range []string{"", " --inactive"} {
			data["dumpxml "+testID+suffix] = strings.Replace(sampleXML, "Sample-CPU", name, 1)
		}
		g, err := p.Guest(t.Context(), "guest-a")
		if err != nil || g.CPU != "unknown" || !strings.Contains(strings.Join(g.Issues, " "), "CPU model cannot be confirmed") {
			t.Fatal("unsafe custom CPU label", name, err)
		}
	}
}
