//go:build integration

package storage

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/query"
	"github.com/google/uuid"
)

func TestClickHouseStorage_Query_Capitals_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	messages := map[string]string{
		"lower":  `payment failed for order`,
		"title":  `Payment Failed: gateway`,
		"upper":  `PAYMENT FAILED`,
		"polish": `BŁĄD PŁATNOŚCI: Łódź`,
		"class":  `Magento\Framework\Exception thrown`,
		"digits": `code abc 123`,
	}
	names := map[string]string{}
	var entries []*LogRecord
	for name, message := range messages {
		id := uuid.NewString()
		names[id] = name
		entries = append(entries, &LogRecord{ID: id, Timestamp: time.Now(), Level: "error", Message: message})
	}
	if err := store.Logs().InsertBatch(context.Background(), entries); err != nil {
		t.Fatalf("insert: %v", err)
	}

	for _, mode := range []SearchMode{SearchModeToken, SearchModePhrase} {
		for text, want := range map[string][]string{
			`Payment`:                     {"lower", "title", "upper"},
			`payment failed`:              {"lower", "title", "upper"},
			`błąd płatności`:              {"polish"},
			`łódź`:                        {"polish"},
			`magento\framework\EXCEPTION`: {"class"},
		} {
			got := searchNames(t, store, names, &LogFilter{MessageContains: text, SearchMode: mode})
			if !slices.Equal(got, want) {
				t.Errorf("mode %d, %q: got %v, want %v", mode, text, got, want)
			}
		}
	}

	if got := searchNames(t, store, names, &LogFilter{MessageContains: "Payment", SearchMode: SearchModeSubstring}); !slices.Equal(got, []string{"title"}) {
		t.Errorf("substring mode: got %v, want the capitals as written", got)
	}

	for expression, want := range map[string][]string{
		`message matches "abc\\s\\d+"`:       {"digits"},
		`message matches "Code\\W+ABC"`:      {"digits"},
		`message matches "^\\D+$"`:           {"class", "lower", "polish", "title", "upper"},
		`message matches "płatności: ŁÓDŹ$"`: {"polish"},
		`message matches "^\\S+ failed"`:     {"lower", "title", "upper"},
	} {
		parsed, err := query.NewQueryDSL(query.DefaultFields).Parse(expression)
		if err != nil {
			t.Errorf("%s: parse: %v", expression, err)
			continue
		}
		built, err := query.NewSQLBuilder(query.DefaultFields).Build(parsed)
		if err != nil {
			t.Errorf("%s: build: %v", expression, err)
			continue
		}
		got := searchNames(t, store, names, &LogFilter{FilterSQL: built.SQL, FilterArgs: built.Args})
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", expression, got, want)
		}
	}
}

func TestClickHouseStorage_PingWhileBusy_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	// Queries hold every connection they may use.
	for range store.config.MaxOpenConns {
		conn, err := store.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	if !Reachable(context.Background(), store) {
		t.Error("a busy storage was reported as unreachable")
	}
}
