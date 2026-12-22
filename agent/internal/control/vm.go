package control

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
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
	Fit       vmcheck.ModelFit  `json:"cpu_fit,omitempty"`
	Available vmcheck.Available `json:"available"`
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

// Validate the entire signed answer including the optional snapshot.
// Older agents omit available. Never interpret that as an empty pool.
func decodeVMHost(raw []byte, out any) error {
	dst, ok := out.(*vmHostReply)
	var reply *vmHostReply
	if !ok || dst == nil || !jsoncheck.UniqueKeys(raw) || decode(bytes.NewReader(raw), &reply) != nil ||
		reply == nil || !reply.Valid() || !reply.Available.Valid() {
		return errors.New("invalid VM capability reply")
	}
	*dst = *reply
	return nil
}

// vmHost shares only this host's capabilities. Callers need a signed
// request with an inventory grant. A CPU model is optional. No guest
// identifier, native XML, URI, filename or flags are accepted.
func (s *Service) vmHost(actor string, w http.ResponseWriter, r *http.Request) {
	var q *vmHostQuestion
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128))
	if r.Method != http.MethodPost || err != nil || !jsoncheck.UniqueKeys(raw) || decode(bytes.NewReader(raw), &q) != nil || q == nil ||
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
	h.Available = s.vmAvailable(r.Context())
	if r.Context().Err() != nil {
		write(w, nil, errVMInUse)
		return
	}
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
func (s *Service) vmDesktop(w http.ResponseWriter, r *http.Request, actor string, req desktopRequest) {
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
		if s.reviewCurrent(w, r, actor, req) {
			write(w, result, err)
		}
		return
	}
	if req.VMStorage != nil || req.Action == "vm-list" && req.VM != nil {
		write(w, nil, errVMFolder)
		return
	}
	if req.Action == "vm-list" {
		h := s.vm.Host(ctx)
		names, err := s.vm.Names(ctx)
		if s.reviewCurrent(w, r, actor, req) {
			known := err == nil && ctx.Err() == nil
			if !known {
				names = nil
			}
			write(w, vmList{Host: h, Known: known, Names: names}, nil)
		}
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
	if !s.reviewCurrent(w, r, actor, req) {
		return
	}
	if ctx.Err() != nil {
		write(w, nil, vmcheck.ErrGuest)
		return
	}
	var target vmHostReply
	if err = s.rpc(ctx, req.VM.Destination, "vm-host", vmHostQuestion{model}, &target); err != nil || ctx.Err() != nil ||
		(model == "" && target.Fit != "") || (model != "" && !target.Fit.Valid()) ||
		(target.Fit != "" && target.Fit != vmcheck.Unknown && (!target.Probed || !target.KVM)) {
		// A destination error is not trusted text and may include native paths.
		write(w, nil, errors.New("could not verify the destination. Check its connection, version and inventory permission for this link"))
		return
	}
	if !s.reviewCurrent(w, r, actor, req) {
		return
	}
	if ctx.Err() != nil {
		write(w, nil, vmcheck.ErrGuest)
		return
	}
	var findings []vmcheck.Observation
	if model != "" {
		findings = vmcheck.ModelChecks(source.Fit, target.Fit)
	}
	findings = append(findings, vmcheck.CapacityChecks(guest, target.Available)...)
	findings = append(findings, vmcheck.Compare(guest, source.Host, target.Host)...)
	write(w, vmReport{Source: source.Host, Destination: target.Host, CPUModel: model, Node: req.VM.Destination, Guest: guest, Checks: findings}, nil)
}
