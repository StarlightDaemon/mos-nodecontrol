package config

import (
	"testing"
	"time"
)

// The export file's interval (D-062): a minute when absent, 15 to 3600
// seconds when set, and a value outside that stops the agent with a message.
func TestMetricsExportSeconds(t *testing.T) {
	c, err := loadText(t, `{}`)
	if err != nil || c.MetricsExportEvery != time.Minute {
		t.Fatalf("default: %v %v", c.MetricsExportEvery, err)
	}
	c, err = loadText(t, `{"metricsExportSeconds": 900}`)
	if err != nil || c.MetricsExportEvery != 15*time.Minute {
		t.Fatalf("900: %v %v", c.MetricsExportEvery, err)
	}
	for _, bad := range []string{"14", "3601", "-1"} {
		if _, err := loadText(t, `{"metricsExportSeconds": `+bad+`}`); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}
