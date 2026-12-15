package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

func (s *Service) evacuate(ctx context.Context, q Command, taskID string, progress func(int, string) error) error {
	execute := q.Operation == "evacuate"
	profiles, err := s.profiles()
	if err != nil {
		return err
	}
	managed := make(map[string]bool)
	for _, p := range profiles {
		managed[p.Kind+"/"+p.Name] = true
	}
	if s.Federation == nil || s.Federation.Inventory == nil {
		return errors.New("complete source inventory required for evacuation")
	}
	snapshot := s.Federation.Inventory.Read(ctx)
	if snapshot.Status != "ok" {
		return errors.New("complete source inventory required for evacuation")
	}
	excluded := 0
	for _, w := range snapshot.Items {
		if w.Compose != "" || managed[w.Kind+"/"+w.Name] {
			continue
		}
		excluded++
		if err := progress(10, w.Kind+" "+w.Name+" skipped (no migration profile)"); err != nil {
			return err
		}
	}
	// A server with a profile that has never taken part in a move has no
	// ownership folder yet: create the empty folder as a move does (lab
	// finding F-1). A missing plugin folder still refuses (OL-062).
	if len(profiles) > 0 {
		if err := s.ensureLedgerDir(); err != nil {
			return err
		}
	}
	var owners, interrupted []Profile
	for _, p := range profiles {
		if !slices.Contains(p.Peers, q.Destination) {
			excluded++
			if err := progress(10, p.Name+" skipped (destination has no approved mapping)"); err != nil {
				return err
			}
			continue
		}
		phase, _, g, err := s.ledger().Status(p.ID)
		if err != nil {
			return err
		}
		reason := ""
		switch {
		case phase == "owner":
			owners = append(owners, p)
		case migration.TransferComplete(phase) && g.Destination == q.Destination:
			reason = "previously transferred"
		case g.Source == s.NodeID() && g.Destination == q.Destination:
			interrupted = append(interrupted, p)
		default:
			excluded++
			reason = "skipped (no local ownership for this destination)"
		}
		if reason != "" {
			if err := progress(10, p.Name+" "+reason); err != nil {
				return err
			}
		}
	}
	task, err := uuid.Parse(taskID)
	if err != nil {
		return errors.New("invalid evacuation task identity")
	}
	moveID := func(p Profile) string { return uuid.NewSHA1(task, []byte(p.ID)).String() }
	if len(interrupted) > 0 && !execute {
		for _, p := range interrupted {
			if err := progress(15, p.Name+" has an interrupted transfer to this destination"); err != nil {
				return err
			}
		}
		return errors.New("reconcile outstanding transfers for a complete capacity preview. Evacuation resumes them before planning additional moves")
	}
	maintenance := func() error {
		s.runtimeMu.Lock()
		defer s.runtimeMu.Unlock()
		if err := s.writeAuthority(ctx, q.Destination); err != nil {
			return err
		}
		return s.setMaintenance(true)
	}
	if len(interrupted) > 0 {
		if err := maintenance(); err != nil {
			return err
		}
		for i, p := range interrupted {
			if err := s.move(ctx, p.ID, q.Destination, moveID(p), func(_ int, msg string) error { return progress(20, p.Name+" · "+msg) }); err != nil {
				return fmt.Errorf("recovering %s: %w. %s", p.Name, err, notReached(append(interrupted[i+1:len(interrupted):len(interrupted)], owners...)))
			}
		}
	}
	// Placement rules (D-067): a workload whose rule the destination does
	// not meet stays here, is named, and does not stop the others.
	var left []string
	kept := owners[:0:0]
	for _, p := range owners {
		if err := s.checkRule(ctx, p.Kind+"/"+p.Name, q.Destination); err != nil {
			left = append(left, p.Name+" ("+err.Error()+")")
			if err := progress(25, p.Name+" not moved: "+err.Error()); err != nil {
				return err
			}
			continue
		}
		kept = append(kept, p)
	}
	owners = kept
	notMoved := ""
	if len(left) > 0 {
		word := "workloads"
		if len(left) == 1 {
			word = "workload"
		}
		notMoved = fmt.Sprintf(" Finished with %d %s not moved: %s.", len(left), word, strings.Join(left, "; "))
	}
	var reserved migration.Reservations
	var refused int
	for _, p := range owners {
		check := Command{Workload: p.ID, Destination: q.Destination}
		message, err := s.preview(ctx, check, moveID(p), &reserved)
		if err != nil {
			refused++
			message = p.Name + " blocked: " + err.Error()
		}
		if err := progress(30, message); err != nil {
			return err
		}
	}
	// A preview that was made has done what was asked, whatever it found: it
	// ends as succeeded and says that an evacuation would move nothing. It
	// fails only when it could not be made (OL-084 note 6). An evacuation
	// with a failed check is refused, as before.
	if refused > 0 && !execute {
		return progress(95, fmt.Sprintf("Preview finished: an evacuation started now would move nothing. Placement checks failed for %d of %d. Excluded: %d.", refused, len(owners), excluded)+notMoved)
	}
	if refused > 0 {
		return fmt.Errorf("Placement checks failed for %d. No new moves started", refused)
	}
	if !execute {
		return progress(95, fmt.Sprintf("Planned moves: %d. Excluded: %d.", len(owners), excluded)+notMoved)
	}
	if len(interrupted) == 0 {
		if err := maintenance(); err != nil {
			return err
		}
	}
	for i, p := range owners {
		moveProgress := func(percent int, msg string) error {
			return progress(35+(i*100+percent)*60/(len(owners)*100), p.Name+" · "+msg)
		}
		if err := s.move(ctx, p.ID, q.Destination, moveID(p), moveProgress); err != nil {
			return fmt.Errorf("%s: %w. %s", p.Name, err, notReached(owners[i+1:]))
		}
		if err := moveProgress(100, "activation confirmed"); err != nil {
			return err
		}
	}
	return progress(95, fmt.Sprintf("Evacuation finished with %d recovered, %d moved and %d excluded.", len(interrupted), len(owners), excluded)+notMoved)
}

// notReached ends the text of an evacuation that stopped at one workload: it
// names the workloads the evacuation had not come to, which nothing has
// touched, and says how to go on. Starting the evacuation again first
// finishes an interrupted move, then continues.
func notReached(rest []Profile) string {
	if len(rest) == 0 {
		return "The evacuation stopped here, at its last workload. Start the evacuation again to continue"
	}
	names := make([]string, len(rest))
	for i, p := range rest {
		names[i] = p.Name
	}
	return "The evacuation stopped here. Not reached, unchanged on this server: " + strings.Join(names, ", ") + ". Start the evacuation again to continue"
}
