package main

import "testing"

func TestDeployTakesNoArguments(t *testing.T) {
	if got := run([]string{"deploy", "web"}); got != 2 {
		t.Fatalf("got %d, want the usage exit code 2", got)
	}
}
