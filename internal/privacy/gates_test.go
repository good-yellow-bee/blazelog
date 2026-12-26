package privacy

import (
	"strings"
	"testing"
)

func TestQueryValuesWithApostrophes(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"GET /s?q=O'Keefe HTTP/1.1":   "GET /s?q=[query] HTTP/1.1",
		"GET /s?q='violet' HTTP/1.1":  "GET /s?q=[query]' HTTP/1.1",
		"GET /s?q=O'%4Beefe HTTP/1.1": "GET /s?q=[query] HTTP/1.1",
		"GET /s?q=O''Keefe HTTP/1.1":  "GET /s?q=[query] HTTP/1.1",
		"GET '/x?a=b'|status=500":     "GET '/x?a=[query]'|status=500",
		"['/x?a=b'=>'home']":          "['/x?a=[query]'=>'home']",
		"'/x?a=b'->send()":            "'/x?a=[query]'->send()",
		"url '/x?a=b', 'c'":           "url '/x?a=[query]', 'c'",
		"href='/x?a=b'>next":          "href='/x?a=[query]'>next",
	})
}

// Each needs a rule whose quick check was narrower than its expression.
func TestTextsTheQuickChecksPassedOver(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"ship to 221B  Baker Street now":                "ship to [address] now",
		"ship to 221B\tBaker Street now":                "ship to [address] now",
		"Basic\fabcdefgh":                               "Basic\f[token]",
		"returned 502\nConnection Close":                "returned 502\nConnection Close",
		"Bearer\fabcdefghijklmnop":                      "Bearer\f[token]",
		"to\u212Aen abcdefghijklmnop done":              "to\u212Aen [token] done",
		strings.Repeat("9f", 32) + " to\u212Aen=violet": "[token] to\u212Aen=[secret]",
		"to\u212Aen=violet":                             "to\u212Aen=[secret]",
		"pa\u017F\u017Fword: violet failed":             "pa\u017F\u017Fword: [secret] failed",
	})
}
