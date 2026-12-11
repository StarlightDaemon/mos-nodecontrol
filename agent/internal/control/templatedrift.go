package control

import (
	"bufio"
	"regexp"
	"slices"
	"strings"
)

// A container prepared here before keeps its approved settings in the saved
// template (runtime/provision.py). Preparation refuses when the container's
// settings no longer match it, apart from MOS's description and web link,
// which it refreshes (OL-067, D-087). The plan says so before Move is offered,
// naming the setting lines that differ and never their values.

// templateSettings reads the setting lines of an LXC configuration or saved
// template: comments (MOS's notes among them) and the lines each server
// writes for itself (its rootfs path, its name and the start check) left out.
func templateSettings(raw []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		switch key {
		case "lxc.rootfs.path", "lxc.uts.name", "lxc.hook.pre-start":
			continue
		}
		if _, seen := out[key]; seen {
			// Preparation refuses a repeated setting; mark it as differing.
			out[key] = "\x00repeated"
			continue
		}
		out[key] = strings.TrimSpace(value)
	}
	return out
}

var settingName = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

// differingSettings names the setting lines that differ between the
// container's configuration and the saved template.
func differingSettings(config, template []byte) []string {
	now, saved := templateSettings(config), templateSettings(template)
	var names []string
	for k, v := range now {
		if w, ok := saved[k]; !ok || w != v {
			names = append(names, k)
		}
	}
	for k := range saved {
		if _, ok := now[k]; !ok {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	shown := names[:0]
	for _, n := range names {
		if settingName.MatchString(n) {
			shown = append(shown, n)
		} else if !slices.Contains(shown, "a setting with an unusual name") {
			shown = append(shown, "a setting with an unusual name")
		}
	}
	return shown
}

// templateTie is the plan's refusing line when the container's settings
// differ from those saved when it was first prepared here. Nothing is said
// when the saved template cannot be read: preparation then decides.
func templateTie(config []byte, template string) (Tie, bool) {
	if config == nil || template == "" {
		return Tie{}, false
	}
	saved, err := readSmall(template, 1<<20)
	if err != nil {
		return Tie{}, false
	}
	names := differingSettings(config, saved)
	if len(names) == 0 {
		return Tie{}, false
	}
	return Tie{"setting",
		"the container's settings differ from those saved when it was first prepared on this server (setting lines: " + strings.Join(names, ", ") + ")",
		"preparation refuses a changed setting. Set these back in MOS to what they were when the container was first prepared here, then plan again. " +
			"Only the description and the web link may change; they move with the container", true}, true
}
