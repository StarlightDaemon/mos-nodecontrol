package dockercheck

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
)

func decode(raw []byte, dst any) bool {
	return len(raw) <= limit && jsoncheck.UniqueKeys(raw) && json.Unmarshal(raw, dst) == nil
}

type declaredMount struct {
	Host, Container, Mode string
}
type declaredPort struct {
	Host, Container json.RawMessage
	Protocol        string
}
type definition struct {
	Name, Repo, Network              string
	NoUpdate                         bool `json:"no_autoupdate"`
	Privileged                       bool
	IP                               string `json:"custom_ip"`
	CPU                              string `json:"cpu_set"`
	Extra                            string `json:"extra_parameters"`
	Post                             string `json:"post_parameters"`
	Paths                            []declaredMount
	Ports                            []declaredPort
	Devices, GPUs, Variables, Labels []json.RawMessage
}

type bootRow struct {
	Name, Repo, Local string
	Autostart         *bool
}

func parseDefinition(data []byte, name string) (definition, bool) {
	var d definition
	if !decode(data, &d) || d.Name != name || d.Repo == "" || len(d.Repo) > 512 || len(d.Paths) > 32 || len(d.Ports) > 64 {
		return definition{}, false
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(data, &keys) != nil {
		return definition{}, false
	}
	for k := range keys {
		if strings.ToLower(k) != k {
			return definition{}, false
		}
	}
	if d.Network == "" {
		d.Network = "bridge"
	}
	return d, true
}

func parseBoot(data []byte, name string) (bootRow, bool) {
	var rows []bootRow
	if !decode(data, &rows) || len(rows) > 2048 {
		return bootRow{}, false
	}
	var b bootRow
	for _, r := range rows {
		if r.Name == name {
			if b.Name != "" || r.Autostart == nil || r.Repo == "" {
				return bootRow{}, false
			}
			b = r
		}
	}
	return b, b.Name == name
}

var pinned = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*@sha256:[a-f0-9]{64}$`)

func pinnedDigest(ref string) string {
	if !pinned.MatchString(ref) {
		return ""
	}
	_, digest, _ := strings.Cut(ref, "@")
	if digest == "sha256:"+strings.Repeat("0", 64) {
		return ""
	}
	return digest
}

func cleanPath(path string) bool {
	return len(path) > 1 && len(path) <= 4096 && filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\n\r\t:")
}

func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") || a == "/" || b == "/"
}

func portValue(raw json.RawMessage) string {
	s := string(raw)
	if len(s) > 0 && s[0] == '"' && json.Unmarshal(raw, &s) != nil {
		return ""
	}
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != s {
		return ""
	}
	return s
}
