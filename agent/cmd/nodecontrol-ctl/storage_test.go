package main

import "testing"

func TestStorageArgumentsAreChecked(t *testing.T) {
	for _, args := range [][]string{{"storage", "everything"}, {"storage", "local", "cluster"}, {"storage", "../x"}} {
		if got := run(args); got != 2 {
			t.Errorf("%v -> %d, want the usage exit code 2", args, got)
		}
	}
}
