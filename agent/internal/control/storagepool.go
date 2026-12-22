package control

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

const (
	storageFile   = "lxc-storage.json"
	chooseStorage = "lxc-pool-approve"
)

var (
	errStorageApproval = errors.New("cannot verify the saved LXC storage choice on this server")
	errStorageChanged  = errors.New("the LXC storage pool or native folder changed. Check storage on this server before any move")
	errStorageNeeded   = errors.New("the native LXC folder must be on the selected writable ext4 pool. Check LXC storage under Manage → This server")
	errStorageInUse    = errors.New("saved LXC profiles use a different storage location. Keep their current pool available")
)

// A pin never crosses a link. The OS directory alias, device number and
// filesystem UUID stay local and are never returned in a diagnostic.
type storagePin struct {
	Name     string `json:"name"`
	Identity string `json:"identity"`
}
type storageSelection struct {
	Version  int        `json:"version"`
	Revision string     `json:"revision"`
	Pin      storagePin `json:"pin"`
}

func sameStorage(a, b *storagePin) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (p storagePin) valid() bool {
	v, err := hex.DecodeString(p.Identity)
	return len(p.Name) <= 255 && poolName.MatchString(p.Name) && err == nil && len(v) == 32
}

type poolApproval struct {
	Name    string `json:"name"`
	Review  string `json:"review_id"`
	Confirm bool   `json:"confirm"`
}
type poolView struct {
	Current   string          `json:"current"`
	Plugin    string          `json:"plugin"`
	Candidate string          `json:"candidate,omitempty"`
	Available uint64          `json:"available_bytes"`
	Verified  bool            `json:"verified"`
	Legacy    bool            `json:"existing_policy,omitempty"`
	Profiles  int             `json:"profiles"`
	Blocked   string          `json:"blocked,omitempty"`
	Review    *approvalReview `json:"review,omitempty"`
}

func (s *Service) storageSelection() (*storageSelection, error) {
	var b storageSelection
	err := s.readApproval(storageFile, &b)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || b.Version != 1 || !id(b.Revision) || !b.Pin.valid() {
		return nil, errStorageApproval
	}
	return &b, nil
}

func (s *Service) storagePath(pin *storagePin) string {
	if pin == nil {
		return s.Config.PoolMountPath()
	}
	if !pin.valid() {
		return ""
	}
	return filepath.Join(s.Config.PoolsRoot, pin.Name)
}

func (s *Service) localPin(kind string) (*storagePin, error) {
	sel, err := s.localStorage(kind)
	if err != nil || sel == nil {
		return nil, err
	}
	return &sel.Pin, nil
}

func (s *Service) localStorage(kind string) (*storageSelection, error) {
	if kind != "lxc" {
		return nil, nil
	}
	sel, err := s.storageSelection()
	if err != nil {
		return nil, err
	}
	if sel == nil {
		// Losing the selection must never redirect the next workload to
		// plugin storage while other profiles still refer to an approval.
		ps, err := s.profiles()
		if err != nil {
			return nil, errStorageApproval
		}
		for _, p := range ps {
			if p.Storage != nil {
				return nil, errStorageChanged
			}
		}
		return nil, nil
	}
	return sel, nil
}

func (s *Service) nativeLXCBase(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	base, err := s.nativeRead(ctx, "lxc-config", "lxc.lxcpath")
	if err != nil || !filepath.IsAbs(base) {
		return "", errors.New("the native LXC folder could not be read")
	}
	return base, nil
}

func (s *Service) pinDirectory(name string, loc mos.DirectoryPlacement) (*storagePin, error) {
	lookup := mos.MountedUUID
	if alternate := s.hooks().volumeID; alternate != nil {
		lookup = alternate
	}
	volume := lookup(loc.Device)
	if !id(volume) {
		return nil, errors.New("the native pool has no unique, verified filesystem UUID. Check the mounted device in MOS")
	}
	pin := storagePin{Name: name, Identity: approvalProof(s.NodeID(), volume, loc.Relative, loc.Inode)}
	if !pin.valid() {
		return nil, errStorageApproval
	}
	return &pin, nil
}

func (s *Service) checkDirectory(base string, pin *storagePin, profile *Profile) error {
	loc, err := mos.InspectDirectory(s.Config.MountInfoPath, s.storagePath(pin), base)
	if err != nil {
		return errStorageNeeded
	}
	if pin != nil {
		now, err := s.pinDirectory(pin.Name, loc)
		if err != nil || *pin != *now {
			return errStorageChanged
		}
		if profile != nil {
			dir := filepath.Join(s.storagePath(pin), loc.Relative, profile.Name)
			if profile.Definition != filepath.Join(dir, "config") || profile.Data != filepath.Join(dir, "rootfs") {
				return errStorageChanged
			}
		}
	}
	return nil
}

func (s *Service) checkStorage(ctx context.Context, p Profile) error {
	if p.Kind != "lxc" {
		return nil
	}
	pin, err := s.localPin(p.Kind)
	if err != nil {
		return err
	}
	if pin == nil && p.Storage == nil {
		return nil
	}
	if pin == nil || p.Storage == nil || *pin != *p.Storage {
		return errStorageChanged
	}
	base, err := s.nativeLXCBase(ctx)
	if err != nil {
		return err
	}
	return s.checkDirectory(base, pin, &p)
}

// The administrator may choose only the pool that already backs LXC.
// No peer path, arbitrary pool, device name or new mount is accepted.
func (s *Service) inspectStorage(ctx context.Context) (poolView, *storagePin, string) {
	view := poolView{Plugin: s.Config.LogPool, Current: s.Config.LogPool}
	refuse := func(err error) (poolView, *storagePin, string) { view.Blocked = err.Error(); return view, nil, "" }
	selection, err := s.storageSelection()
	if err != nil {
		return refuse(err)
	}
	if selection != nil {
		view.Current = selection.Pin.Name
	}
	base, err := s.nativeLXCBase(ctx)
	if err != nil {
		return refuse(err)
	}
	names, err := s.setupPools()
	if err != nil || len(names) > 128 {
		return refuse(errStorageNeeded)
	}
	var loc mos.DirectoryPlacement
	for _, name := range names {
		path := filepath.Join(s.Config.PoolsRoot, name)
		found, err := mos.InspectDirectory(s.Config.MountInfoPath, path, base)
		if err != nil {
			continue
		}
		if view.Candidate != "" {
			return refuse(errors.New("more than one pool reaches the native LXC folder. Resolve the duplicate mount in MOS"))
		}
		view.Candidate, loc = name, found
	}
	if view.Candidate == "" {
		return refuse(errStorageNeeded)
	}
	space, err := mos.Space(filepath.Join(s.Config.PoolsRoot, view.Candidate))
	if err != nil {
		return refuse(errors.New("the available space on the LXC pool could not be read"))
	}
	view.Available = space.Available
	ps, err := s.profiles()
	if err != nil {
		return refuse(errors.New("saved move profiles cannot be verified"))
	}
	pin, err := s.pinDirectory(view.Candidate, loc)
	if err != nil {
		return refuse(err)
	}
	var using []string
	legacy := false
	for _, p := range ps {
		if p.Kind != "lxc" {
			continue
		}
		view.Profiles++
		if p.Storage == nil {
			legacy = true
			if view.Candidate != view.Plugin || selection != nil {
				return refuse(errStorageInUse)
			}
		} else if *p.Storage != *pin {
			return refuse(errStorageInUse)
		}
		using = append(using, p.ID)
	}
	if legacy {
		// Existing same-pool profiles keep their original storage policy.
		for _, p := range ps {
			if p.Storage != nil {
				return refuse(errStorageChanged)
			}
		}
		view.Legacy = true
		return view, nil, ""
	}
	if selection != nil && selection.Pin == *pin {
		view.Verified = true
		return view, nil, ""
	}
	proof := approvalProof(s.NodeID(), view.Plugin, selection, pin, loc.Mount, using)
	return view, pin, proof
}

func (s *Service) poolDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := mos.CheckPrivateFolder(s.Config.StatePoolRoot()); err != nil {
		write(w, nil, errStorageApproval)
		return
	}
	view, pin, proof := s.inspectStorage(r.Context())
	if !s.reviewCurrent(w, r, actor, req) {
		return
	}
	now := time.Now()
	if req.Action == "lxc-pool-check" {
		var err error
		if proof != "" {
			view.Review, err = s.approvals.issue(actor, req.Token, chooseStorage, proof, now)
		}
		write(w, view, err)
		return
	}
	c := req.Storage
	if c == nil || !c.Confirm {
		write(w, nil, errors.New("confirm the reviewed LXC pool first"))
		return
	}
	if err := s.approvals.take(actor, req.Token, chooseStorage, c.Review, proof, now); err != nil || pin == nil || c.Name != view.Candidate {
		write(w, nil, errApprovalStale)
		return
	}
	selection := storageSelection{1, uuid.NewString(), *pin}
	if err := writeJSON(s.Config.StateDir, storageFile, selection); err != nil || syncDir(s.Config.StateDir) != nil {
		write(w, nil, errors.New("the storage choice could not be confirmed. Check LXC storage again"))
		return
	}
	s.audit(audit.StorageMapping, audit.Administrator, "", "approved")
	write(w, true, nil)
}
