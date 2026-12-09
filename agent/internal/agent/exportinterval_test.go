package agent

import (
	"testing"
	"time"
)

// The configured export interval is used; nothing configured means a minute.
func TestExportEvery(t *testing.T) {
	if exportEvery(0) != time.Minute || exportEvery(15*time.Second) != 15*time.Second {
		t.Fatal("export interval")
	}
}
