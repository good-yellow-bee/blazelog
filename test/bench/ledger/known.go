package ledger

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

var allKinds = []string{"lost", "doubled", "damaged"}

const lostAll = "lost-all" // nothing was read at all

// LoadKnown reads a list of names expected to fail, one per line, each with the words that follow it.
// # starts a comment.
func LoadKnown(path string) (map[string][]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	known := map[string][]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#")
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		if _, listed := known[words[0]]; listed {
			return nil, fmt.Errorf("%s: %s is listed twice", path, words[0])
		}
		known[words[0]] = words[1:]
	}
	return known, nil
}

// CheckKinds refuses a listed case that does not say in which way it fails.
func CheckKinds(known map[string][]string) error {
	for name, kinds := range known {
		if len(kinds) == 0 {
			return fmt.Errorf("%s is listed without lost, doubled or damaged", name)
		}
		for _, kind := range kinds {
			if kind != lostAll && !slices.Contains(allKinds, kind) {
				return fmt.Errorf("%s is listed with an unknown kind of failure: %s", name, kind)
			}
		}
	}
	return nil
}

// Verdict judges a result against the kinds of failure expected for its case, none for an unlisted one.
// A listed case may fail in fewer ways than expected, never in another way.
func Verdict(res Result, expected []string) (verdict string, red bool) {
	kinds := res.Kinds()
	for _, kind := range kinds {
		if !slices.Contains(expected, kind) && !(kind == "lost" && slices.Contains(expected, lostAll)) {
			return "FAILED", true
		}
	}
	switch {
	case len(kinds) > 0:
		return "known failure", false
	case len(expected) > 0:
		return "PASSES, take it off the list", true
	}
	return "ok", false
}
