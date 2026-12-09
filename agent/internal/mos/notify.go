package mos

import (
	"context"
	"encoding/json"
	"net"
	"time"
)

// Priorities that MOS's notifier forwards to e-mail and push providers when
// the user has not chosen levels (mos-notify main.go levelAllowed: normal,
// warning, alert; "high" is not among them). The notify wrapper documents
// the same three (mos-rootfs usr/local/bin/notify).
const (
	PriorityNormal  = "normal"
	PriorityWarning = "warning"
	PriorityAlert   = "alert"
)

// Notify uses the documented MOS service's local Unix stream. Task details
// stay in the journal since the operator can configure external providers.
// A failed task is an alert, so it reaches the operator's providers.
func Notify(parent context.Context, socket, id, operation, state string) error {
	priority := PriorityNormal
	if state == "failed" {
		priority = PriorityAlert
	}
	return NotifyMessage(parent, socket, "MOS NodeControl", operation+" "+state+" (task "+id+")", priority)
}

// NotifyMessage sends one notification to MOS. It gives up after a second:
// callers treat it as best effort.
func NotifyMessage(parent context.Context, socket, title, message, priority string) error {
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	conn, e := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if e != nil {
		return e
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	return json.NewEncoder(conn).Encode(map[string]string{"title": title, "message": message, "priority": priority})
}
