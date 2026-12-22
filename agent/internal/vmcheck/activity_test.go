package vmcheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func migrationHelp() string {
	parts := []string{"  NAME", "    migrate - sample", "  SYNOPSIS", "    migrate <domain> [--tls] [--live]", "  OPTIONS", "    [--domain] name", "    [--desturi] uri"}
	for _, flag := range strings.Fields("live suspend persistent xml persistent-xml tls tls-destination change-protection abort-on-error copy-storage-all copy-storage-synchronous-writes migrate-disks disks-uri") {
		parts = append(parts, "    --"+flag+"   option")
	}
	return strings.Join(parts, "\n")
}

func TestMigrationOptionsRequireExactSourceControls(t *testing.T) {
	raw := migrationHelp()
	general, copy := migrationOptions(raw)
	if general != observed || copy != observed {
		t.Fatal("missing expected options")
	}
	for _, row := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(row, "    --") {
			continue
		}
		flag := strings.Fields(row)[0]
		changed := strings.Replace(raw, row, "    "+flag+"-extra   mentions "+flag, 1)
		g, c := migrationOptions(changed)
		switch flag {
		case "--copy-storage-all", "--copy-storage-synchronous-writes", "--migrate-disks", "--disks-uri":
			if g != observed || c != blocked {
				t.Fatal("copy option", flag)
			}
		default:
			if g != blocked || c != observed {
				t.Fatal("control", flag)
			}
		}
	}
	for _, bad := range []string{"", raw + raw, raw + "\n    --tls second", raw + "\n  UNKNOWN", strings.Replace(raw, "migrate -", "rename -", 1), strings.Repeat(" ", 1<<16) + raw} {
		if g, c := migrationOptions(bad); g != uncertain || c != uncertain {
			t.Fatal("ambiguous client help")
		}
	}
}

func TestLiveInspectionUsesOnlyReadOnlyQueriesAndFixedDetails(t *testing.T) {
	for _, tc := range []struct{ cmd, reply, subject, want string }{
		{"", "", "VM activity", "observed"},
		{"", "", "Live controls", "observed"},
		{"", "", "Local disk copy", "observed"},
		{"", "", "Disk activity", "observed"},
		{"", "", "Disk errors", "observed"},
		{"", "", "Destination pause", "unverified"},
		{"domjobinfo " + testID + " --rawstats", "Job type: 1\nprivate-marker", "VM activity", "blocked"},
		{"domjobinfo " + testID + " --rawstats", "Job type: 0\nJob type: 2", "VM activity", "unknown"},
		{"domjobinfo " + testID + " --rawstats", "", "VM activity", "unknown"},
		{"domblkerror " + testID, "vda: private-marker", "Disk errors", "blocked"},
		{"domblkerror " + testID, "", "Disk errors", "unknown"},
		{"blockjob " + testID + " vda --info", "No current block job for vdb", "Disk activity", "blocked"},
		{"blockjob " + testID + " vda --info", "private-marker", "Disk activity", "blocked"},
		{"blockjob " + testID + " vda --info", "", "Disk activity", "unknown"},
		{"help migrate", "private-marker", "Live controls", "unknown"},
		{"help migrate", strings.Replace(migrationHelp(), "--suspend ", "--postcopy ", 1), "Live controls", "blocked"},
	} {
		p, data := simulated(t)
		if tc.cmd != "" {
			data[tc.cmd] = tc.reply
		}
		g, err := p.Guest(t.Context(), "guest-a")
		if err != nil || g.Mode != "live" {
			t.Fatal("guest mode", err)
		}
		found := 0
		checks := Compare(g, Host{}, Host{})
		for _, item := range checks {
			if item.Subject == tc.subject && item.Status == tc.want {
				found++
			}
		}
		raw, _ := json.Marshal([]any{g, checks})
		for _, needle := range []string{testID, "private-marker", "Job type:", "--suspend", "blockjob", "No current block job"} {
			if strings.Contains(string(raw), needle) {
				t.Fatal("native report leaked", tc.subject)
			}
		}
		if found != 1 || checks[len(checks)-1].Status != "blocked" {
			t.Fatal("unsafe report", tc.subject, tc.want, tc.reply)
		}
	}
}

func TestLiveInspectionChecksEveryDiskAndRechecksJob(t *testing.T) {
	p, data := simulated(t)
	data["blockjob "+testID+" vdb --info"] = "No current block job for vdb"
	disks := []Disk{{Target: "vda"}, {Target: "vdb"}}
	previous := p.Run
	jobs, blocks := 0, 0
	p.Run = func(ctx context.Context, args ...string) (string, error) {
		switch args[3] {
		case "domjobinfo":
			jobs++
			if jobs == 2 {
				return "Job type: 2", nil
			}
		case "blockjob":
			blocks++
			if blocks == 4 {
				return "", errors.New("private-marker")
			}
		}
		return previous(ctx, args...)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := p.activity(ctx, testID, "7", disks)
	if a.diskJob != observed || a.job != blocked || jobs != 2 || blocks != 2 {
		t.Fatal("missed concurrent job", a)
	}
	if state := p.activity(ctx, testID, "7", disks); state.diskJob != uncertain || blocks != 4 {
		t.Fatal("missed unreadable disk", state)
	}
	for _, invalid := range []string{"0", "01", "-", "1 ", "2147483648"} {
		if state := p.activity(ctx, testID, invalid, disks); state != (liveActivity{}) {
			t.Fatal("bad instance")
		}
	}
	for _, invalid := range []string{"--abort", "private-marker", "../../other", "vda"} {
		if state := p.activity(ctx, testID, "7", []Disk{{Target: "vda"}, {Target: invalid}}); state.diskJob != uncertain {
			t.Fatal("unverified disk")
		}
	}
}

func TestStoppedAndChangedGuestAvoidActiveDiskQueries(t *testing.T) {
	p, data := simulated(t)
	key := "dumpxml " + testID
	data[key] = strings.Replace(data[key], "vda", "vdb", 1)
	delete(data, "blockjob "+testID+" vda --info")
	delete(data, "domblkerror "+testID)
	g, err := p.Guest(t.Context(), "guest-a")
	if err != nil || g.activity.diskHealth != uncertain || g.activity.diskJob != uncertain || g.activity.job != observed {
		t.Fatal("active layout mismatch")
	}
	stopped := strings.NewReplacer("running", "shut off", "Id: 7", "Id: -").Replace(details)
	data["dominfo guest-a"], data["dominfo "+testID] = stopped, stopped
	delete(data, "help migrate")
	delete(data, "domjobinfo "+testID+" --rawstats")
	g, err = p.Guest(t.Context(), "guest-a")
	if err != nil || g.activity != (liveActivity{}) {
		t.Fatal("stopped VM queried for activity")
	}
	for _, item := range Compare(g, Host{}, Host{}) {
		if item.Subject == "VM activity" {
			t.Fatal("live report on stopped guest")
		}
	}
}
