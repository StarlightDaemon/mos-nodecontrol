package federation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The automatic pairing lock's setting and its timing rule (OL-030, D-039).

func autoLockDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAutoLockIsOffByDefault(t *testing.T) {
	dir := autoLockDir(t)
	a, err := ReadAutoLock(dir)
	if err != nil || a.Minutes != 0 {
		t.Fatalf("%+v %v", a, err)
	}
	if due, _ := AutoLockDue(dir, time.Now().Add(1000*time.Hour)); due {
		t.Fatal("due with the setting off")
	}
	if v := AutoLockStatus(dir); v != nil {
		t.Fatalf("status with the setting off: %+v", v)
	}
	// Unlocking with the setting off writes nothing.
	if err := AutoLockUnlocked(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, AutoLockFile)); !os.IsNotExist(err) {
		t.Fatal("a settings file appeared without a setting")
	}
}

func TestAutoLockPeriodBounds(t *testing.T) {
	dir := autoLockDir(t)
	now := time.Unix(1_800_000_000, 0)
	for _, bad := range []int{-1, 1, 4, 10081, 1 << 30} {
		if err := SetAutoLock(dir, bad, now); err == nil || !strings.Contains(err.Error(), "5 to 10080") {
			t.Fatalf("%d minutes: %v", bad, err)
		}
	}
	for _, good := range []int{5, 60, 10080} {
		if err := SetAutoLock(dir, good, now); err != nil {
			t.Fatal(good, err)
		}
		if a, err := ReadAutoLock(dir); err != nil || a.Minutes != good || a.Since != now.Unix() {
			t.Fatalf("%+v %v", a, err)
		}
	}
	if err := SetAutoLock(dir, 0, now); err != nil {
		t.Fatal(err)
	}
	if a, _ := ReadAutoLock(dir); a.Minutes != 0 || a.Since != 0 {
		t.Fatalf("off: %+v", a)
	}
	info, err := os.Stat(filepath.Join(dir, AutoLockFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the setting's file: %v %v", info, err)
	}
}

// The period runs from the latest of: the setting saved, pairing unlocked,
// the last server added.
func TestAutoLockTiming(t *testing.T) {
	dir := autoLockDir(t)
	t0 := time.Unix(1_700_000_000, 0)
	if err := SetAutoLock(dir, 60, t0); err != nil {
		t.Fatal(err)
	}
	due := func(at time.Time) bool { d, m := AutoLockDue(dir, at); return d && m == 60 }
	if due(t0) || due(t0.Add(59*time.Minute+59*time.Second)) {
		t.Fatal("due before the period is over")
	}
	if !due(t0.Add(60 * time.Minute)) {
		t.Fatal("not due when the period is over")
	}
	if v := AutoLockStatus(dir); v == nil || v.Minutes != 60 || v.At != t0.Add(time.Hour).UTC().Format(time.RFC3339) || v.LockedAt != "" {
		t.Fatalf("%+v", v)
	}

	// A server is added 50 minutes in: the period starts again from there.
	added := t0.Add(50 * time.Minute)
	if err := os.WriteFile(filepath.Join(dir, RegistryFile), []byte(`{"version":2,"peers":{"`+strings.Repeat("ab", 32)+`":{"node_id":"7b8a2f52-6f0c-4c58-9f0e-2b3f4e5d6c7a","fingerprint":"`+strings.Repeat("ab", 32)+`","endpoint":"10.0.0.6:9443","added":`+itoa(added.Unix())+`}},"consumed":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if peers, err := Peers(dir); err != nil || len(peers) != 1 {
		t.Fatalf("the test's registry does not read: %v %v", peers, err)
	}
	if due(t0.Add(60*time.Minute)) || due(added.Add(59*time.Minute)) {
		t.Fatal("due less than the period after the last pairing")
	}
	if !due(added.Add(60 * time.Minute)) {
		t.Fatal("not due the period after the last pairing")
	}
	if v := AutoLockStatus(dir); v.At != added.Add(time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("%+v", v)
	}

	// It locks: no longer due, and the status says when and after how long.
	lockedAt := added.Add(61 * time.Minute)
	if err := SetPairingLock(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := AutoLockDone(dir, 60, lockedAt); err != nil {
		t.Fatal(err)
	}
	if due(lockedAt.Add(100 * time.Hour)) {
		t.Fatal("due while already locked")
	}
	if v := AutoLockStatus(dir); v == nil || v.At != "" || v.LockedAt != lockedAt.UTC().Format(time.RFC3339) || v.LockedAfter != 60 {
		t.Fatalf("%+v", v)
	}

	// The administrator unlocks: the period starts again from then, so the
	// server does not lock itself again at once, and the note is gone.
	unlocked := lockedAt.Add(3 * time.Hour)
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := AutoLockUnlocked(dir, unlocked); err != nil {
		t.Fatal(err)
	}
	if due(unlocked) || due(unlocked.Add(59*time.Minute)) {
		t.Fatal("locked itself again right after an unlock")
	}
	if !due(unlocked.Add(60 * time.Minute)) {
		t.Fatal("not due the period after the unlock")
	}
	if v := AutoLockStatus(dir); v.LockedAt != "" || v.At != unlocked.Add(time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("%+v", v)
	}

	// Turned off while a lock it made is in force: the note stays until the
	// unlock, and nothing is due.
	if err := SetPairingLock(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := AutoLockDone(dir, 60, unlocked.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := SetAutoLock(dir, 0, unlocked.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if v := AutoLockStatus(dir); v == nil || v.Minutes != 0 || v.LockedAt == "" {
		t.Fatalf("%+v", v)
	}
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := AutoLockUnlocked(dir, unlocked.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if v := AutoLockStatus(dir); v != nil {
		t.Fatalf("off and unlocked: %+v", v)
	}
	if due(unlocked.Add(1000 * time.Hour)) {
		t.Fatal("due with the setting off")
	}
}

func itoa(v int64) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var out []byte
	for ; v > 0; v /= 10 {
		out = append([]byte{digits[v%10]}, out...)
	}
	return string(out)
}

// A damaged setting never acts: nothing is due, the status says so, and a
// lock that is on stays on.
func TestAutoLockDamagedSettingDoesNothing(t *testing.T) {
	for what, content := range map[string]string{
		"not JSON":        "{",
		"another version": `{"version":2,"minutes":60}`,
		"too short":       `{"version":1,"minutes":1}`,
		"too long":        `{"version":1,"minutes":999999}`,
		"negative time":   `{"version":1,"minutes":60,"since":-5}`,
		"oversized":       `{"version":1,"minutes":60,"x":"` + strings.Repeat("y", 2000) + `"}`,
	} {
		dir := autoLockDir(t)
		if err := os.WriteFile(filepath.Join(dir, AutoLockFile), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadAutoLock(dir); err == nil {
			t.Fatalf("%s: read without an error", what)
		}
		if due, _ := AutoLockDue(dir, time.Now().Add(10000*time.Hour)); due {
			t.Fatalf("%s: a damaged setting asked for the lock", what)
		}
		if v := AutoLockStatus(dir); v == nil || v.Problem == "" || v.Minutes != 0 {
			t.Fatalf("%s: %+v", what, v)
		}
		if err := AutoLockUnlocked(dir, time.Now()); err == nil {
			t.Fatalf("%s: the damaged file was silently replaced", what)
		}
	}
}

// Nothing in this file can turn the lock off.
func TestAutoLockNeverUnlocks(t *testing.T) {
	dir := autoLockDir(t)
	now := time.Unix(1_800_000_000, 0)
	if err := SetPairingLock(dir, true); err != nil {
		t.Fatal(err)
	}
	steps := []func() error{
		func() error { return SetAutoLock(dir, 60, now) },
		func() error { return AutoLockDone(dir, 60, now) },
		func() error { return AutoLockUnlocked(dir, now) },
		func() error { return SetAutoLock(dir, 0, now) },
		func() error { AutoLockDue(dir, now.Add(100*time.Hour)); AutoLockStatus(dir); return nil },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatal(i, err)
		}
		if !PairingLocked(dir) {
			t.Fatalf("step %d removed the pairing lock", i)
		}
	}
	src, err := os.ReadFile("autolock.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, never := range []string{"SetPairingLock(", "os.Remove(filepath.Join(dir, LockFile", "lockFile"} {
		if strings.Contains(string(src), never) {
			t.Fatalf("autolock.go touches the lock marker (%s); it must only read it", never)
		}
	}
}

// With the network process on its own, the time a server was added comes
// from the network process. A time in the future must not put the lock off.
func TestAutoLockIgnoresAnAddedTimeInTheFuture(t *testing.T) {
	dir := autoLockDir(t)
	t0 := time.Unix(1_700_000_000, 0)
	if err := SetAutoLock(dir, 60, t0); err != nil {
		t.Fatal(err)
	}
	far := t0.Add(10 * 365 * 24 * time.Hour)
	if err := os.WriteFile(filepath.Join(dir, RegistryFile), []byte(`{"version":2,"peers":{"`+strings.Repeat("ab", 32)+`":{"node_id":"7b8a2f52-6f0c-4c58-9f0e-2b3f4e5d6c7a","fingerprint":"`+strings.Repeat("ab", 32)+`","endpoint":"10.0.0.6:9443","added":`+itoa(far.Unix())+`}},"consumed":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if peers, err := Peers(dir); err != nil || len(peers) != 1 {
		t.Fatalf("the test's registry does not read: %v %v", peers, err)
	}
	if due, _ := AutoLockDue(dir, t0.Add(59*time.Minute)); due {
		t.Fatal("due early")
	}
	if due, _ := AutoLockDue(dir, t0.Add(60*time.Minute)); !due {
		t.Fatal("an added time in the future put the automatic lock off")
	}
	// Once that time has really come it counts like any other.
	if due, _ := AutoLockDue(dir, far.Add(time.Minute)); due {
		t.Fatal("due one minute after a pairing")
	}
	if due, _ := AutoLockDue(dir, far.Add(60*time.Minute)); !due {
		t.Fatal("not due the period after the pairing")
	}
}
