package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

const ataState = `# smartd state file
temperature-min = 21
temperature-max = 44
ata-smart-attribute.0.id = 1
ata-smart-attribute.0.val = 200
ata-smart-attribute.0.raw = 0
ata-smart-attribute.1.id = 5
ata-smart-attribute.1.val = 200
ata-smart-attribute.1.raw = 8
ata-smart-attribute.2.id = 9
ata-smart-attribute.2.raw = 21474849066
ata-smart-attribute.3.id = 194
ata-smart-attribute.3.raw = 158913789987
ata-smart-attribute.4.id = 197
ata-smart-attribute.4.raw = 0
ata-smart-attribute.5.id = 199
ata-smart-attribute.5.raw = 3
ata-error-count = 2
`

func fixture(t *testing.T) string {
	t.Helper()
	root := testutil.TempDir(t)
	dir := filepath.Join(root, smartDir)
	testutil.WriteFile(t, filepath.Join(dir, "smartd.WDC_WD40EFRX_68N32N0-WD_WCC7K1234567.ata.state"), ataState)
	testutil.WriteFile(t, filepath.Join(dir, "smartd.Samsung_SSD_980-S64DNX0R123456.nvme.state"), "# nothing kept for NVMe\n")
	testutil.WriteFile(t, filepath.Join(dir, "smartd.Unknown_Disk-ZZ99.scsi.state"), "ata-smart-attribute.0.id = 194\nata-smart-attribute.0.raw = 31\n")
	testutil.WriteFile(t, filepath.Join(dir, "notes.txt"), "not a state file\n")
	ids := filepath.Join(root, "dev/disk/by-id")
	if err := os.MkdirAll(ids, 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"ata-WDC_WD40EFRX-68N32N0_WD-WCC7K1234567":       "../../sda",
		"ata-WDC_WD40EFRX-68N32N0_WD-WCC7K1234567-part1": "../../sda1",
		"nvme-Samsung_SSD_980_S64DNX0R123456":            "../../nvme0n1",
		"wwn-0x5000c500a1b2c3d4":                         "../../sda",
	} {
		if err := os.Symlink(target, filepath.Join(ids, link)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReadSMART(t *testing.T) {
	root := fixture(t)
	disks, found := readSMART(root)
	if !found || len(disks) != 3 {
		t.Fatalf("found %v, %d disks: %+v", found, len(disks), disks)
	}
	// Sorted by name: "" (the unmatched SCSI disk) first.
	scsi, nvme, ata := disks[0], disks[1], disks[2]
	if ata.Name != "sda" || ata.Model != "WDC WD40EFRX 68N32N0" || ata.Type != "ata" {
		t.Fatalf("ata disk: %+v", ata)
	}
	if ata.Reallocated == nil || *ata.Reallocated != 8 || ata.Pending == nil || *ata.Pending != 0 || !ata.Attention {
		t.Fatalf("ata counts: %+v", ata)
	}
	if ata.TempC == nil || *ata.TempC != 35 || ata.PowerOnHours == nil || *ata.PowerOnHours != 12586 {
		t.Fatalf("ata temperature or hours: %+v", ata)
	}
	if ata.CRCErrors == nil || *ata.CRCErrors != 3 || ata.ErrorLog == nil || *ata.ErrorLog != 2 || ata.Uncorrectable != nil {
		t.Fatalf("ata other counts: %+v", ata)
	}
	if nvme.Name != "nvme0n1" || nvme.Model != "Samsung SSD 980" || nvme.Attention || nvme.TempC != nil {
		t.Fatalf("nvme disk: %+v", nvme)
	}
	if scsi.Name != "" || scsi.Model != "Unknown Disk" || scsi.TempC == nil || *scsi.TempC != 31 {
		t.Fatalf("scsi disk: %+v", scsi)
	}
	raw, _ := json.Marshal(disks)
	for _, serial := range []string{"WCC7K1234567", "S64DNX0R123456", "ZZ99"} {
		if strings.Contains(string(raw), serial) {
			t.Fatalf("a serial number is in the answer: %s", raw)
		}
	}
}

func TestReadSMARTWithoutSmartd(t *testing.T) {
	disks, found := readSMART(testutil.TempDir(t))
	if found || disks == nil || len(disks) != 0 {
		t.Fatalf("got %v %+v", found, disks)
	}
}

func TestTwoDisksWithTheSameSerialAreNotNamed(t *testing.T) {
	l := links{"scsi-SATA_A_X1234": "sdb", "usb-B_X1234": "sdc", "ata-Other_X1234": "sdd"}
	if name, model := l.find("Disk-X1234"); name != "" || model != "Disk" {
		t.Fatalf("got %q %q", name, model)
	}
	l = links{"usb-B_X1234": "sdc"}
	if name, model := l.find("Disk-X1234"); name != "sdc" || model != "Disk" {
		t.Fatalf("got %q %q", name, model)
	}
}

func parityFixture(t *testing.T, root string) {
	t.Helper()
	testutil.WriteFile(t, filepath.Join(root, snapraidConf, "tank.conf"), "parity /mnt/p/snapraid.parity\n")
	testutil.WriteFile(t, filepath.Join(root, snapraidConf, "tank.results"), `{"errors":0,"errors_unrecoverable":0,"status":"No error detected.","time":"2026-12-01 03:00:00"}`)
	logs := filepath.Join(root, snapraidLogs)
	testutil.WriteFile(t, filepath.Join(logs, "tank-sync"), "msg:progress: x\nsummary:exit:ok\n")
	testutil.WriteFile(t, filepath.Join(logs, "tank-2026-11-20-scrub"), "summary:exit:ok\n")
	testutil.WriteFile(t, filepath.Join(logs, "tank-scrub"), "msg:fatal: disk gone\n")
	testutil.WriteFile(t, filepath.Join(logs, "tank-2-sync"), "summary:exit:error\n") // another pool
	stamp(t, filepath.Join(logs, "tank-sync"), logBase+1000)
	stamp(t, filepath.Join(logs, "tank-2026-11-20-scrub"), logBase+500)
	stamp(t, filepath.Join(logs, "tank-scrub"), logBase+400)
	stamp(t, filepath.Join(logs, "tank-2-sync"), logBase+2000)
}

// logBase puts the fixture logs a day before the collector test's clock.
const logBase = 1_800_000_000 - 86400

func stamp(t *testing.T, path string, unix int64) {
	t.Helper()
	if err := os.Chtimes(path, time.Unix(unix, 0), time.Unix(unix, 0)); err != nil {
		t.Fatal(err)
	}
}

func TestReadParity(t *testing.T) {
	root := testutil.TempDir(t)
	parityFixture(t, root)
	p, now := readParity(root, "tank")
	if p == nil || p.Running {
		t.Fatalf("parity: %+v", p)
	}
	if p.Sync == nil || *p.Sync != (Run{logBase + 1000, "ok"}) || now.Sync != p.Sync {
		t.Fatalf("sync: %+v", p.Sync)
	}
	if p.GoodSync != logBase+1000 || now.GoodSync != p.GoodSync {
		t.Fatalf("good sync: %d", p.GoodSync)
	}
	if p.Scrub == nil || *p.Scrub != (Run{logBase + 500, "ok"}) {
		t.Fatalf("scrub: %+v", p.Scrub)
	}
	if p.Check == nil || p.Check.Status != "No error detected." || *p.Check.Errors != 0 || p.Check.Time != "2026-12-01 03:00:00" {
		t.Fatalf("check: %+v", p.Check)
	}
	if p, _ := readParity(root, "other"); p != nil {
		t.Fatalf("a pool without parity: %+v", p)
	}
}

func TestAnUnfinishedLogIsSkippedWhileRunning(t *testing.T) {
	root := testutil.TempDir(t)
	testutil.WriteFile(t, filepath.Join(root, snapraidConf, "tank.conf"), "x\n")
	testutil.WriteFile(t, filepath.Join(root, snapraidLogs, "tank-sync"), "msg:progress: 40%\n")
	testutil.WriteFile(t, filepath.Join(root, snapraidRun, "tank.socket"), "")
	p, _ := readParity(root, "tank")
	if !p.Running || p.Sync != nil {
		t.Fatalf("while running: %+v", p)
	}
	if err := os.Remove(filepath.Join(root, snapraidRun, "tank.socket")); err != nil {
		t.Fatal(err)
	}
	p, _ = readParity(root, "tank")
	if p.Running || p.Sync == nil || p.Sync.Outcome != "error" || p.GoodSync != 0 {
		t.Fatalf("after it stopped without a summary: %+v", p)
	}
}

func TestOnlyTheEndOfALongLogIsRead(t *testing.T) {
	root := testutil.TempDir(t)
	path := filepath.Join(root, "log")
	testutil.WriteFile(t, path, "summary:exit:error\n"+strings.Repeat("x", logTail)+"\nsummary:exit:ok\n")
	info, _ := os.Stat(path)
	if got := readOutcome(path, info.Size()); got != "ok" {
		t.Fatalf("got %q", got)
	}
}

func TestRecordPointsAndSizeChanges(t *testing.T) {
	r, err := load(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	pool := metrics.Pool{Name: "tank", Total: 1000, Available: 600}
	if !r.add(pool, t0) || r.add(pool, t0.Add(time.Hour)) {
		t.Fatal("a point within six hours was added")
	}
	if !r.add(pool, t0.Add(PointEvery)) {
		t.Fatal("the point after six hours was not added")
	}
	pool.Total = 2000
	if !r.add(pool, t0.Add(PointEvery+time.Minute)) {
		t.Fatal("a size change was not recorded at once")
	}
	if r.add(pool, t0) {
		t.Fatal("a point from before the last was added")
	}
	for i := 0; i < MaxPoints+10; i++ {
		r.add(pool, t0.Add(time.Duration(i+2)*PointEvery))
	}
	if n := len(r.Pools["tank"].Points); n != MaxPoints {
		t.Fatalf("%d points kept", n)
	}
}

func TestRecordSurvivesASave(t *testing.T) {
	dir := testutil.TempDir(t)
	r, _ := load(dir)
	now := time.Now()
	r.add(metrics.Pool{Name: "tank", Total: 1000, Available: 400}, now)
	if !r.seen("tank", saw{Sync: &Run{now.Unix(), "ok"}}) || r.seen("tank", saw{Sync: &Run{now.Unix() - 10, "ok"}}) {
		t.Fatal("seen kept an older run")
	}
	r.Pools["gone"] = &poolRecord{Points: []point{{uint64(now.Add(-forget - time.Hour).Unix()), 1, 2}}}
	if err := r.save(dir, now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, RecordFile))
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("record file: %v %v", info, err)
	}
	back, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if back.Pools["gone"] != nil || back.Pools["tank"] == nil || back.Pools["tank"].Sync.Outcome != "ok" || len(back.Pools["tank"].Points) != 1 {
		t.Fatalf("loaded: %+v", back.Pools)
	}
}

func TestADamagedRecordStartsAgain(t *testing.T) {
	dir := testutil.TempDir(t)
	testutil.WriteFile(t, filepath.Join(dir, RecordFile), "{not json")
	r, err := load(dir)
	if err == nil || r == nil || len(r.Pools) != 0 {
		t.Fatalf("got %+v %v", r, err)
	}
	testutil.WriteFile(t, filepath.Join(dir, RecordFile), `{"version":1,"pools":{"../x":{"points":[[1,1,2]]},"tank":{"points":[[5,1,2],[4,1,2],[6,3,2],[7,1,2]],"sync":{"time":3,"outcome":"maybe"}}}}`)
	r, err = load(dir)
	if err != nil || len(r.Pools) != 1 || len(r.Pools["tank"].Points) != 2 || r.Pools["tank"].Sync != nil {
		t.Fatalf("got %+v %v", r.Pools, err)
	}
}

func line(start time.Time, days int, used0, perDay uint64) *poolRecord {
	q := &poolRecord{}
	for h := 0; h <= days*24; h += 6 {
		q.Points = append(q.Points, point{uint64(start.Add(time.Duration(h) * time.Hour).Unix()), used0 + perDay*uint64(h)/24, 1 << 40})
	}
	return q
}

func TestForecast(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if f := forecast(nil, 0, now); f.State != "learning" {
		t.Fatalf("no record: %+v", f)
	}
	if f := forecast(line(now.Add(-3*24*time.Hour), 3, 0, 1e9), 1e12, now); f.State != "learning" || f.Points == 0 {
		t.Fatalf("three days: %+v", f)
	}
	f := forecast(line(now.Add(-10*24*time.Hour), 10, 0, 1e9), 50e9, now)
	if f.State != "rising" || f.Days == nil || *f.Days != 50 {
		t.Fatalf("rising: %+v", f)
	}
	if f := forecast(line(now.Add(-10*24*time.Hour), 10, 5e9, 0), 50e9, now); f.State != "steady" || f.Days != nil {
		t.Fatalf("flat: %+v", f)
	}
	if f := forecast(line(now.Add(-10*24*time.Hour), 10, 0, 1e6), 1e12, now); f.State != "steady" {
		t.Fatalf("beyond a year: %+v", f)
	}
	// Only the last Window counts: thirty days ago it filled fast, now it does not.
	q := line(now.Add(-30*24*time.Hour), 30, 0, 0)
	for i := range q.Points[:len(q.Points)/2] {
		q.Points[i][1] = uint64(i) * 1e9
	}
	if f := forecast(q, 1e12, now); f.State != "steady" || f.Since < now.Add(-Window-time.Hour).Unix() {
		t.Fatalf("old growth counted: %+v", f)
	}
	// A size change starts the line again.
	q = line(now.Add(-10*24*time.Hour), 10, 0, 1e9)
	q.Points[len(q.Points)-1][2] = 2 << 40
	if f := forecast(q, 1e12, now); f.State != "learning" || f.Points != 1 {
		t.Fatalf("after a size change: %+v", f)
	}
}

func TestCleanAnswerFromAnotherServer(t *testing.T) {
	big, temp, days := uint64(5), 400, 9999
	neg := -1
	in := Answer{ObservedAt: 10, SMART: "other", History: "pool",
		Disks: []Disk{{Name: "../sda", Model: "M\x00odel", Type: "usb", TempC: &temp, Reallocated: &big}},
		Pools: []Pool{
			{Name: "tank", Forecast: Forecast{State: "rising", Days: &days}, Parity: &Parity{Sync: &Run{5, "weird"}, Check: &Check{Errors: &neg}}},
			{Name: "tank", Forecast: Forecast{State: "steady"}},
			{Name: "bad name", Forecast: Forecast{State: "steady"}},
		}}
	for i := 0; i < MaxDisks+5; i++ {
		in.Disks = append(in.Disks, Disk{Name: "sdb"})
	}
	out := Clean(in)
	if out.SMART != "none" || out.History != "pool" || len(out.Disks) != MaxDisks {
		t.Fatalf("answer: %+v", out)
	}
	d := out.Disks[0]
	if d.Name != "" || d.Model != "Model" || d.Type != "" || d.TempC != nil || !d.Attention {
		t.Fatalf("disk: %+v", d)
	}
	if len(out.Pools) != 1 || out.Pools[0].Forecast.State != "unknown" || out.Pools[0].Parity.Sync != nil || out.Pools[0].Parity.Check.Errors != nil {
		t.Fatalf("pools: %+v", out.Pools)
	}
}

func TestCollector(t *testing.T) {
	root := fixture(t)
	parityFixture(t, root)
	state := filepath.Join(root, "mnt/tank/nodecontrol")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	writable, pending := false, true
	now := time.Unix(1_800_000_000, 0)
	var warned []string
	c := New(Options{
		Root: root,
		Pools: func() ([]metrics.Pool, bool) {
			return []metrics.Pool{{Name: "tank", Total: 1000, Available: 500}, {Name: "../x", Total: 1}}, pending
		},
		StateDir: func() string { return state },
		Writable: func() bool { return writable },
		Now:      func() time.Time { return now },
		Warn:     func(msg string, err error) { warned = append(warned, msg) },
	})
	if a := c.Answer(); a.ObservedAt != 0 || a.SMART != "none" || a.Disks == nil {
		t.Fatalf("before the first read: %+v", a)
	}
	c.Collect()
	a := c.Answer()
	if a.SMART != "smartd" || len(a.Disks) != 3 || a.History != "none" || len(a.Pools) != 1 {
		t.Fatalf("first read: %+v", a)
	}
	if a.Pools[0].Forecast.State != "unknown" || a.Pools[0].Parity == nil || a.Pools[0].Parity.Sync.Time != logBase+1000 {
		t.Fatalf("pool without a record: %+v", a.Pools[0])
	}
	if _, err := os.Stat(filepath.Join(state, RecordFile)); !os.IsNotExist(err) {
		t.Fatal("the record was written while the folder was not on a pool")
	}
	writable = true
	c.Collect() // the sampler has not read the pools yet: the logs still count
	if _, err := os.Stat(filepath.Join(state, RecordFile)); err != nil {
		t.Fatal("the runs seen were not saved")
	}
	r, _ := load(state)
	if len(r.Pools["tank"].Points) != 0 {
		t.Fatal("a point was added before the sampler read the pools")
	}
	pending = false
	c.Collect()
	a = c.Answer()
	if a.History != "pool" || a.Pools[0].Forecast.State != "learning" || a.Pools[0].Forecast.Points != 1 {
		t.Fatalf("with a record: %+v", a)
	}
	// MOS's logs are in RAM: after a restart the record still knows the runs.
	if err := os.RemoveAll(filepath.Join(root, snapraidLogs)); err != nil {
		t.Fatal(err)
	}
	c2 := New(Options{Root: root, Pools: c.opts.Pools, StateDir: c.opts.StateDir, Writable: c.opts.Writable, Now: c.opts.Now})
	c2.Collect()
	if p := c2.Answer().Pools[0].Parity; p.Sync == nil || p.Sync.Time != logBase+1000 || p.Scrub == nil || p.Scrub.Time != logBase+500 {
		t.Fatalf("after a restart: %+v", p)
	}
	if len(warned) != 0 {
		t.Fatalf("warnings: %v", warned)
	}
}
