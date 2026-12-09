package main

import "testing"

func TestPlacementTakesNoArguments(t *testing.T) {
	if got := run([]string{"placement", "all"}); got != 2 {
		t.Fatalf("got %d, want the usage exit code 2", got)
	}
}
