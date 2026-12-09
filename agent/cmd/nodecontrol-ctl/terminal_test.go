package main

import "testing"

func TestTerminalTakesNoArguments(t *testing.T) {
	if got := run([]string{"terminal", "status"}); got != 2 {
		t.Fatalf("got %d, want the usage exit code 2", got)
	}
}
