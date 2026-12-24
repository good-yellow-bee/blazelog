package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the logs name zones that the machine may not know

	"github.com/good-yellow-bee/blazelog/internal/models"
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
	Masked   []string // long values that masking must take for tokens, see compileMasked
	tokens   []*regexp.Regexp

	Trigger triggerConfig     `yaml:"trigger"`
	Cases   casesConfig       `yaml:"cases"`
	Skip    map[string]string `yaml:"skip"`
}

// triggerConfig holds the platform's own request paths and CLI command.
type triggerConfig struct {
	Request string   `yaml:"request"` // URL template with {id}, {kind}, {to}
	Plain   string   `yaml:"plain"`   // URL template with {id} for kind "plain"
	CLI     []string `yaml:"cli"`     // command for `compose run cli` with {id}
	Cron    string   `yaml:"cron"`    // URL template with {to} polled after triggering kind "cron"
	Static  string   `yaml:"static"`  // static URL fetched in T15 for access-log noise
	Outage  outage   `yaml:"outage"`  // for kind "down"
}

// outage says how to stop and start the service without which every request fails.
type outage struct {
	Service     string   `yaml:"service"`
	Stop, Start []string // commands in that service
}

// casesConfig maps the shared test cases to the platform's kinds, outputs and daily log.
type casesConfig struct {
	T1           []string    `yaml:"t1"`             // extra kinds (20 each on "") in T1
	T12PerOutput []string    `yaml:"t12_per_output"` // extra kinds (5 each per output) in T12
	T12Extra     []string    `yaml:"t12_extra"`      // extra kinds (5 each on "") in T12
	T15          []string    `yaml:"t15"`            // kinds triggered in T15
	T15Source    string      `yaml:"t15_source"`     // source name to grep in agent logs in T15 (empty: all)
	OtherOutput  string      `yaml:"other_output"`   // secondary output for T3, T5, T6, T8 (empty: only "")
	Daily        dailyConfig `yaml:"daily"`          // T7 daily rotation settings
	StderrOutput string      `yaml:"stderr_output"`  // output only T17 writes to; empty marks it n/a
}

// dailyConfig describes the platform's daily log rotation and optional size limit for T7.
type dailyConfig struct {
	Source    string `yaml:"source"`     // daily-rotated source name; empty marks T7 n/a
	Reason    string `yaml:"reason"`     // reason shown when Source is empty
	ExtraKind string `yaml:"extra_kind"` // optional second kind triggered across midnight
	ChunkKind string `yaml:"chunk_kind"` // optional kind that writes large chunks for size-limit rotation
	AfterKind string `yaml:"after_kind"` // optional kind triggered after chunk rotation
	SizeLimit string `yaml:"size_limit"` // human label for the size limit (e.g. "5 MB")
}

// source is one log of the shop.
type source struct {
	Type     string
	Path     string // for the agent
	Files    string // shell pattern of all files its entries may be in after a rotation
	Timezone string
	Start    string            // begin of an entry; empty: every line is one
	Head     string            // all that stands before the message
	Layout   string            // of the group "time" in Head
	Layouts  []string          // alternative layouts for platforms whose format changed across versions
	Place    bool              // the entries have php_file and php_line
	Untimed  bool              // the entries have no time, so there is no group "time" and no layout
	Levels   map[string]string // what the source shows instead of the level of a kind
	Wrapped  string            // form of a line wrapped in quotes: groups time, who wrote it, line

	start, head, wrapped *regexp.Regexp
	zone                 *time.Location
}

func loadPlatform(dir string) (*platform, error) {
	data, err := os.ReadFile(filepath.Join(dir, "platform.yaml"))
	if err != nil {
		return nil, err
	}
	p := &platform{name: filepath.Base(dir), dir: dir}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(p); err != nil {
		return nil, fmt.Errorf("platform.yaml: %w", err)
	}
	if p.tokens, err = compileMasked(p.Masked); err != nil {
		return nil, err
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
		if !s.Untimed && s.head.SubexpIndex("time") < 0 {
			return nil, fmt.Errorf("head of %s has no group time", name)
		}
		if s.Untimed && (s.head.SubexpIndex("time") >= 0 || s.Layout != "" || len(s.Layouts) > 0) {
			return nil, fmt.Errorf("source %s is untimed, so its time would not be compared", name)
		}
		if s.Layout != "" && len(s.Layouts) > 0 {
			return nil, fmt.Errorf("source %s sets both layout and layouts", name)
		}
		if !s.Untimed && s.Layout == "" && len(s.Layouts) == 0 {
			return nil, fmt.Errorf("source %s has no layout", name)
		}
		for _, layout := range s.Layouts {
			if layout == "" {
				return nil, fmt.Errorf("source %s has an empty entry in layouts", name)
			}
		}
		if s.Wrapped != "" {
			if s.wrapped, err = regexp.Compile(s.Wrapped); err != nil {
				return nil, fmt.Errorf("wrapped of %s: %w", name, err)
			}
			for _, group := range []string{"time", "who", "line"} {
				if s.wrapped.SubexpIndex(group) < 0 {
					return nil, fmt.Errorf("wrapped of %s has no group %s", name, group)
				}
			}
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
	if err := p.validateLevels(); err != nil {
		return nil, err
	}
	if p.Trigger.Request == "" {
		p.Trigger.Request = "/index.php/{id}?blz={kind}&to={to}"
	}
	if err := p.validateCases(); err != nil {
		return nil, err
	}
	return p, nil
}

// validateLevels finds a misspelled level name, which would fail every entry of its kind.
func (p *platform) validateLevels() error {
	known := []models.LogLevel{models.LevelDebug, models.LevelInfo, models.LevelWarning, models.LevelError, models.LevelFatal, models.LevelUnknown}
	bad := func(level string) bool { return !slices.Contains(known, models.LogLevel(level)) }
	for name, s := range p.Sources {
		for from, to := range s.Levels {
			if bad(from) || bad(to) {
				return fmt.Errorf("levels of %s: unknown level in %q: %q", name, from, to)
			}
		}
	}
	for kind, levels := range p.Kinds {
		for name, level := range levels {
			if bad(level) {
				return fmt.Errorf("kind %s: unknown level %q for %s", kind, level, name)
			}
		}
	}
	return nil
}

func (p *platform) validateCases() error {
	if _, ok := p.Outputs[""]; !ok {
		return fmt.Errorf("outputs must define the default output \"\"")
	}
	for to, name := range p.Outputs {
		if p.Sources[name] == nil {
			return fmt.Errorf("output %q names the unknown source %q", to, name)
		}
	}
	if !p.hasKind("exception") {
		return fmt.Errorf("kinds must define \"exception\"")
	}
	if p.Cases.OtherOutput != "" {
		if _, ok := p.Outputs[p.Cases.OtherOutput]; !ok {
			return fmt.Errorf("cases.other_output names the unknown output %q", p.Cases.OtherOutput)
		}
	}
	if to := p.Cases.StderrOutput; to != "" {
		if _, ok := p.Outputs[to]; !ok {
			return fmt.Errorf("cases.stderr_output names the unknown output %q", to)
		}
	}
	for field, name := range map[string]string{
		"cases.t15_source":   p.Cases.T15Source,
		"cases.daily.source": p.Cases.Daily.Source,
	} {
		if name != "" && p.Sources[name] == nil {
			return fmt.Errorf("%s names the unknown source %q", field, name)
		}
	}
	for field, kinds := range map[string][]string{
		"cases.t1":             p.Cases.T1,
		"cases.t12_per_output": p.Cases.T12PerOutput,
		"cases.t12_extra":      p.Cases.T12Extra,
		"cases.t15":            p.Cases.T15,
	} {
		for _, kind := range kinds {
			if !p.hasKind(kind) {
				return fmt.Errorf("%s names the unknown kind %q", field, kind)
			}
		}
	}
	for field, kind := range map[string]string{
		"cases.daily.extra_kind": p.Cases.Daily.ExtraKind,
		"cases.daily.chunk_kind": p.Cases.Daily.ChunkKind,
		"cases.daily.after_kind": p.Cases.Daily.AfterKind,
	} {
		if kind != "" && !p.hasKind(kind) {
			return fmt.Errorf("%s names the unknown kind %q", field, kind)
		}
	}
	if p.Cases.Daily.Source == "" && (p.Cases.Daily.ExtraKind != "" || p.Cases.Daily.ChunkKind != "" || p.Cases.Daily.AfterKind != "") {
		return fmt.Errorf("cases.daily kinds require cases.daily.source")
	}
	if p.Cases.Daily.AfterKind != "" && p.Cases.Daily.ChunkKind == "" {
		return fmt.Errorf("cases.daily.after_kind requires cases.daily.chunk_kind")
	}
	if p.hasKind("half") {
		src := p.halfSource()
		if src == nil {
			return fmt.Errorf("kind \"half\" must name exactly one source")
		}
		if strings.Contains(src.Path, "*") {
			return fmt.Errorf("half source %q must use a fixed file path, not a pattern", src.Path)
		}
	}
	if p.hasKind("down") && (p.Trigger.Outage.Service == "" || len(p.Trigger.Outage.Stop) == 0 || len(p.Trigger.Outage.Start) == 0) {
		return fmt.Errorf("kind down requires trigger.outage with service, stop and start")
	}
	if p.hasKind("cli") && len(p.Trigger.CLI) == 0 {
		return fmt.Errorf("kind cli requires trigger.cli")
	}
	if p.hasKind("cron") && p.Trigger.Cron == "" {
		return fmt.Errorf("kind cron requires trigger.cron")
	}
	if p.hasKind("plain") && p.Trigger.Plain == "" {
		return fmt.Errorf("kind plain requires trigger.plain")
	}
	for name, reason := range p.Skip {
		if !slices.ContainsFunc(cases, func(tc testCase) bool { return tc.name == name }) {
			return fmt.Errorf("skip names the unknown case %q", name)
		}
		if strings.TrimSpace(reason) == "" {
			return fmt.Errorf("skip[%q] requires a non-empty reason", name)
		}
	}
	return nil
}

func (p *platform) hasKind(kind string) bool { return p.Kinds[kind] != nil }

// outputKeys lists the outputs that the cases share; that of T17 is its own.
func (p *platform) outputKeys() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(p.Outputs)), func(to string) bool {
		return to != "" && to == p.Cases.StderrOutput
	})
}

func (p *platform) otherOutputs() []string {
	var out []string
	for _, to := range p.outputKeys() {
		if to != "" {
			out = append(out, to)
		}
	}
	return out
}

func (p *platform) rotateOutputs() []string {
	candidates := []string{""}
	if p.Cases.OtherOutput != "" {
		candidates = append(candidates, p.Cases.OtherOutput)
	}
	var out []string
	for _, to := range candidates {
		if src := p.Sources[p.Outputs[to]]; src != nil && !strings.Contains(src.Path, "*") {
			out = append(out, to)
		}
	}
	return out
}

func (p *platform) halfSource() *source {
	levels := p.Kinds["half"]
	if len(levels) != 1 {
		return nil
	}
	for name := range levels {
		if name == "output" {
			name = p.Outputs[""]
		}
		return p.Sources[name]
	}
	return nil
}

func expandTemplate(tmpl, id, kind, to string) string {
	return strings.NewReplacer("{id}", id, "{kind}", kind, "{to}", to).Replace(tmpl)
}

// levels returns the sources that must hold an error of this kind, with its level there.
func (p *platform) levels(kind, to string) map[string]string {
	out := map[string]string{}
	for name, level := range p.Kinds[kind] {
		if name == "output" {
			name = p.Outputs[to]
		}
		if other, ok := p.Sources[name].Levels[level]; ok {
			level = other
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

// unwrap takes off a written entry what stands around its lines besides the head of the first one.
// Lines of another worker or moment fail: taken off, nobody would see that they are glued in.
func (s *source) unwrap(text string) (string, error) {
	if s.wrapped == nil {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	first := s.wrapped.FindStringSubmatch(lines[0])
	if first != nil {
		lines[0] = strings.TrimSuffix(strings.TrimSuffix(lines[0], ", pipe is closed"), `"`)
	}
	group := func(m []string, name string) string { return m[s.wrapped.SubexpIndex(name)] }
	for i := 1; i < len(lines); i++ {
		m := s.wrapped.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		if first != nil {
			began, err := time.Parse(s.Layout, group(first, "time"))
			if err != nil {
				return "", err
			}
			at, err := time.Parse(s.Layout, group(m, "time"))
			if err != nil {
				return "", err
			}
			if group(m, "who") != group(first, "who") || at.Sub(began).Abs() > 2*time.Second {
				return "", fmt.Errorf("a line of another worker or moment is in the entry: %.120q", lines[i])
			}
		}
		lines[i] = group(m, "line")
	}
	return strings.Join(lines, "\n"), nil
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
	value := m[s.head.SubexpIndex("time")]
	layouts := s.Layouts
	if len(layouts) == 0 {
		layouts = []string{s.Layout}
	}
	var lastErr error
	for _, layout := range layouts {
		t, err := time.ParseInLocation(layout, value, zone)
		if err == nil {
			return t, nil
		}
		lastErr = err
	}
	return time.Time{}, lastErr
}
