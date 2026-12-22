package jsoncheck

import (
	"strings"
	"testing"
)

func TestUniqueKeys(t *testing.T) {
	for _, s := range []string{`{}`, `[{"key":1},{"key":2}]`, `{"a":{"a":[]}}`, `[null,1.2,true,false,"a"]`, `1e12345`,
		strings.Repeat("[", 24) + "0" + strings.Repeat("]", 24)} {
		if !UniqueKeys([]byte(s)) {
			t.Errorf("refused %q", s)
		}
	}
	for i, s := range []string{
		"", "\xff", "0 1", `[}`, `{"key":1}{}`, `{"a":1,"A":2}`, `[{"a":1,"\u0061":2}]`,
		`{"Keys":1,"Keys":2}`, `{"keys":1,"keyſ":2}`, `{"a":[{"b":null,"b":false}]}`,
		strings.Repeat("[", 25) + strings.Repeat("]", 25),
		"[" + strings.Repeat("0,", 65535) + "0]",
		strings.Repeat(" ", 1<<20) + "0",
	} {
		if UniqueKeys([]byte(s)) {
			t.Errorf("accepted ambiguous, malformed or oversized case %d", i)
		}
	}
}
