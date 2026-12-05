package main

import "testing"

func TestMetricsArguments(t *testing.T) {
	for args, want := range map[string]string{
		"local":                                  "/metrics/local",
		"local|--res|coarse":                     "/metrics/local?res=coarse",
		"cluster":                                "/metrics/cluster",
		"cluster|--current":                      "/metrics/cluster?current=1",
		"cluster|--since|eyJhIjp7fX0|--res|fine": "/metrics/cluster?res=fine&since=eyJhIjp7fX0",
		"node|0f8fad5b-d9cb-469f-a165-70867728950e|--res|coarse|--since|abc_-9": "/metrics/node/0f8fad5b-d9cb-469f-a165-70867728950e?res=coarse&since=abc_-9",
	} {
		if got, ok := metricsEndpoint(split(args)); !ok || got != want {
			t.Errorf("%s -> %q %v, want %q", args, got, ok, want)
		}
	}
	for _, args := range []string{"", "everything", "node", "node|../x", "node|a/b", "cluster|--res|hourly", "cluster|--res", "cluster|--since|a b", "cluster|--since|a&b=c",
		"cluster|--since", "local|--current", "local|--since|abc", "cluster|extra", "node|id|--since|a?b"} {
		if got, ok := metricsEndpoint(split(args)); ok {
			t.Errorf("%q accepted as %q", args, got)
		}
	}
	if run([]string{"metrics"}) != 2 || run([]string{"metrics", "cluster", "--bogus"}) != 2 {
		t.Error("bad metrics arguments must print usage")
	}
}

func split(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '|' {
			if i > start || len(s) > 0 {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}
