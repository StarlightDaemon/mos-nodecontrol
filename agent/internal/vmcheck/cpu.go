package vmcheck

import (
	"context"
	"strings"
	"time"
)

const maxCPUFeatures = 1024

// A ModelFit describes the host CPU, not the hypervisor's realized CPU
// or the extra features, topology and state of the selected guest.
type ModelFit string

const (
	Unknown      ModelFit = "unknown"
	Identical    ModelFit = "identical"
	Superset     ModelFit = "superset"
	Incompatible ModelFit = "incompatible"
)

func (fit ModelFit) Valid() bool {
	switch fit {
	case Unknown, Identical, Superset, Incompatible:
		return true
	}
	return false
}

func CPUModel(name string) bool {
	switch strings.ToLower(name) {
	case "host", "host-model", "host-passthrough", "max", "unknown", "default", "native":
		return false
	}
	return identifier.MatchString(name)
}

// CheckModel passes only a restricted model name as XML character data.
// A failed command, native diagnostic, changed wording or unavailable
// capability always means unknown. No file path comes from the caller.
func (p Probe) CheckModel(parent context.Context, model string) ModelFit {
	if !CPUModel(model) {
		return Unknown
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	input := `<cpu match="exact"><model fallback="forbid">` + model + `</model></cpu>` + "\n"
	text, err := p.readInput(ctx, input, "cpu-compare", "/dev/stdin", "--validate")
	if err != nil {
		return Unknown
	}
	switch text {
	case "Host CPU is a superset of CPU described in /dev/stdin":
		return Superset
	case "Host CPU is identical to CPU described in /dev/stdin":
		return Identical
	case "CPU described in /dev/stdin is incompatible with host CPU":
		return Incompatible
	}
	return Unknown
}

// ModelChecks reports both sides separately. A named model can fit even
// though the guest as configured would lose CPU features during a move.
func ModelChecks(source, destination ModelFit) []Observation {
	one := func(subject string, fit ModelFit) Observation {
		switch fit {
		case Superset:
			return Observation{subject, "observed", "The host reports a superset of the requested CPU model."}
		case Identical:
			return Observation{subject, "observed", "The host reports an exact match for the requested CPU model."}
		case Incompatible:
			return Observation{subject, "blocked", "The host reports that the requested CPU model is incompatible."}
		default:
			return Observation{subject, "unknown", "Could not confirm this CPU model with the read-only host comparison."}
		}
	}
	return []Observation{
		one("Source CPU model", source),
		one("Destination CPU model", destination),
		{"Guest CPU", "unverified", "Verify KVM support and the CPU features in use by this guest separately. The comparison leaves the VM unchanged."},
	}
}
