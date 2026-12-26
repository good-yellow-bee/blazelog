package query

import (
	"reflect"
	"strings"
	"testing"
)

func TestSQLBuilder_Build(t *testing.T) {
	dsl := NewQueryDSL(DefaultFields)
	builder := NewSQLBuilder(DefaultFields)

	tests := []struct {
		name          string
		expr          string
		wantSQL       string
		wantArgs      []any
		skipArgsCheck bool // For map-based args where order is non-deterministic
	}{
		{
			name:     "simple equality",
			expr:     `level == "error"`,
			wantSQL:  "(lowerUTF8(level) = ?)",
			wantArgs: []any{"error"},
		},
		{
			name:          "in operator",
			expr:          `level in ["error", "fatal"]`,
			wantSQL:       "level IN (?, ?)",
			skipArgsCheck: true, // Map iteration order is non-deterministic
		},
		{
			name:     "numeric comparison",
			expr:     `http_status >= 500`,
			wantSQL:  "(http_status >= ?)",
			wantArgs: []any{500},
		},
		{
			name:     "contains",
			expr:     `message contains "timeout"`,
			wantSQL:  "position(lowerUTF8(message), ?) > 0",
			wantArgs: []any{"timeout"},
		},
		{
			name:     "startsWith",
			expr:     `uri startsWith "/api/"`,
			wantSQL:  "startsWith(lowerUTF8(uri), ?)",
			wantArgs: []any{"/api/"},
		},
		{
			name:     "and logic",
			expr:     `level == "error" and http_status >= 500`,
			wantSQL:  "((lowerUTF8(level) = ?) AND (http_status >= ?))",
			wantArgs: []any{"error", 500},
		},
		{
			name:     "or logic",
			expr:     `level == "error" or level == "fatal"`,
			wantSQL:  "((lowerUTF8(level) = ?) OR (lowerUTF8(level) = ?))",
			wantArgs: []any{"error", "fatal"},
		},
		{
			name:     "not operator",
			expr:     `not (level == "debug")`,
			wantSQL:  "NOT ((lowerUTF8(level) = ?))",
			wantArgs: []any{"debug"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := dsl.Parse(tt.expr)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}

			result, err := builder.Build(parsed)
			if err != nil {
				t.Fatalf("Build() error = %v", err)
			}

			if result.SQL != tt.wantSQL {
				t.Errorf("SQL = %q, want %q", result.SQL, tt.wantSQL)
			}

			if !tt.skipArgsCheck && !reflect.DeepEqual(result.Args, tt.wantArgs) {
				t.Errorf("Args = %v, want %v", result.Args, tt.wantArgs)
			}
		})
	}
}

func TestSQLBuilder_JSONFields(t *testing.T) {
	dsl := NewQueryDSL(DefaultFields)
	builder := NewSQLBuilder(DefaultFields)

	tests := []struct {
		name    string
		expr    string
		wantSQL string
	}{
		{
			name:    "json field access",
			expr:    `fields.status == "200"`,
			wantSQL: "(lowerUTF8(JSONExtractString(fields, 'status')) = ?)",
		},
		{
			name:    "labels access",
			expr:    `labels.env == "production"`,
			wantSQL: "(lowerUTF8(JSONExtractString(labels, 'env')) = ?)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := dsl.Parse(tt.expr)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}

			result, err := builder.Build(parsed)
			if err != nil {
				t.Fatalf("Build() error = %v", err)
			}

			if result.SQL != tt.wantSQL {
				t.Errorf("SQL = %q, want %q", result.SQL, tt.wantSQL)
			}
		})
	}
}

func TestSQLBuilder_TimeFunctions(t *testing.T) {
	dsl := NewQueryDSL(DefaultFields)
	builder := NewSQLBuilder(DefaultFields)

	tests := []struct {
		name    string
		expr    string
		wantSQL string
	}{
		{
			name:    "now function",
			expr:    `timestamp > now()`,
			wantSQL: "(timestamp > fromUnixTimestamp64Milli(toInt64(?)))",
		},
		{
			name:    "duration 1 hour",
			expr:    `timestamp > now() - duration("1h")`,
			wantSQL: "(timestamp > (fromUnixTimestamp64Milli(toInt64(?)) - INTERVAL 1 HOUR))",
		},
		{
			name:    "duration 30 minutes",
			expr:    `timestamp >= now() - duration("30m")`,
			wantSQL: "(timestamp >= (fromUnixTimestamp64Milli(toInt64(?)) - INTERVAL 30 MINUTE))",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := dsl.Parse(tt.expr)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}

			result, err := builder.Build(parsed)
			if err != nil {
				t.Fatalf("Build() error = %v", err)
			}

			if result.SQL != tt.wantSQL {
				t.Errorf("SQL = %q, want %q", result.SQL, tt.wantSQL)
			}
		})
	}
}

// A pattern of "matches" keeps its capitals, or \D would become \d.
func TestBuildMatchesKeepsPattern(t *testing.T) {
	build := func(expression string) (*BuildResult, error) {
		parsed, err := NewQueryDSL(DefaultFields).Parse(expression)
		if err != nil {
			t.Fatalf("%s: %v", expression, err)
		}
		return NewSQLBuilder(DefaultFields).Build(parsed)
	}

	built, err := build(`message matches "\\D+ Ab"`)
	if err != nil {
		t.Fatal(err)
	}
	if built.SQL != "match(message, ?)" || len(built.Args) != 1 || built.Args[0] != `(?i)\D+ Ab` {
		t.Errorf("SQL = %q, args = %q", built.SQL, built.Args)
	}
	if _, err := build(`message matches "(a+)+"`); err == nil {
		t.Error("nested quantifiers were accepted")
	}
}

func TestStringFieldOperands(t *testing.T) {
	for _, op := range []string{"contains", "startsWith", "endsWith"} {
		field := "uri"
		if op == "contains" {
			field = "source"
		}
		parsed, err := NewQueryDSL(DefaultFields).Parse("message " + op + " " + field)
		if err != nil {
			t.Fatal(err)
		}
		built, err := NewSQLBuilder(DefaultFields).Build(parsed)
		if err != nil || !strings.Contains(built.SQL, "lowerUTF8(message), lowerUTF8("+field+")") {
			t.Errorf("%s: %v %v", op, built, err)
		}
	}
}
