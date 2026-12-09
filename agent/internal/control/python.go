package control

import (
	"errors"
	"os"
)

// Python runs the three native helpers (runtime.py, compose_plan.py,
// provision.py). MOS does not install Python 3 for its own sake: in MOS
// 0.6.4 it arrives as a dependency of Debian's yq (mos-rootfs
// chroot-script.sh L22 to L27 lists yq, not python3; platform review D4).
// So it is checked, and a missing interpreter is named instead of failing
// with "no such file" halfway through a step.
var Python = "/usr/bin/python3"

// HelperPython reports a missing or unusable interpreter.
func HelperPython() error {
	st, err := os.Stat(Python)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return errors.New("Python 3 is missing at " + Python + ": MOS NodeControl needs it to adopt, prepare and move workloads, so these are refused. " +
			"MOS 0.6.3 and 0.6.4 include it; if a MOS update removed it, keep the workloads where they are and report it")
	}
	return nil
}
