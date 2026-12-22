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
	CPUModel    string `json:"cpu_model,omitempty"`
}

type vmHostQuestion struct {
	CPUModel string `json:"cpu_model,omitempty"`
}

type vmHostReply struct {
	vmcheck.Host
	Fit vmcheck.ModelFit `json:"cpu_fit,omitempty"`
}

type vmList struct {
	Host  vmcheck.Host `json:"host"`
	Known bool         `json:"known"`
	Names []string     `json:"names"`
}

type vmReport struct {
	CPUModel    string                `json:"cpu_model,omitempty"`
	Source      vmcheck.Host          `json:"source"`
	Destination vmcheck.Host          `json:"destination"`
	Node        string                `json:"node"`
	Guest       vmcheck.Guest         `json:"guest"`
	Checks      []vmcheck.Observation `json:"checks"`
}

var errVMInUse = errors.New("a VM check is already running here, try again in a moment")

// vmHost shares only this host's capabilities. Callers need a signed
// request with an inventory grant. A CPU model is optional. No guest
// identifier, native XML, URI, filename or flags are accepted.
func (s *Service) vmHost(actor string, w http.ResponseWriter, r *http.Request) {
	var q *vmHostQuestion
	if r.Method != http.MethodPost || decode(http.MaxBytesReader(w, r.Body, 128), &q) != nil || q == nil ||
		(q.CPUModel != "" && !vmcheck.CPUModel(q.CPUModel)) {
		http.Error(w, "invalid VM capability request", http.StatusBadRequest)
		return
	}
	if !s.vmGate.TryLock() {
		write(w, nil, errVMInUse)
		return
	}
	defer s.vmGate.Unlock()
	h := s.vmCapabilities(r.Context(), q.CPUModel)
	if err := s.checkAccess(r.Context(), actor, "vm-host"); err != nil {
		write(w, nil, err)
		return
	}
	write(w, h, nil)
}

func (s *Service) vmCapabilities(ctx context.Context, model string) vmHostReply {
	h := vmHostReply{Host: s.vm.Host(ctx)}
	if model != "" {
		h.Fit = vmcheck.Unknown
		if h.Probed && h.KVM {
			h.Fit = s.vm.CheckModel(ctx, model)
		}
	}
	return h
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
	if req.Action == "vm-storage" {
		if req.VM != nil {
			write(w, nil, errVMFolder)
			return
		}
		result, err := s.vmStorage(ctx, req.VMStorage)
		write(w, result, err)
		return
	}
	if req.VMStorage != nil {
		write(w, nil, errVMFolder)
		return
	}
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
	model := req.VM.CPUModel
	if model != "" && !vmcheck.CPUModel(model) {
		write(w, nil, errors.New("enter a named CPU model or leave the optional field empty"))
		return
	}
	guest, err := s.vm.Guest(ctx, req.VM.Name)
	if err != nil {
		write(w, nil, vmcheck.ErrGuest)
		return
	}
	source := s.vmCapabilities(ctx, model)
	var target vmHostReply
	if err = s.rpc(ctx, req.VM.Destination, "vm-host", vmHostQuestion{model}, &target); err != nil || !target.Valid() ||
		(model == "" && target.Fit != "") || (model != "" && !target.Fit.Valid()) ||
		(target.Fit != "" && target.Fit != vmcheck.Unknown && (!target.Probed || !target.KVM)) {
		// A destination error is not trusted text and may include native paths.
		write(w, nil, errors.New("could not verify the destination. Check its connection, version and inventory permission for this link"))
		return
	}
	var findings []vmcheck.Observation
	if model != "" {
		findings = vmcheck.ModelChecks(source.Fit, target.Fit)
	}
	findings = append(findings, vmcheck.Compare(guest, source.Host, target.Host)...)
	write(w, vmReport{Source: source.Host, Destination: target.Host, CPUModel: model, Node: req.VM.Destination, Guest: guest, Checks: findings}, nil)
}
