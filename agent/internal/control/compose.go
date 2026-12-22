package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
	"github.com/google/uuid"
)

type composePlacement struct {
	ProtectedCompose          bool   `json:"protected_compose,omitempty"`
	MappingRevision           string `json:"mapping_revision,omitempty"`
	ID                        string
	Name                      string
	Memory, Archive, Expanded uint64
	Spec                      json.RawMessage
}
type composeFiles struct {
	Spec                             json.RawMessage
	YAML, Data, Definition, Template string
}

func composeID(node, name string) string {
	return uuid.NewSHA1(uuid.MustParse(node), []byte("compose/"+name)).String()
}
func (s *Service) composeFiles(ctx context.Context, p composePlacement, side, data, digest string, discover bool) (composeFiles, error) {
	var files composeFiles
	appdir, e := s.Federation.Inventory.AppData(ctx)
	if e != nil {
		return files, e
	}
	input, e := json.Marshal(map[string]any{"side": side, "discover": discover, "name": p.Name, "id": p.ID, "pool": s.Config.PoolMountPath(), "state": s.Config.StateDir, "appdata": appdir, "data": data, "spec": p.Spec, "digest": digest})
	if e != nil {
		return files, e
	}
	if e := HelperPython(); e != nil {
		return files, e
	}
	cmd := exec.CommandContext(ctx, Python, "-I", "/usr/lib/mos-nodecontrol/compose_plan.py")
	cmd.Stdin = bytes.NewReader(input)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var log bytes.Buffer
	cmd.Stderr = &log
	raw, e := cmd.Output()
	if e != nil {
		return files, fmt.Errorf("Compose mapping: %s", log.String())
	}
	e = json.Unmarshal(raw, &files)
	return files, e
}
func (s *Service) configureStack(ctx context.Context, p composePlacement, peer string, f composeFiles, source bool, original string) error {
	// Serialize native registration, role changes and incoming placement on this node.
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := s.writeAuthority(ctx, peer); err != nil {
		return err
	}
	if err := s.checkComposePlacement(ctx, p, source); err != nil {
		return err
	}
	if !source {
		if on, err := s.maintenance(); err != nil || on {
			return errors.New("destination unavailable or in maintenance")
		}
	}
	if e := s.ensureLedgerDir(); e != nil {
		return e
	}
	phase, _, grant, e := s.ledger().Status(p.ID)
	if e != nil {
		return e
	}
	former := !source && s.formerOwner(p, phase, grant)
	if phase != "" && !(source && phase == "owner") && !former {
		return migration.ErrAuthority
	}
	var route string
	if !source {
		route, e = s.incomingRoute(ctx, p.ID, p.Name, "compose", peer)
		if e != nil {
			return e
		}
	}
	anchor, e := mos.OpenPoolDir(s.Config.MountInfoPath, s.Config.PoolMountPath(), "transfers")
	if e != nil {
		return e
	}
	defer anchor.Close()
	exists, e := s.Federation.Inventory.TemplateExists(ctx, p.Name)
	if e != nil {
		return e
	}
	if source && !exists {
		return errors.New("source project disappeared")
	}
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(f.YAML)))
	var digest string
	var running bool
	if exists {
		digest, running, e = s.Federation.Inventory.StackDigest(ctx, p.Name)
		if e != nil {
			return e
		}
	}
	if source && digest != original && digest != want {
		return errors.New("MOS project changed during preparation")
	}
	if source && !running && digest != want {
		return errors.New("start the source stack in MOS before preparation")
	}
	if !source && exists && (digest != want || running) {
		return errors.New("destination already has an unrelated or running project")
	}
	if former && !exists {
		return errors.New("this server moved the project away before, but MOS here no longer has the stopped project it kept; inspect it in MOS")
	}
	if !source && !exists {
		if _, e = os.Lstat(filepath.Dir(f.Definition)); !errors.Is(e, os.ErrNotExist) {
			return errors.New("destination working directory already exists")
		}
	}
	if f.Template != filepath.Join(s.Config.StateDir, "templates", p.ID+".yaml") {
		return privatefile.ErrUnsafe
	}
	templates, e := privatefile.Templates(s.Config.StateDir)
	if e != nil {
		return e
	}
	defer templates.Close()
	transfers, e := privatefile.Pin(anchor.Path(), true)
	if e != nil {
		return e
	}
	defer transfers.Close()
	g := migration.Guest{ID: p.ID, Name: p.Name, Kind: "compose", Architecture: runtime.GOARCH, Network: "lo", VolumeMappingsVerified: true, Memory: p.Memory << 20, Archive: p.Archive << 20, Expanded: p.Expanded << 20, RequiredCPU: []string{}, Features: []string{}}
	profile := Profile{ID: p.ID, Name: p.Name, Kind: "compose", Peers: []string{peer}, Definition: f.Definition, Data: f.Data, Template: f.Template, Guest: g, ProtectedCompose: p.ProtectedCompose}
	if e = s.writeAuthority(ctx, peer); e != nil {
		return e
	}
	if e = s.addPlacement(profile, source, route); e != nil {
		return e
	}
	if e = s.checkComposeMount(ctx, p, source); e != nil {
		return e
	}
	if e = privatefile.Retain(templates, p.ID+".yaml", []byte(f.YAML)); e != nil {
		return e
	}
	permit := filepath.Join(anchor.Path(), p.ID+".permit")
	if source {
		if e = os.MkdirAll(f.Data, 0700); e != nil {
			return e
		}
		if e = privatefile.Retain(transfers, p.ID+".permit", []byte(p.ID)); e != nil {
			return e
		}
	} else {
		if _, e = os.Lstat(permit); !errors.Is(e, os.ErrNotExist) {
			return errors.New("destination start permission exists")
		}
		if e = os.MkdirAll(filepath.Dir(f.Data), 0700); e != nil {
			return e
		}
	}
	if exists && digest == want {
		if source && !running {
			return errors.New("MOS project is protected but stopped; check its deployment and retry")
		}
	} else {
		if !anchor.Mounted() {
			return errors.New("storage disconnected")
		}
		if e = s.writeAuthority(ctx, peer); e != nil {
			return e
		}
		if e = s.checkComposeMount(ctx, p, source); e != nil {
			return e
		}
		if e = s.Write.SetStack(ctx, p.Name, f.YAML, !exists); e != nil {
			return e
		}
	}
	after, active, e := s.Federation.Inventory.StackDigest(ctx, p.Name)
	if e != nil {
		return e
	}
	if after != want || active != source {
		return errors.New("MOS did not confirm the expected protected project state; inspect the MOS stack before retrying")
	}
	if e = s.checkComposeMount(ctx, p, source); e != nil {
		return e
	}
	if !source {
		a, err := s.adapter(ctx, p.ID, peer)
		if err != nil {
			return err
		}
		defer a.dir.Close()
		var target migration.Target
		return a.run("target-check", migration.Grant{Workload: p.ID}, &target)
	}
	if source && phase == "" {
		return s.adopt(ctx, p.ID)
	}
	return nil
}

// formerOwner says whether this server, as a destination, is taking back a
// project it moved away itself (OL-080, D-088). Its own move record must
// name it as the source of a finished move of this exact workload, and its
// own saved profile must have the same workload identity and name. The
// caller then also needs MOS's stopped project here to be byte for byte the
// definition prepared now, which must equal the template this server saved
// (retain), and no permission file. Nothing a peer sends is taken as proof.
func (s *Service) formerOwner(p composePlacement, phase string, grant migration.Grant) bool {
	if !migration.TransferComplete(phase) || grant.Source != s.NodeID() || grant.Workload != p.ID {
		return false
	}
	saved, err := s.savedProfile("compose", p.Name)
	return err == nil && saved != nil && saved.ID == p.ID
}

// savedDataRoot is the bind data folder, relative to the pool, of this
// server's saved profile for a Compose workload: "" when it is the plugin's
// own folder for the workload (nodecontrol-apps/<workload>, which
// compose_plan.py uses when none is given) or not on the pool.
func (s *Service) savedDataRoot(saved Profile) string {
	pool := s.Config.PoolMountPath()
	if saved.Kind != "compose" || saved.Data == filepath.Join(pool, "nodecontrol-apps", saved.ID) {
		return ""
	}
	rel, err := filepath.Rel(pool, saved.Data)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return ""
	}
	return rel
}

// savedComposeRoot is savedDataRoot for the saved profile with this
// identity, or "" when there is none.
func (s *Service) savedComposeRoot(id, name string) string {
	saved, err := s.savedProfile("compose", name)
	if err != nil || saved == nil || saved.ID != id {
		return ""
	}
	return s.savedDataRoot(*saved)
}

func (s *Service) prepareCompose(ctx context.Context, q Command, progress func(int, string) error) error {
	if _, _, e := s.client(q.Destination); e != nil {
		return e
	}
	p := composePlacement{ID: composeID(s.NodeID(), q.Name), Name: q.Name, Memory: q.Memory, Archive: q.Archive, Expanded: q.Expanded}
	uid, e := s.placementID("compose", q.Name, p.ID)
	if e != nil {
		return e
	}
	p.ID = uid
	if !p.valid() {
		return errors.New("invalid Compose budgets")
	}
	p.ProtectedCompose, e = s.transferProtection(ctx, nil)
	if e != nil || q.review != nil && p.ProtectedCompose != q.review.protectedStorage {
		return errSourceProtection
	}
	if e = s.checkComposePlacement(ctx, p, true); e != nil {
		return e
	}
	// A project prepared here before keeps its saved data folder: after a
	// move it is the plugin's own folder for the workload, not the one the
	// operator first named (OL-080).
	if q.DataRoot == "" {
		q.DataRoot = s.savedComposeRoot(p.ID, q.Name)
	}
	original, running, e := s.Federation.Inventory.StackDigest(ctx, q.Name)
	if e != nil {
		return e
	}
	if !running {
		return errors.New("the source project must be running")
	}
	if q.review != nil {
		if p.ID != q.review.workload || original != q.review.definition || q.review.source != s.mappingRevision("compose", "") {
			return errMappingChanged
		}
		p.MappingRevision = q.review.destination
	}
	f, e := s.composeFiles(ctx, p, "source", q.DataRoot, original, false)
	if e != nil {
		return e
	}
	p.Spec = f.Spec
	if e = s.checkComposeVolumes(ctx, p); e != nil {
		return e
	}
	if q.review != nil && q.review.composeSpec != definitionHash(p.Spec) {
		return errMappingChanged
	}
	if s.ledger().MayStart(p.ID) {
		// Extend only a locally owned profile before the destination calls back
		// to verify its origin. The registered runtime settings stay immutable.
		existing, e := s.profile(p.ID, "")
		if e != nil {
			return e
		}
		existing.Peers = []string{q.Destination}
		existing.ProtectedCompose = p.ProtectedCompose
		s.runtimeMu.Lock()
		if e = s.writeAuthority(ctx, q.Destination); e == nil {
			e = s.addPlacement(existing, true, "")
		}
		s.runtimeMu.Unlock()
		if e != nil {
			return e
		}
	}
	if e = progress(25, "Validated source settings and data. Staging the gated MOS project on the destination."); e != nil {
		return e
	}
	if e = s.checkComposeMount(ctx, p, true); e != nil {
		return e
	}
	var ok bool
	if e = s.rpc(ctx, q.Destination, "compose-placement", p, &ok); e != nil {
		return e
	}
	if !ok {
		return errors.New("destination did not confirm its gated MOS project")
	}
	if e = progress(65, "Destination is stopped. Applying the ownership mount and checking the source project."); e != nil {
		return e
	}
	return s.configureStack(ctx, p, q.Destination, f, true, original)
}
func (p composePlacement) valid() bool {
	return id(p.ID) && inventory.ValidAction("compose", p.Name, "start") && p.Memory > 0 && p.Memory <= 1<<30 && p.Archive > 0 && p.Archive <= 1<<30 && p.Expanded > 0 && p.Expanded <= 1<<30
}
func (s *Service) receiveCompose(actor string, w http.ResponseWriter, r *http.Request) {
	var p composePlacement
	if e := decode(http.MaxBytesReader(w, r.Body, 131072), &p); e != nil || !networkRequest(r, nil, p.ProtectedCompose) || !p.valid() {
		write(w, nil, errors.New("invalid Compose placement"))
		return
	}
	if e := s.verifyOrigin(r.Context(), actor, p.ID, p.Name, "compose", composeID(actor, p.Name)); e != nil {
		write(w, nil, e)
		return
	}
	if e := s.checkComposePlacement(r.Context(), p, false); e != nil {
		write(w, nil, e)
		return
	}
	on, e := s.maintenance()
	if e != nil || on {
		write(w, nil, errors.New("destination unavailable or in maintenance"))
		return
	}
	// Taking back a project this server moved away: its data returns to the
	// folder saved here (formerOwner in configureStack decides).
	f, e := s.composeFiles(r.Context(), p, "destination", s.savedComposeRoot(p.ID, p.Name), "", false)
	if e == nil {
		if p.MappingRevision != "" && p.MappingRevision != s.mappingRevision("compose", "") {
			write(w, nil, errMappingChanged)
			return
		}
		e = s.configureStack(r.Context(), p, actor, f, false, "")
	}
	write(w, e == nil, e)
}
