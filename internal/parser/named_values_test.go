package parser

import (
	"fmt"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
)

func maskCustomEntry(t *testing.T, m *privacy.Masker, raw, text, whole string, cfgs ...CustomParserConfig) *models.LogEntry {
	t.Helper()
	reg := DefaultRegistry
	DefaultRegistry = NewRegistry()
	defer func() { DefaultRegistry = reg }()
	if err := RegisterCustomParsers(DefaultRegistry, cfgs); err != nil {
		t.Fatal(err)
	}
	name := "auto"
	if len(cfgs) == 1 {
		name = cfgs[0].Name
	}
	p, ok := New(name, DefaultParserOptions())
	if !ok {
		t.Fatalf("parser %q not found", name)
	}
	lines := strings.Split(raw, "\n")
	var entry *models.LogEntry
	var err error
	if mp, ok := p.(MultiLineParser); len(lines) > 1 && ok {
		entry, err = mp.ParseMultiLine(lines)
	} else {
		entry, err = p.Parse(raw)
	}
	if err != nil {
		entry = models.NewLogEntry()
		entry.Type = p.Type()
		entry.Message = lines[0]
		if len(lines) > 1 {
			entry.SetField("stack_trace", strings.Join(lines[1:], "\n"))
			entry.SetField("multiline", true)
		}
	}
	entry.Raw = raw
	var named *NamedValues
	if sm, ok := p.(SignInMasker); ok {
		named = sm.MaskSignIn(entry, text, whole)
	}
	privacy.MaskRemoteUser(entry.Fields, &entry.Raw, &entry.Message)
	entry.Raw = m.MaskText(entry.Raw)
	entry.Message = m.MaskText(entry.Message)
	entry.Fields = m.MaskFields(entry.Fields)
	named.Hide(m, entry, 64*1024)
	return entry
}

func TestNamedValuesInJSONKeys(t *testing.T) {
	tests := []struct {
		name       string
		formats    []CustomParserConfig
		line       string
		wantRaw    string
		wantFields map[string]string
		absentKeys []string
	}{
		{
			name: "top-level key",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			line:       `{"pin violet":"ok"}`,
			wantRaw:    `{"pin [secret]":"ok"}`,
			wantFields: map[string]string{"pin [secret]": "ok"},
			absentKeys: []string{"pin violet"},
		},
		{
			name: "whole key is named value",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `"(?P<password>violet)"`},
			},
			line:       `{"violet":"ok"}`,
			wantRaw:    `{"[secret]":"ok"}`,
			wantFields: map[string]string{"[secret]": "ok"},
			absentKeys: []string{"violet"},
		},
		{
			name: "nested object and array keys",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			line:    `{"a":{"pin violet":"ok"},"b":[{"pin amber":"v"}]}`,
			wantRaw: `{"a":{"pin [secret]":"ok"},"b":[{"pin amber":"v"}]}`,
			wantFields: map[string]string{
				"a": "map[pin [secret]:ok]",
			},
		},
		{
			name: "nested key with second pattern",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin1", Pattern: `pin1 (?P<password>\w+)`},
				{Name: "pin2", Pattern: `pin2 (?P<password>\w+)`},
			},
			line:    `{"a":{"pin1 violet":"ok"},"b":[{"pin2 amber":"v"}]}`,
			wantRaw: `{"a":{"pin1 [secret]":"ok"},"b":[{"pin2 [secret]":"v"}]}`,
			wantFields: map[string]string{
				"a": "map[pin1 [secret]:ok]",
				"b": "[map[pin2 [secret]:v]]",
			},
		},
		{
			name: "key and value both masked",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin1", Pattern: `k=(?P<password>\w+)`},
				{Name: "pin2", Pattern: `v=(?P<remote_user>\w+)`},
			},
			line:       `{"k=violet":"v=jsmith"}`,
			wantRaw:    `{"k=[secret]":"v=[name]"}`,
			wantFields: map[string]string{"k=[secret]": "v=[name]"},
			absentKeys: []string{"k=violet"},
		},
		{
			name: "escaped JSON key",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `pin (?P<password>[^"]+)`},
			},
			line:       `{"pin a\/b":"ok"}`,
			wantRaw:    `{"pin [secret]":"ok"}`,
			wantFields: map[string]string{"pin [secret]": "ok"},
			absentKeys: []string{"pin a/b"},
		},
		{
			name: "key also masked by built-in rule",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			line:       `{"jan@example.com pin violet":"ok"}`,
			wantRaw:    `{"[email] pin [secret]":"ok"}`,
			wantFields: map[string]string{"[email] pin [secret]": "ok"},
			absentKeys: []string{"jan@example.com pin violet", "[email] pin violet"},
		},
		{
			name: "two keys colliding after masking",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "p1", Pattern: `"(?P<password>violet)"`},
				{Name: "p2", Pattern: `"(?P<password>amber)"`},
			},
			line:       `{"violet":"v1","amber":"v2"}`,
			wantRaw:    `{"[secret]":"v1","[secret]":"v2"}`,
			wantFields: map[string]string{"[secret]": "v1"},
			absentKeys: []string{"violet", "amber"},
		},
		{
			name: "unicode escape in JSON key",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `pin (?P<password>\\u[0-9a-fA-F]{4}\w+)`},
			},
			line:       `{"pin \u017cab":"ok"}`,
			wantRaw:    `{"pin [secret]":"ok"}`,
			wantFields: map[string]string{"pin [secret]": "ok"},
			absentKeys: []string{"pin \u017cab"},
		},
		{
			name: "enclosing span keeps inner structural key",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "ship", Pattern: `"ship":(?P<shipping_address>.*\]),`},
			},
			line:       `{"ship":[{"no":4711}],"ok":true}`,
			wantRaw:    `{"ship":[address],"ok":true}`,
			wantFields: map[string]string{"ship": "[map[no:[address]]]", "ok": "true"},
		},
		{
			name: "renamed key colliding with existing key",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "pin", Pattern: `"(?P<password>violet)"`},
			},
			line:       `{"violet":"v1","[secret]":"v2"}`,
			wantRaw:    `{"[secret]":"v1","[secret]":"v2"}`,
			wantFields: map[string]string{"[secret]": "v1"},
			absentKeys: []string{"violet"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := maskCustomEntry(t, privacy.Default(), tt.line, tt.line, tt.line, tt.formats...)
			if e.Raw != tt.wantRaw {
				t.Errorf("Raw = %q, want %q", e.Raw, tt.wantRaw)
			}
			for k, want := range tt.wantFields {
				if got := fmt.Sprint(e.Fields[k]); got != want {
					t.Errorf("Fields[%q] = %q, want %q (all fields: %v)", k, got, want, e.Fields)
				}
			}
			for _, k := range tt.absentKeys {
				if _, ok := e.Fields[k]; ok {
					t.Errorf("Fields[%q] should have been renamed, got %v", k, e.Fields)
				}
			}
		})
	}
}

func TestNamedValuesOnContinuationLines(t *testing.T) {
	tests := []struct {
		name      string
		formats   []CustomParserConfig
		raw       string
		text      string
		wantRaw   string
		wantTrace string
	}{
		{
			name: "single custom parser with continuation match",
			formats: []CustomParserConfig{
				{Name: "own", Pattern: `user=(?P<remote_user>\w+)`, StartPattern: `^\d{4}-\d{2}-\d{2}`},
			},
			raw:       "2026-12-26 ERROR failed\n  user=jsmith\n  done",
			text:      "2026-12-26 ERROR failed\n  user=jsmith\n  done",
			wantRaw:   "2026-12-26 ERROR failed\n  user=[name]\n  done",
			wantTrace: "  user=[name]\n  done",
		},
		{
			name: "auto parser with pattern matching only continuation lines",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true, MessageField: "msg"},
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
				{Name: "for", Pattern: `for (?P<remote_user>\w+)`},
			},
			raw:       "{\"msg\":\"err\"}\n  at pin violet\n  for alice",
			text:      "{\"msg\":\"err\"}\n  at pin violet\n  for alice",
			wantRaw:   "{\"msg\":\"err\"}\n  at pin [secret]\n  for [name]",
			wantTrace: "  at pin [secret]\n  for [name]",
		},
		{
			name: "pretty-printed JSON with regex format",
			formats: []CustomParserConfig{
				{Name: "json", JSONMode: true},
				{Name: "user", Pattern: `"user":"(?P<remote_user>\w+)"`},
			},
			raw:       "{\n\"remote_user\":\"jsmith\",\n\"user\":\"alice\"\n}",
			text:      "{\n\"remote_user\":\"jsmith\",\n\"user\":\"alice\"\n}",
			wantRaw:   "{\n\"remote_user\":\"[name]\",\n\"user\":\"[name]\"\n}",
			wantTrace: "\"remote_user\":\"[name]\",\n\"user\":\"[name]\"\n}",
		},
		{
			name: "both first and continuation lines match",
			formats: []CustomParserConfig{
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			raw:       "pin violet\npin amber",
			text:      "pin violet\npin amber",
			wantRaw:   "pin [secret]\npin [secret]",
			wantTrace: "pin [secret]",
		},
		{
			name: "cut mark on continuation line preserved",
			formats: []CustomParserConfig{
				{Name: "pin", Pattern: `pin (?P<password>\w+)`},
			},
			raw:       "header\npin violet [cut by blazelog: 10 bytes left out]",
			text:      "header\npin violet",
			wantRaw:   "header\npin [secret] [cut by blazelog: 10 bytes left out]",
			wantTrace: "pin [secret] [cut by blazelog: 10 bytes left out]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, _, _ := strings.Cut(tt.text, "\n")
			e := maskCustomEntry(t, privacy.Default(), tt.raw, tt.text, first, tt.formats...)
			if e.Raw != tt.wantRaw {
				t.Errorf("Raw = %q, want %q", e.Raw, tt.wantRaw)
			}
			if got := fmt.Sprint(e.Fields["stack_trace"]); got != tt.wantTrace {
				t.Errorf("stack_trace = %q, want %q", got, tt.wantTrace)
			}
		})
	}
}

func TestNamedValuesOnContinuationMessageAndCustomTrace(t *testing.T) {
	p, err := NewCustomParser(&CustomParserConfig{Name: "pin", Pattern: `pin (?P<password>\w+)`}, DefaultParserOptions())
	if err != nil {
		t.Fatal(err)
	}
	raw := "header\n  at pin violet\n  end"
	entry := &models.LogEntry{
		Raw:     raw,
		Message: "header\n  at pin violet",
		Fields:  map[string]any{"stack_trace": "frame: pin violet"},
	}
	m := privacy.Default()
	named := p.MaskSignIn(entry, raw, "header")
	entry.Raw = m.MaskText(entry.Raw)
	entry.Message = m.MaskText(entry.Message)
	entry.Fields = m.MaskFields(entry.Fields)
	named.Hide(m, entry, 64*1024)

	if entry.Raw != "header\n  at pin [secret]\n  end" {
		t.Errorf("Raw = %q", entry.Raw)
	}
	if entry.Message != "header\n  at pin [secret]" {
		t.Errorf("Message = %q", entry.Message)
	}
	if got := fmt.Sprint(entry.Fields["stack_trace"]); got != "frame: pin [secret]" {
		t.Errorf("stack_trace = %q", got)
	}
}

func TestNamedValuesInBuiltInParserFieldsAndKeys(t *testing.T) {
	t.Run("woocommerce continuation context field", func(t *testing.T) {
		reg := DefaultRegistry
		DefaultRegistry = NewRegistry()
		defer func() { DefaultRegistry = reg }()
		Register(NewWooCommerceParser(nil))
		if err := RegisterCustomParsers(DefaultRegistry, []CustomParserConfig{
			{Name: "pin", Pattern: `pin (?P<password>\w+)`},
		}); err != nil {
			t.Fatal(err)
		}
		p, _ := New("auto", DefaultParserOptions())
		raw := "2026-12-22T19:53:38+00:00 ERROR failed\ndetail CONTEXT: {\"note\":\"pin violet\"}"
		entry, err := p.(MultiLineParser).ParseMultiLine(strings.Split(raw, "\n"))
		if err != nil {
			t.Fatal(err)
		}
		entry.Raw = raw
		m := privacy.Default()
		named := p.(SignInMasker).MaskSignIn(entry, raw, "2026-12-22T19:53:38+00:00 ERROR failed")
		entry.Raw = m.MaskText(entry.Raw)
		entry.Message = m.MaskText(entry.Message)
		entry.Fields = m.MaskFields(entry.Fields)
		named.Hide(m, entry, 64*1024)

		if strings.Contains(fmt.Sprint(entry.Raw, entry.Fields), "violet") {
			t.Errorf("violet leaked: raw=%q fields=%v", entry.Raw, entry.Fields)
		}
	})

	t.Run("monolog context JSON key", func(t *testing.T) {
		reg := DefaultRegistry
		DefaultRegistry = NewRegistry()
		defer func() { DefaultRegistry = reg }()
		Register(NewMagentoParser(nil))
		if err := RegisterCustomParsers(DefaultRegistry, []CustomParserConfig{
			{Name: "pin", Pattern: `pin (?P<password>\w+)`},
		}); err != nil {
			t.Fatal(err)
		}
		p, _ := New("auto", DefaultParserOptions())
		raw := `[2026-01-24 10:00:00] app.ERROR: failed {"pin violet":"ok"} []`
		entry, err := p.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		entry.Raw = raw
		m := privacy.Default()
		named := p.(SignInMasker).MaskSignIn(entry, raw, raw)
		entry.Raw = m.MaskText(entry.Raw)
		entry.Message = m.MaskText(entry.Message)
		entry.Fields = m.MaskFields(entry.Fields)
		named.Hide(m, entry, 64*1024)

		if strings.Contains(fmt.Sprint(entry.Raw, entry.Fields), "violet") {
			t.Errorf("violet leaked: raw=%q fields=%v", entry.Raw, entry.Fields)
		}
		ctx, _ := entry.Fields["context"].(map[string]any)
		if ctx["pin [secret]"] != "ok" {
			t.Errorf("context = %v, want pin [secret]:ok", ctx)
		}
	})

	t.Run("monolog multiline message with first-line and continuation matches", func(t *testing.T) {
		reg := DefaultRegistry
		DefaultRegistry = NewRegistry()
		defer func() { DefaultRegistry = reg }()
		Register(NewMagentoParser(nil))
		if err := RegisterCustomParsers(DefaultRegistry, []CustomParserConfig{
			{Name: "pin", Pattern: `pin (?P<password>\w+)`},
		}); err != nil {
			t.Fatal(err)
		}
		p, _ := New("auto", DefaultParserOptions())
		raw := "[2026-01-24 10:00:00] app.ERROR: failed pin violet\npin amber\n#0 {main}"
		entry, err := p.(MultiLineParser).ParseMultiLine(strings.Split(raw, "\n"))
		if err != nil {
			t.Fatal(err)
		}
		entry.Raw = raw
		m := privacy.Default()
		named := p.(SignInMasker).MaskSignIn(entry, raw, "[2026-01-24 10:00:00] app.ERROR: failed pin violet")
		entry.Raw = m.MaskText(entry.Raw)
		entry.Message = m.MaskText(entry.Message)
		entry.Fields = m.MaskFields(entry.Fields)
		named.Hide(m, entry, 64*1024)

		got := fmt.Sprint(entry.Raw, entry.Message, entry.Fields)
		if strings.Contains(got, "violet") || strings.Contains(got, "amber") {
			t.Errorf("leaked value: raw=%q msg=%q fields=%v", entry.Raw, entry.Message, entry.Fields)
		}
	})

	t.Run("monolog context enclosing span keeps inner structural keys", func(t *testing.T) {
		reg := DefaultRegistry
		DefaultRegistry = NewRegistry()
		defer func() { DefaultRegistry = reg }()
		Register(NewMagentoParser(nil))
		if err := RegisterCustomParsers(DefaultRegistry, []CustomParserConfig{
			{Name: "ship", Pattern: `"ship":(?P<shipping_address>\{.*?\})`},
		}); err != nil {
			t.Fatal(err)
		}
		p, _ := New("auto", DefaultParserOptions())
		raw := `[2026-01-24 10:00:00] app.ERROR: failed {"ship":{"street":"x","city":"y"}} []`
		entry, err := p.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		entry.Raw = raw
		m := privacy.Default()
		named := p.(SignInMasker).MaskSignIn(entry, raw, raw)
		entry.Raw = m.MaskText(entry.Raw)
		entry.Message = m.MaskText(entry.Message)
		entry.Fields = m.MaskFields(entry.Fields)
		named.Hide(m, entry, 64*1024)

		ctx, _ := entry.Fields["context"].(map[string]any)
		ship, _ := ctx["ship"].(map[string]any)
		if ship["street"] != privacy.Address || ship["city"] != privacy.Address {
			t.Errorf("ship = %v, want street:[address] city:[address]", ship)
		}
	})
}

func TestMaskSignInWithCutContinuationLine(t *testing.T) {
	p, err := NewCustomParser(&CustomParserConfig{
		Name:    "own",
		Pattern: `^user=(?P<remote_user>\S+) tail$`,
	}, DefaultParserOptions())
	if err != nil {
		t.Fatal(err)
	}
	text := "header\nuser=jsm"
	raw := text + " [cut by blazelog: 8 bytes left out]"
	entry := &models.LogEntry{
		Raw:     raw,
		Message: "header",
		Fields:  map[string]any{"stack_trace": "user=jsm [cut by blazelog: 8 bytes left out]"},
	}
	m := privacy.Default()
	named := p.MaskSignIn(entry, text, "header", CutLine{Index: 1, Text: "user=jsmith tail"})
	entry.Raw = m.MaskText(entry.Raw)
	entry.Message = m.MaskText(entry.Message)
	entry.Fields = m.MaskFields(entry.Fields)
	named.Hide(m, entry, 64*1024)

	wantRaw := "header\nuser=[name] [cut by blazelog: 8 bytes left out]"
	wantTrace := "user=[name] [cut by blazelog: 8 bytes left out]"
	if entry.Raw != wantRaw {
		t.Errorf("Raw = %q, want %q", entry.Raw, wantRaw)
	}
	if got := fmt.Sprint(entry.Fields["stack_trace"]); got != wantTrace {
		t.Errorf("stack_trace = %q, want %q", got, wantTrace)
	}

	t.Run("prepended inline trace", func(t *testing.T) {
		e := &models.LogEntry{
			Raw:     raw,
			Message: "header",
			Fields:  map[string]any{"stack_trace": "user=alice tail\nuser=jsm [cut by blazelog: 8 bytes left out]"},
		}
		n := p.MaskSignIn(e, text, "header", CutLine{Index: 1, Text: "user=jsmith tail"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		want := "user=[name] tail\nuser=[name] [cut by blazelog: 8 bytes left out]"
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != want {
			t.Errorf("stack_trace = %q, want %q", got, want)
		}
	})

	t.Run("trace without trailing line", func(t *testing.T) {
		fullText := "header\nuser=jsm\nfooter"
		e := &models.LogEntry{
			Raw:     fullText + " [cut by blazelog: 8 bytes left out]",
			Message: "header",
			Fields:  map[string]any{"stack_trace": "user=jsm"},
		}
		n := p.MaskSignIn(e, fullText, "header", CutLine{Index: 1, Text: "user=jsmith tail"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != "user=[name]" {
			t.Errorf("stack_trace = %q, want %q", got, "user=[name]")
		}
	})

	t.Run("rewritten trace places value", func(t *testing.T) {
		fullText := "header\nline &oacute;\nuser=jsm"
		e := &models.LogEntry{
			Raw:     fullText + " [cut by blazelog: 8 bytes left out]",
			Message: "header",
			Fields:  map[string]any{"stack_trace": "line ó\nuser=jsm [cut by blazelog: 8 bytes left out]"},
		}
		n := p.MaskSignIn(e, fullText, "header", CutLine{Index: 2, Text: "user=jsmith tail"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		want := "line ó\nuser=[name] [cut by blazelog: 8 bytes left out]"
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != want {
			t.Errorf("stack_trace = %q, want %q", got, want)
		}
	})

	t.Run("rewritten trace unescaped value placed", func(t *testing.T) {
		fullText := "header\nuser=O&#39;N"
		e := &models.LogEntry{
			Raw:     fullText + " [cut by blazelog: 8 bytes left out]",
			Message: "header",
			Fields:  map[string]any{"stack_trace": "user=O'N [cut by blazelog: 8 bytes left out]"},
		}
		n := p.MaskSignIn(e, fullText, "header", CutLine{Index: 1, Text: "user=O&#39;Neil tail"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		want := "user=[name] [cut by blazelog: 8 bytes left out]"
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != want {
			t.Errorf("stack_trace = %q, want %q", got, want)
		}
	})

	t.Run("rewritten trace unplaceable value fails closed", func(t *testing.T) {
		fullText := "header\nuser=jsm"
		e := &models.LogEntry{
			Raw:     fullText + " [cut by blazelog: 8 bytes left out]",
			Message: "header",
			Fields:  map[string]any{"stack_trace": "rewritten-trace [cut by blazelog: 8 bytes left out]"},
		}
		n := p.MaskSignIn(e, fullText, "header", CutLine{Index: 1, Text: "user=jsmith tail"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		want := "[secret] [cut by blazelog: 8 bytes left out]"
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != want {
			t.Errorf("stack_trace = %q, want %q", got, want)
		}
	})

	t.Run("rewritten trace skips message-only continuation span", func(t *testing.T) {
		fullText := "header\nuser=bob tail\nline &oacute;\nuser=jsm"
		e := &models.LogEntry{
			Raw:     fullText + " [cut by blazelog: 8 bytes left out]",
			Message: "header\nuser=bob tail",
			Fields:  map[string]any{"stack_trace": "line ó\nuser=jsm [cut by blazelog: 8 bytes left out]"},
		}
		n := p.MaskSignIn(e, fullText, "header", CutLine{Index: 3, Text: "user=jsmith tail"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		wantTrace := "line ó\nuser=[name] [cut by blazelog: 8 bytes left out]"
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != wantTrace {
			t.Errorf("stack_trace = %q, want %q", got, wantTrace)
		}
		if e.Message != "header\nuser=[name] tail" {
			t.Errorf("Message = %q", e.Message)
		}
	})

	t.Run("rewritten trace deduplicates repeated values", func(t *testing.T) {
		pRep, err := NewCustomParser(&CustomParserConfig{
			Name:    "rep",
			Pattern: `user=(?P<remote_user>\w+)`,
		}, DefaultParserOptions())
		if err != nil {
			t.Fatal(err)
		}
		repeated := strings.Repeat("\nuser=a", 4000)
		fullText := "header\nline &oacute;" + repeated
		trace := "line ó" + repeated
		e := &models.LogEntry{
			Raw:     fullText,
			Message: "header",
			Fields:  map[string]any{"stack_trace": trace},
		}
		n := pRep.MaskSignIn(e, fullText, "header")
		if nt, ok := n.fields["stack_trace"].(namedText); !ok || len(nt.spans) > 8000 {
			t.Fatalf("expected deduplicated spans <= 8000, got %d", len(nt.spans))
		}
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		got := fmt.Sprint(e.Fields["stack_trace"])
		if strings.Contains(got, "user=a") {
			t.Errorf("repeated value left readable in stack_trace")
		}
	})

	t.Run("mid-line substring trace keeps equal values at distinct offsets", func(t *testing.T) {
		pFPM, err := NewCustomParser(&CustomParserConfig{
			Name:    "fpm",
			Pattern: `stderr: "pw=(?P<password>\w+) token=(?P<token>\w+)`,
		}, DefaultParserOptions())
		if err != nil {
			t.Fatal(err)
		}
		fullText := "header\n[pool www] child 7 said into stderr: \"pw=abc token=abc"
		e := &models.LogEntry{
			Raw:     fullText + " [cut by blazelog: 5 bytes left out]",
			Message: "header",
			Fields:  map[string]any{"stack_trace": "pw=abc token=abc [cut by blazelog: 5 bytes left out]"},
		}
		n := pFPM.MaskSignIn(e, fullText, "header", CutLine{Index: 1, Text: "[pool www] child 7 said into stderr: \"pw=abc token=abc\" end"})
		e.Raw = m.MaskText(e.Raw)
		e.Message = m.MaskText(e.Message)
		e.Fields = m.MaskFields(e.Fields)
		n.Hide(m, e, 64*1024)
		want := "pw=[secret] token=[secret] [cut by blazelog: 5 bytes left out]"
		if got := fmt.Sprint(e.Fields["stack_trace"]); got != want {
			t.Errorf("stack_trace = %q, want %q", got, want)
		}
	})
}

func TestHasNamedGroups(t *testing.T) {
	namedCfg := CustomParserConfig{Name: "pin", Pattern: `pin (?P<password>\w+)`}
	plainCfg := CustomParserConfig{Name: "plain", Pattern: `msg=(?P<msg>\w+)`}
	jsonCfg := CustomParserConfig{Name: "json", JSONMode: true}

	pNamed, _ := NewCustomParser(&namedCfg, DefaultParserOptions())
	pPlain, _ := NewCustomParser(&plainCfg, DefaultParserOptions())
	pJSON, _ := NewCustomParser(&jsonCfg, DefaultParserOptions())

	if !HasNamedGroups(pNamed) {
		t.Error("expected HasNamedGroups=true for regex parser with named value")
	}
	if HasNamedGroups(pPlain) {
		t.Error("expected HasNamedGroups=false for regex parser without named value")
	}
	if HasNamedGroups(pJSON) {
		t.Error("expected HasNamedGroups=false for JSON parser")
	}
	if HasNamedGroups(NewNginxAccessParser(nil)) {
		t.Error("expected HasNamedGroups=false for built-in parser")
	}

	reg := DefaultRegistry
	DefaultRegistry = NewRegistry()
	defer func() { DefaultRegistry = reg }()
	if err := RegisterCustomParsers(DefaultRegistry, []CustomParserConfig{jsonCfg, plainCfg}); err != nil {
		t.Fatal(err)
	}
	autoNo, _ := New("auto", DefaultParserOptions())
	if HasNamedGroups(autoNo) {
		t.Error("expected HasNamedGroups=false for auto without named regex formats")
	}
	if err := RegisterCustomParsers(DefaultRegistry, []CustomParserConfig{namedCfg}); err != nil {
		t.Fatal(err)
	}
	autoYes, _ := New("auto", DefaultParserOptions())
	if !HasNamedGroups(autoYes) {
		t.Error("expected HasNamedGroups=true for auto with named regex format")
	}
}
