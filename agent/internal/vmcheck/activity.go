package vmcheck

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

// Read only the local source. Do not send guest identity, disk targets,
// native output or job details to a peer. These observations can change
// immediately and are never sufficient to issue a start or migration.
type liveActivity struct {
	job, diskJob, diskHealth, client, copy evidence
}

type evidence uint8

const (
	uncertain evidence = iota
	observed
	blocked
)

// virsh help is a client-side prerequisite, not an indication that a
// hypervisor accepts the flags or authenticates any connection. Exclude
// prose and the synopsis, which also mention optional and related flags.
func migrationOptions(raw string) (evidence, evidence) {
	if len(raw) > 64<<10 || strings.Count(raw, "\n  OPTIONS\n") != 1 {
		return uncertain, uncertain
	}
	head, section, _ := strings.Cut(raw, "\n  OPTIONS\n")
	if !strings.Contains(head, "\n    migrate - ") {
		return uncertain, uncertain
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(section, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasPrefix(line, "    ") {
			return uncertain, uncertain
		}
		flag := fields[0]
		if seen[flag] || !strings.HasPrefix(flag, "--") && !strings.HasPrefix(flag, "[--") {
			return uncertain, uncertain
		}
		seen[flag] = true
	}
	if !seen["[--domain]"] || !seen["[--desturi]"] {
		return uncertain, uncertain
	}
	have := func(flags ...string) evidence {
		for _, flag := range flags {
			if !seen["--"+flag] {
				return blocked
			}
		}
		return observed
	}
	return have("live", "suspend", "persistent", "xml", "persistent-xml", "tls", "tls-destination", "change-protection", "abort-on-error"),
		have("copy-storage-all", "copy-storage-synchronous-writes", "migrate-disks", "disks-uri")
}

func (p Probe) domainJob(ctx context.Context, id string) evidence {
	text, err := p.read(ctx, "domjobinfo", id, "--rawstats")
	if err != nil {
		return uncertain
	}
	if text == "Job type: 0" {
		return observed
	}
	first, _, _ := strings.Cut(text, "\n")
	if slices.Contains([]string{"Job type: 1", "Job type: 2"}, first) {
		return blocked
	}
	return uncertain
}

func (p Probe) activity(ctx context.Context, id, instance string, disks []Disk) liveActivity {
	var a liveActivity
	n, e := strconv.ParseUint(instance, 10, 31)
	if !uuidPattern.MatchString(id) || e != nil || n == 0 || strconv.FormatUint(n, 10) != instance || len(disks) > maxDisks {
		return a
	}
	if help, err := p.read(ctx, "help", "migrate"); err == nil {
		a.client, a.copy = migrationOptions(help)
	}
	a.job = p.domainJob(ctx, id)
	if len(disks) > 0 {
		if health, err := p.read(ctx, "domblkerror", id); err == nil {
			switch {
			case health == "No errors found":
				a.diskHealth = observed
			case health != "":
				a.diskHealth = blocked
			}
		}
		a.diskJob = observed
		checked := map[string]bool{}
		for _, disk := range disks {
			target := disk.Target
			if !diskName.MatchString(target) || checked[target] {
				a.diskJob = uncertain
				break
			}
			checked[target] = true
			text, err := p.read(ctx, "blockjob", id, target, "--info")
			if err != nil || text == "" {
				a.diskJob = uncertain
				break
			}
			if text != "No current block job for "+target {
				a.diskJob = blocked
				break
			}
		}
	}
	// Report a job that began while the disks were being checked. A later
	// idle sample cannot erase an earlier conflict or an unreadable state.
	if a.job == observed {
		a.job = p.domainJob(ctx, id)
	}
	return a
}

func (a liveActivity) findings(check func(string, string, string)) {
	report := func(subject string, state evidence, ok, problem, unknown string) {
		switch state {
		case observed:
			check(subject, "observed", ok)
		case blocked:
			check(subject, "blocked", problem)
		default:
			check(subject, "unknown", unknown)
		}
	}
	report("VM activity", a.job, "No active hypervisor job was reported during the disk check.", "Another VM job is running. Wait for it to finish and check again.", "Could not rule out a competing VM job.")
	report("Disk activity", a.diskJob, "No block job was reported for the listed disks.", "A disk job or conflicting reply needs review. Check every disk before moving.", "Could not verify every disk for competing operations.")
	report("Disk errors", a.diskHealth, "The hypervisor reported no disk errors.", "Check the hypervisor disk report and resolve any errors before moving.", "Could not read the VM disk error report.")
	report("Live controls", a.client, "The local client lists TLS, paused arrival, configuration protection and separate running and saved definitions.", "The local client lacks required live migration options.", "Could not confirm the local live migration options.")
	report("Local disk copy", a.copy, "The local client lists full disk copying, disk selection and synchronous writes.", "The local client lacks required full disk copy options.", "Could not confirm the local disk copy options.")
	check("Destination pause", "unverified", "The destination must stay paused and reject independent start and resume requests until ownership transfers.")
}
