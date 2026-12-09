package control

import "testing"

// The fallback for a destination on 0.9.20 or older drops only MOS's comment
// notes and says whether there were any to drop.
func TestWithoutNotes(t *testing.T) {
	fields := map[string]string{"lxc.include": "/usr/share/lxc/config/common.conf", "lxc.net.0.link": "br0",
		"#container_description": "Media server", "#container_webui": "http://[IP]:8096"}
	bare, had := withoutNotes(fields)
	if !had || len(bare) != 2 || bare["lxc.net.0.link"] != "br0" || bare["#container_webui"] != "" {
		t.Fatalf("withoutNotes = %v, %v", bare, had)
	}
	if len(fields) != 4 {
		t.Fatal("the original fields must stay as they were")
	}
	if _, had := withoutNotes(bare); had {
		t.Fatal("no notes left: nothing to retry")
	}
}
