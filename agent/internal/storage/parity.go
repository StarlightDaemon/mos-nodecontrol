package storage

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Where MOS's mos-snapraid script works (mos-rootfs
// rootfs_files/usr/local/bin/mos-snapraid, lines 14-25, 90-164 at the pinned
// 0.6.4-stable commit): the configuration of a pool with parity, the
// results of the last check, the marker file that exists while an operation
// runs, and the output of the last run of each operation (in RAM, so gone
// after a restart; with "preserve logs" on it is renamed with the date).
const (
	snapraidConf = "boot/config/snapraid"
	snapraidRun  = "run/snapraid"
	snapraidLogs = "var/log/snapraid"
	// logTail is how much of the end of a log is read.
	logTail = 256 << 10
)

var logDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// saw is what the logs show now: the latest finished sync and scrub.
type saw struct {
	Sync, Scrub *Run
	GoodSync    int64
}

// readParity returns nil when the pool has no SnapRAID configuration.
func readParity(root, pool string) (*Parity, saw) {
	var now saw
	conf, err := os.Lstat(filepath.Join(root, snapraidConf, pool+".conf"))
	if err != nil || !conf.Mode().IsRegular() {
		return nil, now
	}
	p := &Parity{}
	if _, err := os.Lstat(filepath.Join(root, snapraidRun, pool+".socket")); err == nil {
		p.Running = true
	}
	now.Sync, now.GoodSync = lastRun(root, pool, "sync", p.Running)
	now.Scrub, _ = lastRun(root, pool, "scrub", p.Running)
	p.Sync, p.Scrub, p.GoodSync = now.Sync, now.Scrub, now.GoodSync
	p.Check = readCheck(filepath.Join(root, snapraidConf, pool+".results"))
	return p, now
}

// lastRun finds the newest log of one operation on one pool and reads how it
// ended. While an operation runs, the newest log may be the one being
// written: a log that does not say how it ended is then skipped. good is
// when the newest successful one finished, 0 for none.
func lastRun(root, pool, op string, running bool) (best *Run, good int64) {
	dir := filepath.Join(root, snapraidLogs)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, pool+"-") || !strings.HasSuffix(name, "-"+op) {
			continue
		}
		middle := strings.TrimSuffix(strings.TrimPrefix(name, pool+"-"), "-"+op)
		if len(name) == len(pool)+1+len(op) {
			middle = ""
		} else if !logDate.MatchString(middle) {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		outcome := readOutcome(filepath.Join(dir, name), info.Size())
		if outcome == "" {
			if running {
				continue
			}
			outcome = "error" // ended without a summary: stopped or failed
		}
		r := &Run{Time: info.ModTime().Unix(), Outcome: outcome}
		best = later(r, best)
		if outcome == "ok" {
			good = max(good, r.Time)
		}
	}
	return best, good
}

// readOutcome is "ok", "error" or "" (the log does not say).
func readOutcome(path string, size int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if size > logTail {
		if _, err := f.Seek(size-logTail, io.SeekStart); err != nil {
			return ""
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, logTail))
	if err != nil {
		return ""
	}
	// The same tests mos-snapraid uses to choose its notice.
	if bytes.Contains(data, []byte("msg:fatal:")) {
		return "error"
	}
	out := ""
	for _, line := range bytes.Split(data, []byte("\n")) {
		switch {
		case bytes.HasPrefix(line, []byte("summary:exit:error")):
			return "error"
		case bytes.HasPrefix(line, []byte("summary:exit:ok")):
			out = "ok"
		}
	}
	return out
}

// readCheck reads MOS's results file, or nil.
func readCheck(path string) *Check {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var raw struct {
		Errors        *int   `json:"errors"`
		Unrecoverable *int   `json:"errors_unrecoverable"`
		Status        string `json:"status"`
		Time          string `json:"time"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	c := &Check{Time: printable(raw.Time, 32), Status: printable(raw.Status, 120), Errors: raw.Errors, Unrecoverable: raw.Unrecoverable}
	if c.Time == "" && c.Status == "" && c.Errors == nil && c.Unrecoverable == nil {
		return nil
	}
	return c
}
