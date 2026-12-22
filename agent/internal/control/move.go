package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
	"golang.org/x/sys/unix"
)

// Profiles are installed on each participating node by its local administrator.
// All execution paths and import specifications come from that node's profile.
type Profile struct {
	ProtectedCompose bool            `json:"protected_compose,omitempty"`
	ProtectedLXC     bool            `json:"protected_lxc,omitempty"`
	Storage          *storagePin     `json:"storage_pin,omitempty"`
	Segment          *networkSegment `json:"network_segment,omitempty"`
	ID               string          `json:"id"`
	Kind             string          `json:"kind"`
	Name             string          `json:"name"`
	Peers            []string        `json:"peers"`
	Data             string          `json:"data"`
	Definition       string          `json:"definition"`
	Template         string          `json:"template"`
	Guest            migration.Guest `json:"guest"`
}

func (s *Service) profiles() ([]Profile, error) {
	path := filepath.Join(s.Config.StateDir, "profiles.json")
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("the list of move profiles, %s, is not read: it must be a regular file owned by the user MOS NodeControl runs as and not writable by group or others (the plugin writes it with mode 0600), and it is not, or it could not be checked. Find out what changed it", path)
	}
	var ps []Profile
	if e := decode(io.LimitReader(f, 1<<20), &ps); e != nil {
		return nil, e
	}
	if err := s.validateProfiles(ps); err != nil {
		return nil, err
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].ID < ps[j].ID })
	return ps, nil
}

// mosIdle refuses while MOS is working on the LXC container: a backup,
// restore, snapshot or clone started from MOS's page (its active_operation),
// from MOS's command-line tool, or an lxc-snapshot or lxc-copy run that names
// the container. It does not wait (platform review B3).
func (s *Service) mosIdle(ctx context.Context, name string) error {
	root := s.procRoot
	if root == "" {
		root = "/proc"
	}
	if op := inventory.CLIOperation(root, name); op != "" {
		return fmt.Errorf("MOS is running %s for container %s; try the move again when it has finished", op, name)
	}
	op, err := s.Federation.Inventory.LXCOperation(ctx, name)
	if err != nil && s.Write != nil {
		// The session that unlocks workload controls can ask too.
		if other, again := s.Write.LXCOperation(ctx, name); again == nil {
			op, err = other, nil
		}
	}
	if err != nil {
		return err
	}
	if op != "" {
		return fmt.Errorf("MOS is running a %s of container %s; try the move again when it has finished", op, name)
	}
	return nil
}

// ProfileNames returns the LXC container name of each move profile in the
// state folder, by workload ID, for writing start checks. A file that is not
// private gives no names.
func ProfileNames(stateDir string) map[string]string {
	out := map[string]string{}
	f, err := os.OpenFile(filepath.Join(stateDir, "profiles.json"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return out
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return out
	}
	var ps []Profile
	if json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&ps) != nil {
		return out
	}
	for _, p := range ps {
		if p.Kind == "lxc" && id(p.ID) && migration.ValidContainerName(p.Name) {
			out[p.ID] = p.Name
		}
	}
	return out
}

func (s *Service) profile(workload, peer string) (Profile, error) {
	ps, e := s.profiles()
	if e == nil {
		for _, p := range ps {
			if p.ID == workload && (peer == "" || slices.Contains(p.Peers, peer)) {
				return p, nil
			}
		}
		e = errors.New("matching local migration profile and approved peer required")
	}
	return Profile{}, e
}

type offer struct {
	Segment         *networkSegment   `json:"network_segment,omitempty"`
	MappingRevision string            `json:"mapping_revision,omitempty"`
	Layout          string            `json:"layout,omitempty"`
	Grant           migration.Grant   `json:"grant"`
	Manifest        artifact.Manifest `json:"manifest"`
	Guest           migration.Guest   `json:"guest"`
}

func stageKey(g migration.Grant) string {
	g.Digest = ""
	b, _ := json.Marshal(g)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type runtimeAdapter struct {
	inspection *os.File
	s          *Service
	ctx        context.Context
	p          Profile
	dir        *mos.PoolDir
	offer      offer
}

func (r runtimeAdapter) run(op string, g migration.Grant, out any) error {
	return r.invoke(op, g, out, nil)
}

func (r runtimeAdapter) invoke(op string, g migration.Grant, out any, verifiedArchive *os.File) error {
	if r.s.native == nil {
		if e := HelperPython(); e != nil {
			return e
		}
	}
	if err := r.s.checkStorage(r.ctx, r.p); err != nil {
		return err
	}
	if g.Transaction != "" {
		if err := r.checkProtection(g); err != nil {
			return err
		}
	}
	if r.inspection != nil && (verifiedArchive != nil || (op != "layout" && op != "source-check" && op != "target-check")) {
		return errors.New("a placement preview cannot change a workload")
	}
	if r.s.native != nil {
		return r.s.native(r, op, g, out)
	}
	if r.p.Kind == "compose" && (op == "source-check" || op == "target-check" || op == "adopt" || op == "quarantine" || op == "activate") {
		real, e := filepath.EvalSymlinks(r.p.Template)
		if e != nil || real != r.p.Template {
			return errors.New("canonical local template required")
		}
		template, e := os.ReadFile(r.p.Template)
		if e != nil {
			return errors.New("local stack template unavailable")
		}
		if e := r.s.Federation.Inventory.CheckStack(r.ctx, r.p.Name, sha256.Sum256(template)); e != nil {
			return e
		}
	}
	if r.p.Kind == "lxc" && (op == "source-check" || op == "target-check" || op == "adopt" || op == "quarantine" || op == "activate") {
		if e := r.s.mosIdle(r.ctx, r.p.Name); e != nil {
			if op == "activate" {
				if g.KeepStopped {
					return fmt.Errorf("this server owns container %s but has not confirmed installation without starting it: %w. Resolve the MOS operation and resume from the source", r.p.Name, e)
				}
				// Ownership has passed: the container stays stopped on both
				// servers until the move is resumed (candidate review M-03).
				return fmt.Errorf("this server owns container %s now but does not start it yet: %w. It stays stopped on both servers; when this is fixed, resume the move on the source server", r.p.Name, e)
			}
			return e
		}
	}
	pool := r.s.storagePath(r.p.Storage)
	input := map[string]any{"profile": r.p, "pool": pool, "state": r.s.Config.StateDir, "grant": g, "stagekey": stageKey(g)}
	if r.p.Storage != nil {
		input["state_pool"] = r.s.Config.StatePoolRoot()
	}
	dir := r.inspection
	if dir != nil {
		if !mos.MatchesMount(r.s.Config.MountInfoPath, pool, dir) {
			return errors.New("the pool changed during the placement preview")
		}
		input["poolfd"] = 3
	} else {
		if !r.dir.Mounted() {
			return fmt.Errorf("the pool that holds MOS NodeControl's transfer folder (%s) is no longer mounted, so this step did not run", pool)
		}
		// Child processes see the pinned directory through the parent descriptor.
		var err error
		dir, err = os.Open(r.dir.Path())
		if err != nil {
			return err
		}
		defer dir.Close()
		input["stagefd"] = 3
	}
	files := []*os.File{dir}
	if verifiedArchive != nil {
		input["archivefd"] = 4
		files = append(files, verifiedArchive)
	}
	b, e := json.Marshal(input)
	if e != nil {
		return e
	}
	helperOp := op
	if op == "activate" && g.KeepStopped {
		if r.p.Kind != "lxc" {
			return migration.ErrAuthority
		}
		// A pre-upgrade helper must fail without executing its start path.
		helperOp = "install-stopped"
	}
	data, e := r.runHelper(helperOp, b, files)
	if e != nil {
		return e
	}
	if r.p.Kind == "lxc" && (op == "adopt" || op == "activate") {
		// A start check was written: keep the decision program beside it,
		// so the check still decides after an uninstall (D-077). Best
		// effort: without the copy the check refuses every start then.
		program := r.s.gateProgram
		if program == "" {
			program = migration.InstalledProgram
		}
		_, _ = migration.KeepGateProgram(r.s.Config.StateDir, program)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// runHelper runs runtime.py for one step with its input and descriptors.
func (r runtimeAdapter) runHelper(op string, input []byte, files []*os.File) ([]byte, error) {
	if r.s.helper != nil {
		return r.s.helper(op, input, files)
	}
	cmd := exec.CommandContext(r.ctx, Python, "-I", "/usr/lib/mos-nodecontrol/runtime.py", op)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.ExtraFiles = files
	cmd.Stdin = bytes.NewReader(input)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, e := cmd.Output()
	if e != nil {
		return nil, fmt.Errorf("%s: %s", op, strings.TrimSpace(stderr.String()))
	}
	return data, nil
}
func (r runtimeAdapter) Quarantine(g migration.Grant) error { return r.run("quarantine", g, nil) }
func (r runtimeAdapter) Prepare(g migration.Grant) error {
	c, base, e := r.s.client(g.Source)
	if e != nil {
		return e
	}
	f, e := r.archive(g, true)
	if e != nil {
		return e
	}
	defer f.close()
	// The request for the archive is signed like every control request. The
	// archive itself is checked against the digest in the signed offer.
	path := "artifact/" + g.Workload + "/" + g.Transaction
	fetch := *c
	fetch.Transport = signingTransport{base: c.Transport, s: r.s, node: g.Source, path: path,
		guard: func(body io.Reader) io.Reader { return r.checkedArchive(body, f, g, true) }}
	if e := artifact.Receive(r.ctx, &fetch, base+path, f.data, r.offer.Manifest); e != nil {
		return e
	}
	if err := r.s.writeAuthority(r.ctx, g.Source); err != nil {
		return err
	}
	if !r.dir.Mounted() || f.check(r.offer.Manifest.Length, false) != nil {
		return errArchiveFile
	}
	return r.invoke("prepare", g, nil, f.data)
}
func (s *Service) adapter(ctx context.Context, workload, peer string) (runtimeAdapter, error) {
	return s.openAdapter(ctx, workload, peer, false)
}

func (a runtimeAdapter) close() {
	if a.inspection != nil {
		a.inspection.Close()
	} else {
		a.dir.Close()
	}
}

func (s *Service) openAdapter(ctx context.Context, workload, peer string, inspect bool) (runtimeAdapter, error) {
	p, e := s.profile(workload, peer)
	if e != nil {
		return runtimeAdapter{}, e
	}
	if e := s.checkStorage(ctx, p); e != nil {
		return runtimeAdapter{}, e
	}
	pool := s.storagePath(p.Storage)
	if inspect {
		if e := mos.CheckPrivateFolder(s.Config.StatePoolRoot()); e != nil {
			return runtimeAdapter{}, e
		}
		anchor, err := os.OpenFile(pool, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return runtimeAdapter{}, errors.New("the migration pool could not be opened for inspection")
		}
		if !mos.MatchesMount(s.Config.MountInfoPath, pool, anchor) {
			anchor.Close()
			return runtimeAdapter{}, errors.New("configured pool is unavailable")
		}
		return runtimeAdapter{s: s, ctx: ctx, p: p, inspection: anchor}, nil
	}
	if e := s.ensureLedgerDir(); e != nil {
		return runtimeAdapter{}, e
	}
	dir, e := mos.OpenPoolDir(s.Config.MountInfoPath, pool, "transfers")
	return runtimeAdapter{s: s, ctx: ctx, p: p, dir: dir}, e
}

// Adoption is available only from the private console socket. It also installs
// the persistent native start gate before assigning epoch one.
func (s *Service) Adopt(w http.ResponseWriter, r *http.Request) {
	if e := s.ready(); e != nil {
		write(w, nil, e)
		return
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	err := s.adopt(r.Context(), r.PathValue("id"))
	write(w, err == nil, err)
}
func (s *Service) adopt(ctx context.Context, id string) error {
	a, e := s.adapter(ctx, id, "")
	if e != nil {
		return e
	}
	defer a.dir.Close()
	phase, _, _, e := s.ledger().Status(a.p.ID)
	if e == nil && phase != "" {
		e = migration.ErrAuthority
	}
	if e == nil {
		e = a.run("adopt", migration.Grant{Workload: a.p.ID}, nil)
	}
	if e == nil {
		e = s.ledger().Adopt(a.p.ID)
	}
	return e
}

var errResumeChanged = migration.Refused("this interrupted move no longer matches the source record. Refresh Moves and check both servers before acting")

func (s *Service) move(ctx context.Context, workload, dest, txn string, progress func(int, string) error) error {
	return s.moveFor(ctx, workload, dest, txn, moveExpectation{}, progress)
}

// A Resume action is pinned to the transaction the operator saw. Check it
// at execution, before recording the new task's intent. A completed move or
// a return to this node must never turn a stale Resume into a fresh move.
func (s *Service) moveFor(ctx context.Context, workload, dest, txn string, expected moveExpectation, progress func(int, string) error) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Hour)
	defer cancel()
	a, e := s.adapter(ctx, workload, dest)
	if e != nil {
		return e
	}
	defer a.dir.Close()
	ledger := s.ledger()
	phase, epoch, prior, e := ledger.Status(workload)
	if e != nil {
		return e
	}
	if expected.resume != "" && (prior.Transaction != expected.resume || prior.Workload != workload || prior.Source != s.NodeID() || prior.Destination != dest ||
		(phase != "fencing" && phase != "fenced" && phase != "relinquished")) {
		return errResumeChanged
	}
	g := migration.Grant{Transaction: txn, Workload: workload, Source: s.NodeID(), Destination: dest, Epoch: epoch + 1}
	if batch := expected.batch; batch != nil {
		if phase != "owner" || expected.resume != "" || expected.review != nil {
			return errBatchChanged
		}
		if batch.grant.KeepStopped {
			expected.state = "stopped"
		} else {
			expected.state = "running"
		}
	}
	if phase == "owner" {
		// A new move: the placement rule is checked before anything is
		// recorded or fenced (D-067). A move already under way is finished
		// whatever the rule says now.
		if e := s.checkRule(ctx, a.p.Kind+"/"+a.p.Name, dest); e != nil {
			return e
		}
		if e := s.chooseRunState(ctx, a.p, &g, expected.state); e != nil {
			return e
		}
		if !g.PreservesProtection(prior) || expected.review != nil && expected.review.protectedStorage != g.Protected() {
			return errSourceProtection
		}
	}
	if phase != "owner" {
		if prior.Destination != dest || prior.Source != s.NodeID() {
			return migration.ErrAuthority
		}
		g = prior
	}
	if expected.batch != nil && expected.batch.grant != g {
		return errBatchChanged
	}
	if !migration.TransferComplete(phase) && phase != "relinquished" && phase != "owner" {
		if err := a.checkProtection(g); err != nil {
			return err
		}
	}
	if err := recordMoveIntent(a.dir.Path(), txn, g); err != nil {
		return err
	}
	if migration.TransferComplete(phase) {
		if g.KeepStopped {
			return progress(95, "Destination previously confirmed installation without a start.")
		}
		return progress(95, "Destination previously confirmed activation for this move.")
	}
	guest := a.p.Guest
	guest.ID = workload
	guest.Kind = a.p.Kind
	guest.Name = a.p.Name
	o := offer{Grant: g, Guest: guest, Segment: a.p.Segment}
	if e = s.checkSourceNetwork(a.p); e != nil {
		return e
	}
	if expected.review != nil && phase == "owner" && a.p.Segment != nil {
		o.MappingRevision = expected.review.destination
	}
	if phase == "relinquished" {
		return s.finishMove(ctx, o, progress)
	}
	if a.p.Kind == "compose" {
		if e := a.run("layout", g, &o.Layout); e != nil {
			return e
		}
	}
	var ok bool
	if phase == "owner" || phase == "fencing" {
		if e := progress(15, fmt.Sprintf("checking %s %s for destination %s (transaction %s)", a.p.Kind, a.p.Name, dest, g.Transaction)); e != nil {
			return e
		}
		if phase == "owner" {
			if e := a.run("source-check", g, nil); e != nil {
				return e
			}
		}
		if expected.batch != nil {
			if err := s.confirmEvacuation(ctx, a.p, o, expected.batch); err != nil {
				return err
			}
		} else if e := s.rpc(ctx, dest, "preflight", o, &ok); e != nil {
			return e
		} else if !ok {
			return errors.New("destination did not approve placement")
		}
	}
	// A backup can finish while the destination is being checked.
	// Compare the approved list before locking, then check active
	// operations under exclusion. Never delay an interrupted handover
	// waiting for an advisory list.
	if phase == "owner" && a.p.Kind == "lxc" && (expected.review != nil || expected.batch != nil) {
		backups := s.Write.LXCBackups(ctx, a.p.Name)
		if expected.review != nil && backups != expected.review.backups || expected.batch != nil && backups != expected.batch.backups {
			return errBackupsChanged
		}
	}
	s.runtimeMu.Lock()
	if phase == "owner" {
		// Check again right before the fence: a MOS backup or snapshot may
		// have started while the destination was asked. Refused here, the
		// container keeps running; refused inside quarantine, after the
		// fence, it would run nowhere (candidate review M-02).
		e = a.run("source-check", g, nil)
		if e == nil && a.p.Kind == "lxc" {
			var state string
			state, e = s.currentLXC(ctx, a.p.Name)
			if e == nil && (state == "stopped") != g.KeepStopped {
				e = errRunStateChanged
			}
		}
	}
	if e == nil {
		e = s.checkSourceNetwork(a.p)
	}
	if e == nil && expected.review != nil && phase == "owner" && a.p.Segment != nil && expected.review.source != s.mappingRevision("lxc", a.p.Guest.Network) {
		e = errMappingChanged
	}
	if e == nil && expected.batch != nil {
		e = s.checkEvacuationSource(ctx, a, o, expected.batch.source)
	}
	if e == nil {
		// Only now: a refusal above must not read as starts being denied.
		e = progress(25, "denying source starts and quarantining workload")
	}
	if e == nil {
		e = s.writeAuthority(ctx, dest)
	}
	if e == nil {
		e = a.checkProtection(g)
	}
	if e == nil {
		e = ledger.Fence(g, a)
	}
	s.runtimeMu.Unlock()
	if e != nil {
		return e
	}
	if e := s.writeAuthority(ctx, dest); e != nil {
		return e
	}
	if e := a.run("export", g, nil); e != nil {
		return e
	}
	f, e := a.archive(g, false)
	if e != nil {
		return e
	}
	defer f.close()
	o.Manifest, e = f.manifest(ctx)
	if e != nil {
		return e
	}
	if g.Digest != "" && g.Digest != o.Manifest.SHA256 {
		return errors.New("immutable source archive changed")
	}
	g.Digest = o.Manifest.SHA256
	o.Grant = g
	if e := progress(50, "transferring and verifying offline data"); e != nil {
		return e
	}
	if e := s.writeAuthority(ctx, dest); e != nil {
		return e
	}
	copying := s.copies.begin(ctx, o)
	defer s.copies.end(copying)
	if e := s.rpc(ctx, dest, "prepare", o, &ok); e != nil {
		return e
	}
	if !ok {
		return errors.New("destination did not confirm preparation")
	}
	s.copies.prepared(copying)
	if e := s.writeAuthority(ctx, dest); e != nil {
		return e
	}
	if e := a.checkProtection(g); e != nil {
		return e
	}
	if _, e := ledger.Relinquish(dest, g); e != nil {
		return e
	}
	return s.finishMove(ctx, o, progress)
}

// Persist a complete intent before fencing. A crash may leave a temporary
// file, but the visible intent is either absent or complete. Link refuses to
// replace a task that was already bound to a different ownership epoch.
func recordMoveIntent(dir, txn string, g migration.Grant) error {
	intent := filepath.Join(dir, txn+".intent")
	verify := func() error {
		raw, err := os.ReadFile(intent)
		if err != nil {
			return err
		}
		var saved migration.Grant
		if json.Unmarshal(raw, &saved) != nil || stageKey(saved) != stageKey(g) {
			return errors.New("migration intent is incomplete or belongs to another ownership epoch")
		}
		return syncDir(dir)
	}
	if err := verify(); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temp, err := os.CreateTemp(dir, ".intent-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	err = json.NewEncoder(temp).Encode(g)
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Link(temp.Name(), intent); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return verify()
}

// Once the source has relinquished, the destination already holds the verified
// data. Recover using the durable grant even if the source archive is unavailable.
func (s *Service) finishMove(ctx context.Context, o offer, progress func(int, string) error) error {
	var ok bool
	if e := progress(85, "source relinquished; delivering durable grant"); e != nil {
		return e
	}
	if e := s.writeAuthority(ctx, o.Grant.Destination); e != nil {
		return e
	}
	if e := s.rpc(ctx, o.Grant.Destination, "commit", o, &ok); e != nil {
		return e
	}
	if !ok {
		return errors.New("destination activation unconfirmed")
	}
	if err := s.ledger().ConfirmActivation(o.Grant); err != nil {
		return err
	}
	if o.Grant.KeepStopped {
		return progress(95, "Destination confirmed the installed container is stopped. Use Start there when ready.")
	}
	return nil
}
func (s *Service) transfer(actor string, w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(s.pinWrite(r.Context()))
	if s.writeAuthority(r.Context(), "") != nil {
		write(w, nil, errors.New("local write authority locked"))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1/control/")
	if signedOnly[path] {
		path = strings.TrimPrefix(path, "network-")
		path = strings.TrimPrefix(path, "protected-")
	}
	if r.Method == "POST" && path == "verify-activation" {
		var grant migration.Grant
		if err := decode(http.MaxBytesReader(w, r.Body, 4096), &grant); err != nil {
			write(w, nil, err)
			return
		}
		if vmGrant(grant) || !networkRequest(r, nil, grant.Protected()) {
			write(w, nil, migration.ErrAuthority)
			return
		}
		err := s.verifyActivation(r.Context(), actor, grant)
		write(w, err == nil, err)
		return
	}
	if r.Method == "POST" && path == "placement-proof" {
		s.placementProof(w, r, actor)
		return
	}
	if r.Method == "POST" && path == "return-proof" {
		s.returnProof(actor, w, r)
		return
	}
	if r.Method == "POST" && path == "compose-placement" {
		s.receiveCompose(actor, w, r)
		return
	}
	if r.Method == "POST" && path == "plan-facts" {
		s.receivePlanFacts(actor, w, r)
		return
	}
	if r.Method == "POST" && path == "placement" {
		s.receivePlacement(actor, w, r)
		return
	}
	if r.Method == "GET" && strings.HasPrefix(path, "artifact/") {
		s.serveArchive(actor, w, r, strings.Split(path, "/"))
		return
	}
	if r.Method != "POST" || !slices.Contains([]string{"preflight", "plan-placement", "prepare", "commit"}, path) {
		http.NotFound(w, r)
		return
	}
	var o offer
	if err := decode(http.MaxBytesReader(w, r.Body, 32768), &o); err != nil {
		write(w, nil, err)
		return
	}
	if !networkRequest(r, o.Segment, o.Grant.Protected()) || (o.MappingRevision != "" && o.Segment == nil) {
		write(w, nil, errProfileNetwork)
		return
	}
	g := o.Grant
	if vmGrant(g) || g.Source != actor || g.Destination != s.NodeID() || !id(g.Transaction) || g.Epoch < 2 || o.Guest.ID != g.Workload {
		write(w, nil, migration.ErrAuthority)
		return
	}
	inspect := path == "plan-placement" || path == "preflight"
	a, e := s.openAdapter(r.Context(), g.Workload, actor, inspect)
	if e != nil {
		write(w, nil, e)
		return
	}
	defer a.close()
	if (g.KeepStopped || g.ProtectedLXC) && (a.p.Kind != "lxc" || o.Guest.Kind != "lxc") ||
		g.ProtectedCompose && (a.p.Kind != "compose" || o.Guest.Kind != "compose") {
		write(w, nil, migration.ErrAuthority)
		return
	}
	a.offer = o
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if e = s.writeAuthority(r.Context(), actor); e != nil {
		write(w, nil, e)
		return
	}
	status := s.ledger().Status
	if inspect {
		status = s.ledger().Inspect
	}
	phase, epoch, prior, e := status(g.Workload)
	if e != nil {
		write(w, nil, e)
		return
	}
	if !g.PreservesProtection(prior) {
		write(w, nil, errDestinationProtection)
		return
	}
	if e = a.checkProtection(g); e != nil {
		write(w, nil, e)
		return
	}
	var revision string
	if path == "plan-placement" {
		revision = s.evacuationDestination(r.Context(), a.p, o, phase, epoch)
	}
	localGuest, e := s.resolveOffer(a.p, o)
	if e != nil {
		write(w, nil, e)
		return
	}
	if path != "commit" && !(path == "prepare" && phase == "prepared" && prior == g) {
		var target migration.Target
		e = a.run("target-check", g, &target)
		if e == nil && a.p.Kind == "compose" {
			var layout string
			e = a.run("layout", g, &layout)
			if e == nil && (layout == "" || layout != o.Layout) {
				e = fmt.Errorf("the destination refuses the move of Compose project %s: its images or its volume and bind folder mappings there differ from those on the source, or the source sent none", a.p.Name)
			}
		}
		if e == nil {
			// ready() has already checked that this MOS release is supported.
			// A read failure leaves it empty, and Evaluate then refuses.
			local, _ := mos.ReadRelease(s.Config.MOSReleasePath)
			target.ID = s.NodeID()
			target.MOS = local
			if a.p.Kind == "compose" && path != "prepare" {
				// The helper read the published ports from the definition
				// registered here; the sockets are read now (D-091). Not at
				// "prepare": the source is fenced by then, and a refusal
				// there would leave the project stopped for a port that
				// may be free at the start. A port taken that late is left
				// to the start itself, which names it (D-090).
				target.Listening = listeningV4(s.root(s.hooks().proc, "/proc"))
			}
			on, err := s.maintenance()
			target.AcceptingWorkloads = !on && err == nil
			if err := s.reserveOthers(a.p.ID, &target, inspect); err != nil {
				write(w, nil, err)
				return
			}
			result := migration.Evaluate(migration.Request{SourceID: actor, SourceMOS: local, Guest: localGuest, Target: target, Name: a.p.Name, MAC: a.p.Guest.MAC})
			switch {
			case o.Guest.Kind != a.p.Kind:
				e = errors.New("destination profile has a different workload kind")
			case o.Guest.Expanded > a.p.Guest.Expanded || o.Guest.Archive > a.p.Guest.Archive:
				e = fmt.Errorf("increase destination migration storage limits to at least %d MiB archive and %d MiB expanded", ceilingMiB(o.Guest.Archive), ceilingMiB(o.Guest.Expanded))
			case o.Guest.Memory > a.p.Guest.Memory:
				// The source raised its saved memory figure (D-084); raise it
				// here too, as with the storage limits.
				e = fmt.Errorf("raise the saved memory figure on the destination to at least %d MiB (it saved %d MiB)", ceilingMiB(o.Guest.Memory), ceilingMiB(a.p.Guest.Memory))
			case !result.Eligible:
				e = fmt.Errorf("placement refused: %s", strings.Join(result.Reasons, ", "))
			}
			if phase != "" && ((phase != "relinquished" && !migration.TransferComplete(phase)) || g.Epoch <= epoch) {
				e = migration.Refused("the destination already holds a record of this workload that this move does not fit: by that record it owns the workload already, an earlier move of it is not finished there, or its record is newer. See Manage → Moves on both servers")
			}
			if e == nil && path == "plan-placement" {
				address := a.p.Guest.MAC
				if address == "" {
					address = o.Guest.MAC
				}
				capacity := migration.PlacementCapacity{Name: a.p.Name, MAC: address, Memory: target.Memory, Space: target.Space}
				if revision != s.evacuationDestination(r.Context(), a.p, o, phase, epoch) {
					write(w, nil, errBatchChanged)
					return
				}
				if e = s.writeAuthority(r.Context(), actor); e != nil {
					write(w, nil, e)
					return
				}
				if e = a.checkProtection(g); e != nil {
					write(w, nil, e)
					return
				}
				write(w, evacuationCapacity{PlacementCapacity: capacity, Revision: revision}, nil)
				return
			}
		}
	}
	if e == nil && (path == "prepare" || path == "commit") {
		e = s.writeAuthority(r.Context(), actor)
		if e == nil {
			e = a.checkProtection(g)
		}
	}
	if e == nil {
		switch path {
		case "prepare":
			if g.Digest != o.Manifest.SHA256 || o.Manifest.Length <= 0 || uint64(o.Manifest.Length) > a.p.Guest.Archive {
				e = errors.New("artifact exceeds approved manifest bounds")
			} else {
				e = s.ledger().Prepare(g, a)
			}
		case "commit":
			if e = s.ledger().Accept(actor, g); e == nil {
				e = s.writeAuthority(r.Context(), actor)
			}
			if e == nil {
				e = a.run("activate", g, nil)
			}
		}
		if e == nil {
			e = a.checkProtection(g)
		}
		if e == nil && (path == "prepare" || path == "commit") {
			// The move record says prepared (or owner) and the receipt is
			// on disk: the received archives are not needed any more.
			s.dropReceived(a)
		}
	}
	write(w, e == nil, e)
}

// dropReceived deletes each received archive (<key>.incoming) in this
// server's transfer folder whose preparation receipt (<key>.prepared) is
// there too (OL-073, D-085). After the receipt nothing reads the archive:
// runtime.py's prepare returns at the receipt, activate reads the receipt
// and the unpacked data, and the move record skips preparation once it says
// prepared. A preparation that has to run again after a crash downloads the
// archive from the source again (Prepare, artifact.Receive). The caller
// holds runtimeMu, so no archive is being received meanwhile. Only regular
// private files with a single link are deleted. Treat an unsafe receipt
// as missing. A failure is logged and changes nothing else.
func (s *Service) dropReceived(a runtimeAdapter) {
	logf := func(msg string, args ...any) {
		if s.Log != nil {
			s.Log.Warn(msg, args...)
		}
	}
	if !a.dir.Mounted() || s.checkStorage(a.ctx, a.p) != nil {
		return
	}
	stage, err := os.Open(a.dir.Path())
	if err != nil {
		logf("received archives not checked", "error", err.Error())
		return
	}
	defer stage.Close()
	if !mos.MatchesMount(s.Config.MountInfoPath, s.storagePath(a.p.Storage), stage) {
		return
	}
	names, err := stage.Readdirnames(-1)
	if err != nil {
		logf("received archives not checked", "error", err.Error())
		return
	}
	fd := int(stage.Fd())
	regular := func(name string) bool {
		st, err := privatefile.Inspect(stage, name, false)
		return err == nil && st != nil
	}
	unlink := s.unlinkReceived
	if unlink == nil {
		unlink = func(dir int, name string) error { return unix.Unlinkat(dir, name, 0) }
	}
	removed := false
	for _, name := range names {
		key, ok := strings.CutSuffix(name, ".incoming")
		if !ok || !stageKeyPattern.MatchString(key) || !regular(name) || !regular(key+".prepared") {
			continue
		}
		if err := unlink(fd, name); err != nil {
			logf("received archive kept", "file", name, "error", err.Error())
			continue
		}
		removed = true
	}
	if removed {
		if err := stage.Sync(); err != nil {
			logf("transfer folder not synced after removing received archives", "error", err.Error())
		}
	}
}

// stageKeyPattern is what stageKey returns.
var stageKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Service) serveArchive(actor string, w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) != 3 || !id(parts[1]) || !id(parts[2]) {
		http.NotFound(w, r)
		return
	}
	phase, _, g, e := s.ledger().Status(parts[1])
	if e != nil || (phase != "fenced" && phase != "relinquished") || g.Transaction != parts[2] || g.Destination != actor {
		http.NotFound(w, r)
		return
	}
	a, e := s.adapter(r.Context(), g.Workload, actor)
	if e != nil {
		write(w, nil, e)
		return
	}
	defer a.dir.Close()
	f, e := a.archive(g, false)
	if e != nil {
		http.NotFound(w, r)
		return
	}
	defer f.close()
	m, e := f.manifest(r.Context())
	if e != nil || (g.Digest != "" && g.Digest != m.SHA256) {
		http.Error(w, "archive unavailable", 503)
		return
	}
	if e := s.writeAuthority(r.Context(), actor); e != nil {
		write(w, nil, e)
		return
	}
	w.Header().Set("ETag", strconv.Quote(m.SHA256))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	section := artifact.Section(r.Context(), f.data, m.Length)
	reader := struct {
		io.Reader
		io.Seeker
	}{a.checkedArchive(section, f, g, false), section}
	if observed := s.copies.observe(w, r, g, m); observed != nil {
		defer observed.finish()
		w = observed
	}
	http.ServeContent(w, r, "workload.tar", time.Time{}, reader)
}

// A prepared guest may not appear in native inventory yet. Reserve its name,
// memory and pinned MAC until its ownership transaction has been resolved.
func (s *Service) reserveOthers(current string, t *migration.Target, inspect bool) error {
	ps, e := s.profiles()
	if e != nil {
		return e
	}
	for _, p := range ps {
		if p.ID == current {
			continue
		}
		var phase string
		var g migration.Grant
		if inspect {
			// The transfer itself rechecks under the normal execution lock.
			phase, _, g, e = s.ledger().Inspect(p.ID)
		} else {
			phase, _, g, e = s.ledger().Status(p.ID)
		}
		if e != nil {
			return e
		}
		if phase == "prepared" || phase == "owner" && g.Destination == s.NodeID() {
			t.Names = append(t.Names, p.Name)
			if p.Kind == "lxc" {
				t.MACs = append(t.MACs, p.Guest.MAC)
			}
			if phase == "prepared" {
				t.Memory -= min(t.Memory, p.Guest.Memory)
			}
		}
	}
	return nil
}

func (s *Service) validateProfiles(ps []Profile) error {
	ids := map[string]bool{}
	names := map[string]bool{}
	for _, p := range ps {
		if !id(p.ID) || !inventory.ValidAction(p.Kind, p.Name, "start") || p.Kind == "docker" ||
			p.ProtectedLXC && p.Kind != "lxc" || p.ProtectedCompose && p.Kind != "compose" || ids[p.ID] || names[p.Kind+"/"+p.Name] {
			return fmt.Errorf("the move profile for %.80q is not valid (its ID, kind or name) or repeats the ID or name of another one, so the list of move profiles is not used or changed", p.Kind+"/"+p.Name)
		}
		ids[p.ID] = true
		names[p.Kind+"/"+p.Name] = true
	}
	return s.checkPaths(ps)
}

func (s *Service) preview(ctx context.Context, q Command, txn string, reserved *migration.Reservations) (string, error) {
	return s.previewPlacement(ctx, q, txn, reserved, nil)
}

func (s *Service) previewPlacement(ctx context.Context, q Command, txn string, reserved *migration.Reservations, batch *evacuationCheck) (string, error) {
	a, e := s.openAdapter(ctx, q.Workload, q.Destination, true)
	if e != nil {
		return "", e
	}
	defer a.close()
	if batch != nil && (reserved == nil || batch.profile != "" && batch.profile != approvalProof(a.p)) {
		return "", errBatchChanged
	}
	phase, epoch, prior, e := s.ledger().Inspect(q.Workload)
	if e != nil {
		return "", e
	}
	if phase != "owner" {
		return "", migration.Refused("this server is not the owner of " + a.p.Kind + "/" + a.p.Name + " by MOS NodeControl's record: it was moved to another server, a move of it is not finished, or this server has no record of it. See Manage → Moves")
	}
	if e := s.checkRule(ctx, a.p.Kind+"/"+a.p.Name, q.Destination); e != nil {
		return "", e
	}
	g := migration.Grant{Workload: q.Workload, Transaction: txn, Source: s.NodeID(), Destination: q.Destination, Epoch: epoch + 1}
	if e := s.chooseRunState(ctx, a.p, &g, ""); e != nil {
		return "", e
	}
	if !g.PreservesProtection(prior) {
		return "", errSourceProtection
	}
	guest := a.p.Guest
	guest.ID = q.Workload
	guest.Kind = a.p.Kind
	guest.Name = a.p.Name
	if e = s.checkSourceNetwork(a.p); e != nil {
		return "", e
	}
	o := offer{Grant: g, Guest: guest, Segment: a.p.Segment}
	if e := a.run("source-check", g, nil); e != nil {
		return "", e
	}
	if a.p.Kind == "compose" {
		if e := a.run("layout", g, &o.Layout); e != nil {
			return "", e
		}
	}
	if reserved != nil {
		var checked evacuationCheck
		if batch != nil {
			checked.grant = g
			checked.profile = approvalProof(a.p)
			checked.source, e = s.evacuationSource(ctx, a.p, o)
			if e != nil {
				return "", e
			}
		}
		var available evacuationCapacity
		if err := s.rpc(ctx, q.Destination, "plan-placement", o, &available); err != nil {
			return "", err
		}
		if batch != nil {
			checked.destination, e = available.placement()
			if e != nil {
				return "", e
			}
			if err := s.checkEvacuationSource(ctx, a, o, checked.source); err != nil {
				return "", err
			}
			if a.p.Kind == "lxc" {
				state, err := s.currentLXC(ctx, a.p.Name)
				if err != nil || (state == "stopped") != g.KeepStopped {
					return "", errRunStateChanged
				}
			}
		}
		if err := reserved.Reserve(guest, available.PlacementCapacity); err != nil {
			return "", err
		}
		result := fmt.Sprintf("%s planned as %s on the destination", guest.Name, available.Name)
		if g.KeepStopped {
			result += " (stays stopped)"
		}
		if a.p.Kind == "lxc" {
			checked.backups = s.Write.LXCBackups(ctx, a.p.Name)
			result += ". " + backupAdvice(checked.backups)
		}
		if batch != nil {
			*batch = checked
		}
		return result, nil
	}
	var ok bool
	if e := s.rpc(ctx, q.Destination, "preflight", o, &ok); e != nil {
		return "", e
	}
	if !ok {
		return "", errors.New("destination did not approve placement")
	}
	message := fmt.Sprintf("%s can move to %s with %d MiB memory and up to %d MiB archive plus %d MiB expanded storage", a.p.Name, q.Destination, guest.Memory>>20, guest.Archive>>20, guest.Expanded>>20)
	if g.KeepStopped {
		message += ". The container will stay stopped on the destination"
	}
	if a.p.Kind == "lxc" {
		message += ". " + backupAdvice(s.Write.LXCBackups(ctx, a.p.Name))
		// MOS's snapshots stay on this server (OL-070, D-086); say so.
		if n, err := snapshotCount(filepath.Dir(a.p.Definition)); err == nil && n > 0 {
			message += fmt.Sprintf(". It has %s; they do not move with it, they are kept with this server's retained data where nothing can start them, and removing the retained data deletes them", snapshotWords(n))
		}
	}
	return message, nil
}

func backupAdvice(list inventory.BackupList) string {
	count, ok := list.Listed()
	wording := "The MOS backup list is unavailable"
	switch {
	case ok && count == 0:
		wording = "MOS returned an empty list, which can also mean unreadable backup storage"
	case ok && count == 1:
		wording = "MOS lists 1 external backup"
	case ok:
		wording = fmt.Sprintf("MOS lists %d external backups", count)
	}
	return wording + ". Check other backup locations too. Restoring a backup from before preparation can start a second copy on this server"
}
