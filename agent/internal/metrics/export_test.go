package metrics

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// promSample is one parsed line of the export.
type promSample struct {
	name   string
	labels map[string]string
	value  float64
}

var (
	metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelName  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// parseLabels reads `{a="x",b="y"}` strictly, undoing the three escapes the
// format allows inside a value (backslash, double quote, line feed).
func parseLabels(s string) (map[string]string, error) {
	out := map[string]string{}
	if s == "" {
		return out, nil
	}
	if s[0] != '{' || s[len(s)-1] != '}' {
		return nil, fmt.Errorf("labels not in braces: %q", s)
	}
	s = s[1 : len(s)-1]
	for s != "" {
		eq := strings.IndexByte(s, '=')
		if eq < 0 || len(s) < eq+2 || s[eq+1] != '"' {
			return nil, fmt.Errorf("bad label near %q", s)
		}
		name := s[:eq]
		if !labelName.MatchString(name) {
			return nil, fmt.Errorf("bad label name %q", name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("label %q twice", name)
		}
		var val strings.Builder
		i := eq + 2
		for {
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated value for %q", name)
			}
			c := s[i]
			if c == '"' {
				break
			}
			if c == '\n' {
				return nil, fmt.Errorf("raw line feed in value of %q", name)
			}
			if c == '\\' {
				if i+1 >= len(s) {
					return nil, fmt.Errorf("dangling backslash")
				}
				switch s[i+1] {
				case '\\':
					val.WriteByte('\\')
				case '"':
					val.WriteByte('"')
				case 'n':
					val.WriteByte('\n')
				default:
					return nil, fmt.Errorf("bad escape \\%c", s[i+1])
				}
				i += 2
				continue
			}
			val.WriteByte(c)
			i++
		}
		out[name] = val.String()
		s = s[i+1:]
		if s != "" {
			if s[0] != ',' || len(s) == 1 {
				return nil, fmt.Errorf("bad separator near %q", s)
			}
			s = s[1:]
		}
	}
	return out, nil
}

// parseExport is a strict reader of the Prometheus text format as far as
// this export uses it. It returns the samples in order and the families that
// have a TYPE.
func parseExport(raw []byte) ([]promSample, map[string]bool, error) {
	text := string(raw)
	if text == "" || !strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\n\n") {
		return nil, nil, fmt.Errorf("output must end in exactly one newline")
	}
	var samples []promSample
	helped, typed := map[string]bool{}, map[string]bool{}
	closed := map[string]bool{} // families whose samples ended
	current := ""
	seen := map[string]bool{}
	for n, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fail := func(f string, a ...any) ([]promSample, map[string]bool, error) {
			return nil, nil, fmt.Errorf("line %d %q: %s", n+1, line, fmt.Sprintf(f, a...))
		}
		if line == "" {
			return fail("blank line")
		}
		switch {
		case strings.HasPrefix(line, "# HELP "):
			parts := strings.SplitN(line[len("# HELP "):], " ", 2)
			if len(parts) != 2 || parts[1] == "" || !metricName.MatchString(parts[0]) {
				return fail("bad HELP")
			}
			if helped[parts[0]] {
				return fail("second HELP")
			}
			if current != "" {
				closed[current] = true
			}
			helped[parts[0]], current = true, parts[0]
		case strings.HasPrefix(line, "# TYPE "):
			parts := strings.Split(line[len("# TYPE "):], " ")
			if len(parts) != 2 || parts[1] != "gauge" || !metricName.MatchString(parts[0]) {
				return fail("bad TYPE")
			}
			if typed[parts[0]] || !helped[parts[0]] || parts[0] != current {
				return fail("TYPE twice or not right after its HELP")
			}
			typed[parts[0]] = true
		case strings.HasPrefix(line, "#"):
			return fail("unknown comment")
		default:
			// The value is after the last space; label values may hold spaces.
			sp := strings.LastIndexByte(line, ' ')
			if sp < 0 {
				return fail("no value")
			}
			head, valText := line[:sp], line[sp+1:]
			name, lab := head, ""
			if i := strings.IndexByte(head, '{'); i >= 0 {
				name, lab = head[:i], head[i:]
			}
			if !metricName.MatchString(name) {
				return fail("bad metric name")
			}
			if !strings.HasPrefix(name, "mos_nodecontrol_") {
				return fail("name without the mos_nodecontrol_ prefix")
			}
			labels, err := parseLabels(lab)
			if err != nil {
				return fail("%v", err)
			}
			v, err := strconv.ParseFloat(valText, 64)
			if err != nil {
				return fail("value: %v", err)
			}
			if name != current || !typed[name] {
				if closed[name] {
					return fail("samples of a family are not together")
				}
				return fail("promSample before its HELP and TYPE")
			}
			if seen[head] {
				return fail("duplicate promSample")
			}
			seen[head] = true
			samples = append(samples, promSample{name, labels, v})
		}
	}
	for name := range helped {
		if !typed[name] {
			return nil, nil, fmt.Errorf("%s has HELP without TYPE", name)
		}
	}
	return samples, typed, nil
}

func find(t *testing.T, samples []promSample, name string, labels map[string]string) float64 {
	t.Helper()
	for _, s := range samples {
		if s.name != "mos_nodecontrol_"+name || len(s.labels) != len(labels) {
			continue
		}
		ok := true
		for k, v := range labels {
			ok = ok && s.labels[k] == v
		}
		if ok {
			return s.value
		}
	}
	t.Fatalf("no promSample %s%v", name, labels)
	return 0
}

// exportHost is a host with two cores, one pool and a promSample taken.
func exportHost(t *testing.T, opts Options) (*host, *Sampler) {
	h := newHost(t)
	h.cpu([2]uint64{100, 900}, [2]uint64{100, 900})
	s := h.sampler(opts)
	s.Refresh()
	s.r.prime()
	h.cpu([2]uint64{400, 1000}, [2]uint64{100, 1300})
	h.step(s)
	return h, s
}

func TestExportIsNilBeforeTheFirstSample(t *testing.T) {
	h := newHost(t)
	s := h.sampler(Options{})
	if got := s.Export(ExportInfo{}); got != nil {
		t.Fatalf("export before any promSample: %q", got)
	}
	s.Refresh()
	s.r.prime()
	if got := s.Export(ExportInfo{}); got != nil {
		t.Fatalf("export after one reading only: %q", got)
	}
	h.step(s)
	if s.Export(ExportInfo{}) == nil {
		t.Fatal("no export after a promSample")
	}
}

func TestExportValues(t *testing.T) {
	h := newHost(t)
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - xfs /dev/sdb1 rw\n")
	h.write("sys/class/net/eth0/device/vendor", "0x0000\n")
	h.write("sys/class/net/eth1/device/vendor", "0x0000\n")
	h.net(map[string][2]uint64{"eth0": {1000, 2000}, "eth1": {0, 0}})
	h.cpu([2]uint64{100, 900}, [2]uint64{100, 900})
	s := h.sampler(Options{Primary: func() string { return "eth0" }})
	s.Refresh()
	s.r.prime()
	h.cpu([2]uint64{400, 1000}, [2]uint64{100, 1300})
	h.net(map[string][2]uint64{"eth0": {11000, 5000}, "eth1": {5000, 0}})
	h.step(s)

	raw := s.Export(ExportInfo{PluginVersion: "1.2.3", MOSVersion: "7.0.1"})
	samples, _, err := parseExport(raw)
	if err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	const kb = 1024
	for name, want := range map[string]float64{
		"cpu_busy_percent":       37.5,
		"load1":                  float64(float32(0.52)),
		"load5":                  1.25,
		"load15":                 2,
		"memory_total_bytes":     16000000 * kb,
		"memory_used_bytes":      4000000 * kb,
		"memory_cached_bytes":    4000000 * kb,
		"memory_available_bytes": 12000000 * kb,
		"swap_total_bytes":       4000000 * kb,
		"swap_used_bytes":        1000000 * kb,
		"uptime_seconds":         86410,
		"cpu_threads":            float64(s.Static().Threads),
		"sample_time_seconds":    float64(h.now.Unix()),
	} {
		if got := find(t, samples, name, nil); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if find(t, samples, "cpu_core_busy_percent", map[string]string{"core": "0"}) != 75 ||
		find(t, samples, "cpu_core_busy_percent", map[string]string{"core": "1"}) != 0 {
		t.Error("per-core lines are wrong")
	}
	cores := 0
	for _, s := range samples {
		if s.name == "mos_nodecontrol_cpu_core_busy_percent" {
			cores++
		}
	}
	if cores != 2 {
		t.Errorf("%d per-core lines, want 2", cores)
	}
	cur := s.Current()
	if find(t, samples, "network_receive_bytes_per_second", map[string]string{"scope": "primary"}) != float64(cur.RxPrimary) ||
		find(t, samples, "network_receive_bytes_per_second", map[string]string{"scope": "all"}) != float64(cur.RxAll) ||
		find(t, samples, "network_transmit_bytes_per_second", map[string]string{"scope": "primary"}) != float64(cur.TxPrimary) ||
		find(t, samples, "network_transmit_bytes_per_second", map[string]string{"scope": "all"}) != float64(cur.TxAll) {
		t.Errorf("network lines differ from the promSample: %+v", cur)
	}
	if cur.RxPrimary != 1000 || cur.RxAll != 1500 {
		t.Errorf("fixture rates unexpected: %+v", cur)
	}
	if find(t, samples, "pool_size_bytes", map[string]string{"pool": "tank"}) != 1000<<30 ||
		find(t, samples, "pool_available_bytes", map[string]string{"pool": "tank"}) != 250<<30 {
		t.Error("pool lines are wrong")
	}
	if find(t, samples, "info", map[string]string{"plugin_version": "1.2.3", "mos_version": "7.0.1"}) != 1 {
		t.Error("info line is wrong")
	}
}

func TestExportTemperatureOnlyWithASensor(t *testing.T) {
	_, s := exportHost(t, Options{})
	raw := s.Export(ExportInfo{})
	if strings.Contains(string(raw), "temperature") {
		t.Fatalf("temperature without a sensor:\n%s", raw)
	}
	if _, _, err := parseExport(raw); err != nil {
		t.Fatal(err)
	}

	h := newHost(t)
	h.write("sys/class/hwmon/hwmon0/name", "coretemp\n")
	h.write("sys/class/hwmon/hwmon0/temp1_input", "45000\n")
	s = h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	h.step(s)
	samples, typed, err := parseExport(s.Export(ExportInfo{}))
	if err != nil {
		t.Fatal(err)
	}
	if !typed["mos_nodecontrol_cpu_temperature_celsius"] || find(t, samples, "cpu_temperature_celsius", nil) != 45 {
		t.Fatal("temperature family missing or wrong")
	}
}

func TestExportEscapesLabelValues(t *testing.T) {
	nasty := "a\"b\\c\nd"
	h := newHost(t)
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - xfs /dev/sdb1 rw\n")
	s := h.sampler(Options{KnownPool: func() (string, string) { return nasty, "/mnt/tank" }})
	s.Refresh()
	s.r.prime()
	h.step(s)
	raw := s.Export(ExportInfo{PluginVersion: nasty, MOSVersion: nasty})
	escaped := `a\"b\\c\nd`
	if !strings.Contains(string(raw), `plugin_version="`+escaped+`"`) {
		t.Fatalf("labels are not escaped:\n%s", raw)
	}
	samples, _, err := parseExport(raw)
	if err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	if find(t, samples, "info", map[string]string{"plugin_version": nasty, "mos_version": nasty}) != 1 {
		t.Fatal("info label does not round-trip")
	}
	// The sampler cleans pool names before the export sees them, so the
	// pool label is whatever was kept; it must still be a valid label.
	pools := 0
	for _, smp := range samples {
		if smp.name == "mos_nodecontrol_pool_size_bytes" {
			pools++
			if want := strings.Map(func(r rune) rune {
				if r == '"' || r == '\\' || r == '\n' {
					return -1
				}
				return r
			}, smp.labels["pool"]); want != smp.labels["pool"] {
				t.Fatalf("pool label %q holds a character that needed escaping", smp.labels["pool"])
			}
		}
	}
	if pools != 1 {
		t.Fatalf("%d pools listed, want 1", pools)
	}
}

func TestExportParserRejectsBadText(t *testing.T) {
	// The parser must itself be strict, or the format tests prove nothing.
	for name, text := range map[string]string{
		"no final newline": "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a 1",
		"blank line":       "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\n\nmos_nodecontrol_a 1\n",
		"two final lines":  "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a 1\n\n",
		"promSample first": "mos_nodecontrol_a 1\n# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\n",
		"duplicate":        "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a 1\nmos_nodecontrol_a 2\n",
		"bad prefix":       "# HELP a x\n# TYPE a gauge\na 1\n",
		"bad value":        "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a one\n",
		"bad escape":       "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{l=\"\\t\"} 1\n",
		"bad label name":   "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{1l=\"x\"} 1\n",
		"split family":     "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{l=\"1\"} 1\n# HELP mos_nodecontrol_b x\n# TYPE mos_nodecontrol_b gauge\nmos_nodecontrol_b 1\nmos_nodecontrol_a{l=\"2\"} 1\n",
		"second TYPE":      "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a 1\n",
		"counter type":     "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a counter\nmos_nodecontrol_a 1\n",
		"unterminated":     "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{l=\"x} 1\n",
		"raw quote inside": "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{l=\"x\"y\"} 1\n",
		"duplicate labels": "# HELP mos_nodecontrol_a x\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{l=\"x\",l=\"y\"} 1\n",
	} {
		if _, _, err := parseExport([]byte(text)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good := "# HELP mos_nodecontrol_a x y\n# TYPE mos_nodecontrol_a gauge\nmos_nodecontrol_a{l=\"x y\",m=\"\"} 1.5e+10\n"
	if _, _, err := parseExport([]byte(good)); err != nil {
		t.Errorf("good text refused: %v", err)
	}
}

func TestExportHasNoPathsAddressesOrInterfaceNames(t *testing.T) {
	h := newHost(t)
	h.write("sys/class/net/enp3s0/device/vendor", "0x0000\n")
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - xfs /dev/sdb1 rw\n")
	h.write("proc/cpuinfo", "processor\t: 0\nmodel name\t: Example CPU 10.0.0.5\nphysical id\t: 0\ncore id\t\t: 0\n\n")
	h.net(map[string][2]uint64{"eth0": {1, 1}})
	s := h.sampler(Options{Primary: func() string { return "enp3s0" }, KnownPool: func() (string, string) { return "tank", "/mnt/tank" }})
	s.Refresh()
	s.r.prime()
	h.step(s)
	raw := string(s.Export(ExportInfo{PluginVersion: "1.0.0", MOSVersion: "7.0.0"}))
	if !strings.Contains(raw, `pool="tank"`) {
		t.Fatalf("pool missing:\n%s", raw)
	}
	if _, _, err := parseExport([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	for what, re := range map[string]string{
		"a slash":           `/`,
		"an IPv4 address":   `\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`,
		"an interface name": `enp3s0|eth0|\blo\b`,
		"a mount path":      `mnt`,
		"a device name":     `sdb1`,
	} {
		if found := regexp.MustCompile(re).FindString(raw); found != "" {
			t.Fatalf("export contains %s (%q):\n%s", what, found, raw)
		}
	}
}

// Pool names are cleaned before they reach the export, so the escaping of
// the pool label cannot be reached through a sampler; check it directly.
func TestLabelEscaping(t *testing.T) {
	for in, want := range map[string]string{
		"plain":     "plain",
		"a\"b":      `a\"b`,
		"a\\b":      `a\\b`,
		"a\nb":      `a\nb`,
		"\\\"\n":    `\\\"\n`,
		"ünï cödé ": "ünï cödé ",
		`already\n`: `already\\n`,
	} {
		if got := label(in); got != want {
			t.Errorf("label(%q) = %q, want %q", in, got, want)
		}
		back, err := parseLabels(`{pool="` + label(in) + `"}`)
		if err != nil || back["pool"] != in {
			t.Errorf("label(%q) does not round-trip: %q, %v", in, back, err)
		}
	}
}
