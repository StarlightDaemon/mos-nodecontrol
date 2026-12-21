package control

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmcheck"
)

type vmRequest struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
}

type vmList struct {
	Host  vmcheck.Host `json:"host"`
	Known bool         `json:"known"`
	Names []string     `json:"names"`
}

type vmReport struct {
	Source      vmcheck.Host          `json:"source"`
	Destination vmcheck.Host          `json:"destination"`
	Node        string                `json:"node"`
	Guest       vmcheck.Guest         `json:"guest"`
	Checks      []vmcheck.Observation `json:"checks"`
}

var errVMInUse = errors.New("a VM check is already running here, try again in a moment")

// vmHost shares only this host's capabilities. Callers need a signed
// request with an inventory grant, and cannot supply a name, URI or flags.
func (s *Service) vmHost(actor string, w http.ResponseWriter, r *http.Request) {
	var q *struct{}
	if r.Method != http.MethodPost || decode(http.MaxBytesReader(w, r.Body, 32), &q) != nil || q == nil {
		http.Error(w, "invalid VM capability request", http.StatusBadRequest)
		return
	}
	if !s.vmGate.TryLock() {
		write(w, nil, errVMInUse)
		return
	}
	defer s.vmGate.Unlock()
	h := s.vm.Host(r.Context())
	if err := s.checkAccess(r.Context(), actor, "vm-host"); err != nil {
		write(w, nil, err)
		return
	}
	write(w, h, nil)
}

// A VM check is an explicit, short-lived desktop read. No VM action,
// task, inventory polling or persistent guest metadata is introduced.
func (s *Service) vmDesktop(w http.ResponseWriter, r *http.Request, req desktopRequest) {
	if !s.vmGate.TryLock() {
		write(w, nil, errVMInUse)
		return
	}
	defer s.vmGate.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
	defer cancel()
	if req.Action == "vm-list" {
		h := s.vm.Host(ctx)
		names, err := s.vm.Names(ctx)
		write(w, vmList{Host: h, Known: err == nil, Names: names}, nil)
		return
	}
	if req.VM == nil || !id(req.VM.Destination) || req.VM.Destination == s.NodeID() || req.VM.Name == "" {
		write(w, nil, errors.New("select a local VM and a different linked destination"))
		return
	}
	guest, err := s.vm.Guest(ctx, req.VM.Name)
	if err != nil {
		write(w, nil, vmcheck.ErrGuest)
		return
	}
	source := s.vm.Host(ctx)
	var target vmcheck.Host
	if err = s.rpc(ctx, req.VM.Destination, "vm-host", struct{}{}, &target); err != nil || !target.Valid() {
		// A destination error is not trusted text and may include native paths.
		write(w, nil, errors.New("could not verify the destination. Check its connection, version and inventory permission for this link"))
		return
	}
	write(w, vmReport{Source: source, Destination: target, Node: req.VM.Destination, Guest: guest, Checks: vmcheck.Compare(guest, source, target)}, nil)
}
