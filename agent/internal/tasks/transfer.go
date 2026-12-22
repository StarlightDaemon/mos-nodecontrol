package tasks

import "context"

// Transfer reports just the current archive on the sending node.
// An offset is the receiver's requested prefix. It is not proof of receipt.
type Transfer struct {
	Stage          string `json:"stage"`
	Length         int64  `json:"length"`
	Offset         int64  `json:"offset"`
	Sent           int64  `json:"sent"`
	BytesPerSecond int64  `json:"bytes_per_second,omitempty"`
	SecondsLeft    int64  `json:"seconds_left,omitempty"`
	IdleSeconds    int64  `json:"idle_seconds,omitempty"`
}

type transferKey struct{}

// WithTransfer only affects this in-process read. Raw journal reads, task
// submissions, audit entries and other callers never receive these samples.
func WithTransfer(ctx context.Context, read func(Task) *Transfer) context.Context {
	return context.WithValue(ctx, transferKey{}, read)
}

func currentTransfer(ctx context.Context, t Task) *Transfer {
	if t.State != "running" {
		return nil
	}
	switch t.Operation {
	case "move", "auto-move", "resume-move", "evacuate":
		if read, _ := ctx.Value(transferKey{}).(func(Task) *Transfer); read != nil {
			return read(t)
		}
	}
	return nil
}

func enrichTransfers(ctx context.Context, list []Task) {
	for i := range list {
		list[i].Transfer = currentTransfer(ctx, list[i])
	}
}
