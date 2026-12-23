package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // the logs name zones that the machine may not know

	"gopkg.in/yaml.v3"
)

// platform describes one kind of shop, read from platform.yaml in its folder.
type platform struct {
	name string // of the folder
	dir  string

	Versions map[string]map[string]string // variables for its compose file
	Download string                       // file name for the version's DOWNLOAD
	Volumes  map[string]string            // volumes the agent reads, with their place
	Sources  map[string]*source
	Outputs  map[string]string            // parameter "to" of a request: source that gets the PHP errors
	Kinds    map[string]map[string]string // kind of error: source or "output": level
	Personal []string

	ApacheErrorLevels map[string]string `yaml:"apache_error_levels"`
}

// source is one log of the shop.
type source struct {
	Type     string
	Path     string // for the agent
	Files    string // shell pattern of all files its entries may be in after a rotation
	Timezone string
	Start    string // begin of an entry; empty: every line is one
	Head     string // all that stands before the message
	Layout   string // of the group "time" in Head
	Place    bool   // the entries have php_file and php_line

	start, head *regexp.Regexp
	zone        *time.Location
}

func loadPlatform(dir string) (*platform, error) {
	data, err := os.ReadFile(filepath.Join(dir, "platform.yaml"))
	if err != nil {
		return nil, err
	}
	p := &platform{name: filepath.Base(dir), dir: dir}
	if err := yaml.Unmarshal(data, p); err != nil {
		return nil, fmt.Errorf("platform.yaml: %w", err)
	}
	for name, s := range p.Sources {
		if s.Start != "" {
			if s.start, err = regexp.Compile(s.Start); err != nil {
				return nil, fmt.Errorf("start of %s: %w", name, err)
			}
		}
		if s.head, err = regexp.Compile(s.Head); err != nil {
			return nil, fmt.Errorf("head of %s: %w", name, err)
		}
		if s.head.SubexpIndex("time") < 0 {
			return nil, fmt.Errorf("head of %s has no group time", name)
		}
		if s.zone, err = time.LoadLocation(s.Timezone); err != nil {
			return nil, fmt.Errorf("source %s: %w", name, err)
		}
	}
	for kind, levels := range p.Kinds {
		for name := range levels {
			if name != "output" && p.Sources[name] == nil {
				return nil, fmt.Errorf("kind %s names the unknown source %s", kind, name)
			}
		}
	}
	return p, nil
}

// levels returns the sources that must hold an error of this kind, with its level there.
func (p *platform) levels(kind, to string) map[string]string {
	out := map[string]string{}
	for name, level := range p.Kinds[kind] {
		if name == "output" {
			name = p.Outputs[to]
			if p.Sources[name].Type == "apache-error" {
				level = p.ApacheErrorLevels[level]
			}
		}
		out[name] = level
	}
	return out
}

// access returns the name of the access log, if there is one.
func (p *platform) access() string {
	for name, s := range p.Sources {
		if strings.HasSuffix(s.Type, "-access") {
			return name
		}
	}
	return ""
}

// storedType is the type the API shows for entries of the source.
func (s *source) storedType() string {
	kind, _, _ := strings.Cut(s.Type, "-")
	return kind
}

// writtenTime reads the time of an entry as it stands in the log.
func (s *source) writtenTime(text string) (time.Time, error) {
	m := s.head.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, fmt.Errorf("no time in %.60q", text)
	}
	zone := s.zone
	if at := s.head.SubexpIndex("zone"); at >= 0 {
		var err error
		if zone, err = time.LoadLocation(m[at]); err != nil {
			return time.Time{}, err
		}
	}
	return time.ParseInLocation(s.Layout, m[s.head.SubexpIndex("time")], zone)
}
