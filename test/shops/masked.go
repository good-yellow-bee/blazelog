package main

import (
	"fmt"
	"regexp"

	"github.com/good-yellow-bee/blazelog/internal/agent"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

// compileMasked reads the places where the platform writes a long random value that masking takes
// for a token. Each pattern has one group, the text before the value; the rest of the match is the value.
func compileMasked(patterns []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("masked %q: %w", pattern, err)
		}
		if re.NumSubexp() != 1 {
			return nil, fmt.Errorf("masked %q needs one group", pattern)
		}
		out = append(out, re)
	}
	return out, nil
}

// masked returns the written text as masking has to leave those values. Behind the agent's limit of
// an entry they stay as written, since the mark of a cut counts the missing bytes.
func (p *platform) masked(text string) string {
	kept := min(len(text), agent.MaxEntryBytes)
	head := text[:kept]
	for _, re := range p.tokens {
		head = re.ReplaceAllString(head, "${1}"+privacy.Token)
	}
	return head + text[kept:]
}
