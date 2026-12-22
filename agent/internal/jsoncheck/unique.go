// Package jsoncheck rejects ambiguous local records before decoding.
package jsoncheck

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Choose the smallest rune in the case-folding cycle. This mirrors
// encoding/json field matching even for a long s or a Kelvin sign.
func fold(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}

// UniqueKeys accepts one complete bounded UTF-8 value. Compare keys without
// regard to case because encoding/json also matches Go fields that way.
func UniqueKeys(raw []byte) bool {
	if len(raw) == 0 || len(raw) > 1<<20 || !utf8.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tokens := 0
	var walk func(int) bool
	walk = func(depth int) bool {
		tokens++
		if tokens > 65536 {
			return false
		}
		token, err := dec.Token()
		if err != nil {
			return false
		}
		kind, nested := token.(json.Delim)
		if !nested {
			return true
		}
		if depth >= 24 || (kind != '{' && kind != '[') {
			return false
		}
		seen := map[string]bool{}
		for dec.More() {
			if kind == '{' {
				x, err := dec.Token()
				key, ok := x.(string)
				key = strings.Map(fold, key)
				if err != nil || !ok || seen[key] {
					return false
				}
				seen[key] = true
			}
			if !walk(depth + 1) {
				return false
			}
		}
		_, err = dec.Token()
		return err == nil
	}
	if !walk(0) {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
