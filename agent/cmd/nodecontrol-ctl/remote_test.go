package main

import "testing"

func TestRemoteTakesNoArguments(t *testing.T) {
	if got := run([]string{"remote", "update"}); got != 2 {
		t.Fatalf("got %d, want the usage exit code 2", got)
	}
}
