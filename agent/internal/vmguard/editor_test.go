package vmguard

import (
	"encoding/json"
	"strings"
	"testing"
)

const savedEdit = `<metadata>
 <mos:config xmlns:mos="mos:1">
 <mos:xmlEdited>true</mos:xmlEdited>
 <mos:editedAt>2026-07-14T01:02:03.123Z</mos:editedAt>
 </mos:config>
</metadata>`

func withEdit(raw, marker string) string { return strings.Replace(raw, "</uuid>", "</uuid>"+marker, 1) }

func TestMOSEditMarker(t *testing.T) {
	original := parsed(t, layout)
	saved := parsed(t, withEdit(layout, savedEdit))
	if original.digest == saved.digest || original.portable == saved.portable {
		t.Fatal("lost editor marker")
	}
	later := parsed(t, withEdit(layout, strings.Replace(savedEdit, ".123Z", ".456Z", 1)))
	if later.digest == saved.digest || later.portable != saved.portable {
		t.Fatal("edit time must stay local")
	}
	loaded, err := observedDefinition(withEdit(runningXML(), savedEdit), "7", 61001, 61002)
	if err != nil || loaded != saved {
		t.Fatal("active layout differs", err)
	}
	start, _, err := parseLaunch(withEdit(callbackXML(true), savedEdit), true, 61001, 61002)
	if err != nil || start != saved {
		t.Fatal("launch definition differs", err)
	}
	if raw, err := json.Marshal(saved); err != nil || string(raw) != "{}" {
		t.Fatal("leaked local metadata")
	}
	for _, item := range [][2]string{
		{"mos:1", "mos:2"}, {"mos:config", "other:config"}, {"mos:xmlEdited", "xmlEdited"},
		{"mos:editedAt", "editedAt"}, {"true", "false"}, {"2026-07-14", "2026-02-29"}, {".123Z", "Z"}, {".123Z", ".123+00:00"},
		{"<metadata>", `<metadata other="x">`}, {"</metadata>", savedEdit + "</metadata>"}, {"</metadata>", "</metadata>" + savedEdit},
		{"</mos:config>", `<mos:other>private</mos:other></mos:config>`},
		{"</mos:config>", `<mos:xmlEdited>true</mos:xmlEdited></mos:config>`},
		{"<mos:editedAt>", `<mos:editedAt type="x">`}, {"true", `<q:other xmlns:q="extra"/>true`},
		{"<mos:config", `<mos:config xmlns:other="other"`}, {"true", "<!--unknown-->true"},
	} {
		marker := strings.ReplaceAll(savedEdit, item[0], item[1])
		if _, err := Parse(withEdit(layout, marker)); err != ErrDefinition {
			t.Fatal("unknown editor layout accepted", item[0])
		}
	}
	for _, bad := range []string{"<features>", "<devices>", "<os>", "<name>", `<model fallback="forbid">`} {
		raw := strings.Replace(layout, bad, bad+savedEdit, 1)
		if _, err := Parse(raw); err == nil || raw == layout {
			t.Fatal("wrong parent", bad)
		}
	}
}

func TestMOSEditNamedCPU(t *testing.T) {
	for _, name := range []string{"host", "HOST-MODEL", "Host-Passthrough", "DEFAULT", "max", "native", "Unknown"} {
		if _, err := Parse(strings.Replace(layout, "Sample-v1", name, 1)); err == nil || NamedCPU(name) {
			t.Fatal("host-dependent name", name)
		}
	}
}
