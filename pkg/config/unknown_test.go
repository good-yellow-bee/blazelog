package config

import (
	"slices"
	"testing"
)

type unknownTarget struct {
	Name   string `yaml:"name"`
	Hidden string `yaml:"-"`
	Plain  int
	Nested struct {
		Port int `yaml:"port,omitempty"`
	} `yaml:"nested"`
	Items  []*struct{ ID int } `yaml:"items"`
	Labels map[string]string   `yaml:"labels"`
}

func TestUnknownKeys(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"empty", "", nil},
		{"all known", "name: a\nplain: 1\nnested: {port: 1}\nitems: [{id: 1}]\nlabels: {any: key}", nil},
		{"top level", "name: a\ntitle: b\nHidden: c", []string{"title (line 2)", "Hidden (line 3)"}},
		{"nested", "nested:\n  prt: 1", []string{"nested.prt (line 2)"}},
		{"list item", "items:\n  - id: 1\n  - idd: 1", []string{"items[1].idd (line 3)"}},
		{"merged", "nested: &n\n  prt: 1\nlabels: {}\nitems:\n  - <<: *n", []string{"nested.prt (line 2)", "items[0].prt (line 2)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := UnknownKeys([]byte(tt.yaml), &unknownTarget{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
