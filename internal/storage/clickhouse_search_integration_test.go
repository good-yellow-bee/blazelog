//go:build integration

package storage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/query"
	"github.com/google/uuid"
)

func searchNames(t *testing.T, store *ClickHouseStorage, names map[string]string, filter *LogFilter) []string {
	t.Helper()
	filter.Limit = 100
	result, err := store.Logs().Query(context.Background(), filter)
	if err != nil {
		t.Errorf("query: %v", err)
		return nil
	}
	var found []string
	for _, entry := range result.Entries {
		found = append(found, names[entry.ID])
	}
	slices.Sort(found)
	return found
}

func TestClickHouseStorage_Query_PastedText_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	messages := map[string]string{
		"db":       `cannot connect to db`,
		"reversed": `to db connect cannot`,
		"path":     `read var/log/system.log failed`,
		"class":    `Magento\Framework\Exception\NoSuchEntityException: no entity`,
		"uuid":     `order 550e8400-e29b-41d4-a716-446655440000 saved`,
		"polish":   `Nie można zapisać zamówienia: błąd płatności`,
		"quotes":   `it said "hello, world" and 'bye' then left?`,
		"percent":  `disk 95% full (sda_1)`,
		"word":     `connection lost`,
		"longer":   `reconnection lost`,
		"lines":    "first line\n#0 /var/www/html/index.php(12): run()",
		"nbsp":     "total 1\u00a0234,56 zł",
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

	everyMode := map[string][]string{
		`var/log/system.log`:                    {"path"},
		`system.log`:                            {"path"},
		`Magento\Framework\Exception`:           {"class"},
		`\NoSuchEntityException: no`:            {"class"},
		`550e8400-e29b-41d4-a716-446655440000`:  {"uuid"},
		`można zapisać`:                         {"polish"},
		`błąd płatności`:                        {"polish"},
		`"hello, world"`:                        {"quotes"},
		`'bye' then left?`:                      {"quotes"},
		`95%`:                                   {"percent"},
		`%`:                                     {"percent"},
		`(sda_1)`:                               {"percent"},
		`#0 /var/www/html/index.php(12): run()`: {"lines"},
		"first line\n#0":                        {"lines"},
		"1\u00a0234,56":                         {"nbsp"},
		"total 1\u00a0234":                      {"nbsp"},
		`no such text anywhere: {[(?*+^$|)]} \d \' %`: nil,
	}
	modes := map[string]SearchMode{"token": SearchModeToken, "substring": SearchModeSubstring, "phrase": SearchModePhrase}
	for mode, searchMode := range modes {
		for text, want := range everyMode {
			got := searchNames(t, store, names, &LogFilter{MessageContains: text, SearchMode: searchMode})
			if !slices.Equal(got, want) {
				t.Errorf("%s %q: got %v, want %v", mode, text, got, want)
			}
		}
	}

	for _, tc := range []struct {
		mode SearchMode
		text string
		want []string
	}{
		{SearchModeToken, "connection", []string{"word"}},
		{SearchModeToken, "lost connection", []string{"word"}},
		{SearchModeToken, "connect cannot", []string{"db", "reversed"}},
		{SearchModeToken, "  cannot connect  ", []string{"db", "reversed"}},
		{SearchModePhrase, "  cannot connect  ", []string{"db"}},
		{SearchModePhrase, "connect cannot", []string{"reversed"}},
		{SearchModePhrase, "cannot connect", []string{"db"}},
		{SearchModePhrase, "connection", []string{"word"}},
		{SearchModePhrase, "nnection lost", nil},
		{SearchModeToken, "var/log/sys", nil},
		{SearchModeSubstring, "nnection lost", []string{"longer", "word"}},
		// No word is left out, however many there are.
		{SearchModeToken, strings.Repeat("connection ", 40) + strings.Repeat("lost ", 40) + "absent", nil},
		{SearchModeToken, "a b c d e f g h i j k l m n o p q r s t u v w x y z a1 a2 a3 a4 a5 a6 a7 connection", nil},
	} {
		got := searchNames(t, store, names, &LogFilter{MessageContains: tc.text, SearchMode: tc.mode})
		if !slices.Equal(got, tc.want) {
			t.Errorf("mode %d %q: got %v, want %v", tc.mode, tc.text, got, tc.want)
		}
	}
}

func TestClickHouseStorage_Query_Filters_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	now := time.Now()
	a := &LogRecord{
		ID: uuid.NewString(), Timestamp: now, Level: "error", Message: "a", Source: "Nginx Access", AgentID: "Ag-1",
		HTTPStatus: 502, HTTPMethod: "GET",
		Fields: map[string]any{"status": 502, "method": "GET", "flag": true, "size": 1.5, "code": "E42", "city": "Łódź"},
		Labels: map[string]string{"env": "Prod"},
	}
	b := &LogRecord{
		ID: uuid.NewString(), Timestamp: now.Add(-80 * time.Minute), Level: "error", Message: "b", Source: "shop",
		HTTPStatus: 200, HTTPMethod: "Post",
		Fields: map[string]any{"status": "200", "method": "post", "size": 10},
		Labels: map[string]string{"env": "stage"},
	}
	c := &LogRecord{
		ID: uuid.NewString(), Timestamp: now.Add(-30 * time.Hour), Level: "info", Message: "c", Source: "shop",
		HTTPStatus: 404,
	}
	names := map[string]string{a.ID: "a", b.ID: "b", c.ID: "c"}
	if err := store.Logs().InsertBatch(context.Background(), []*LogRecord{a, b, c}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	for expression, want := range map[string][]string{
		`fields.status == 502`:                        {"a"},
		`fields.status == "502"`:                      {"a"},
		`502 == fields.status`:                        {"a"},
		`fields.status != 502`:                        {"b", "c"},
		`fields.status >= 200`:                        {"a", "b"},
		`fields.status < 500`:                         {"b"},
		`fields.size > 1.4`:                           {"a", "b"},
		`fields.size * 2 > 10`:                        {"b"},
		`fields.status == http_status`:                {"a", "b"},
		`fields.status in [200, 502]`:                 {"a", "b"},
		`fields.status in ["502"]`:                    {"a"},
		`fields.status in [502, "200"]`:               {"a", "b"},
		`fields.status not in [502]`:                  {"b", "c"},
		`fields.flag == true`:                         {"a"},
		`fields.flag != true`:                         {"b", "c"},
		`fields.status contains "50"`:                 {"a"},
		`fields.method == "GET"`:                      {"a"},
		`fields.method != "GET"`:                      {"b", "c"},
		`fields.method in ["GET", "POST"]`:            {"a", "b"},
		`fields.code in ["E42"]`:                      {"a"},
		`labels.env == "Prod"`:                        {"a"},
		`labels.env != "PROD"`:                        {"b", "c"},
		`labels.env in ["PROD"]`:                      {"a"},
		`http_status in [200, 502]`:                   {"a", "b"},
		`http_status not in [200, 502]`:               {"c"},
		`http_status in 400..599`:                     {"a", "c"},
		`http_status in []`:                           nil,
		`level in ["info", nil]`:                      {"c"},
		`http_method == "get"`:                        {"a"},
		`http_method in ["GET", "POST"]`:              {"a", "b"},
		`source in ["Nginx Access"]`:                  {"a"},
		`fields.city == "Łódź"`:                       {"a"},
		`fields.city != "ŁÓDŹ"`:                       {"b", "c"},
		`fields.city in ["łódź"]`:                     {"a"},
		`fields.city contains "Łód"`:                  {"a"},
		`agent_id in ["Ag-1"]`:                        {"a"},
		`not (fields.size * 2 > 10)`:                  {"a", "c"},
		`fields.size * 2 != 20`:                       {"a", "c"},
		`-fields.size < -5`:                           {"b"},
		`timestamp > now() - duration("90m")`:         {"a", "b"},
		`timestamp > now() - duration("36h")`:         {"a", "b", "c"},
		`timestamp > now() - duration("1h30m500ms")`:  {"a", "b"},
		`level == "ERROR" and fields.status == 502`:   {"a"},
		`not (fields.status == 502) and level != "x"`: {"b", "c"},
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
		got := searchNames(t, store, names, &LogFilter{FilterExpr: expression, FilterSQL: built.SQL, FilterArgs: built.Args})
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", expression, got, want)
		}
	}
}

func TestClickHouseStorage_LogID_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()

	if _, err := store.Logs().GetByID(context.Background(), "abc"); !errors.Is(err, ErrLogID) {
		t.Errorf("err = %v, want ErrLogID", err)
	}

	entry := insertAt(t, store, time.Now())[0]
	_, err := store.Logs().GetContext(context.Background(), &ContextFilter{
		TargetID: "urn:uuid:" + entry.ID, AgentID: entry.AgentID, Timestamp: entry.Timestamp, Before: 5, After: 5,
		BeforeCursor: "2026-01-01T00:00:00Z:abc", AfterCursor: "2026-01-01T00:00:00Z:abc",
	})
	if err != nil {
		t.Errorf("context with a damaged cursor: %v", err)
	}
}

func TestClickHouseStorage_Query_BadFilters_Integration(t *testing.T) {
	store, cleanup := setupClickHouseTest(t)
	defer cleanup()
	insertAt(t, store, time.Now())

	for _, expression := range []string{
		`fields.a in fields.b`, `fields.a in [fields.b]`, `"a" in fields`, `http_status in fields.status`,
		`fields.flag`, `message matches "("`,
	} {
		parsed, err := query.NewQueryDSL(query.DefaultFields).Parse(expression)
		if err != nil {
			continue // answered with 400 by the handlers
		}
		built, err := query.NewSQLBuilder(query.DefaultFields).Build(parsed)
		if err != nil {
			continue // the same
		}
		_, err = store.Logs().Query(context.Background(), &LogFilter{FilterSQL: built.SQL, FilterArgs: built.Args})
		if err != nil && !errors.Is(err, ErrFilter) {
			t.Errorf("%s: %v, want ErrFilter", expression, err)
		}
	}
}
