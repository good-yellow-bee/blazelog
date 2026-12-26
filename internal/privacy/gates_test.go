package privacy

import "testing"

func TestQueryValuesWithApostrophes(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"GET /s?q=O'Keefe HTTP/1.1":  "GET /s?q=[query] HTTP/1.1",
		"GET /s?q='violet' HTTP/1.1": "GET /s?q=[query]' HTTP/1.1",
		"url '/x?a=b', 'c'":          "url '/x?a=[query]', 'c'",
		"href='/x?a=b'>next":         "href='/x?a=[query]'>next",
	})
}

// Each needs a rule whose quick check was narrower than its expression.
func TestTextsTheQuickChecksPassedOver(t *testing.T) {
	t.Parallel()
	masks(t, map[string]string{
		"ship to 221B  Baker Street now":    "ship to [address] now",
		"ship to 221B\tBaker Street now":    "ship to [address] now",
		"Bearer\fabcdefghijklmnop":          "Bearer\f[token]",
		"to\u212Aen abcdefghijklmnop done":  "to\u212Aen [token] done",
		"to\u212Aen=violet":                 "to\u212Aen=[secret]",
		"pa\u017F\u017Fword: violet failed": "pa\u017F\u017Fword: [secret] failed",
	})
}
