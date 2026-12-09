package main

import "testing"

func TestSuggestionsTakesNoArguments(t *testing.T) {
	if got := run([]string{"suggestions", "all"}); got != 2 {
		t.Fatalf("got %d, want the usage exit code 2", got)
	}
}
