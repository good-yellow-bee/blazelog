package ledger

import (
	"fmt"
	"os"
	"strings"
)

// LoadKnown reads a list of names expected to fail, one per line; # starts a comment.
func LoadKnown(path string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		name, _, _ := strings.Cut(line, "#")
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if known[name] {
			return nil, fmt.Errorf("%s: %s is listed twice", path, name)
		}
		known[name] = true
	}
	return known, nil
}
