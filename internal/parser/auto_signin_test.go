package parser

import (
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

func TestAutoMasksTheSignInNameOfAJSONRecordOverLines(t *testing.T) {
	record, err := NewCustomParser(&CustomParserConfig{Name: "own", JSONMode: true, MessageField: "msg"}, DefaultParserOptions())
	if err != nil {
		t.Fatal(err)
	}
	text := "{\n\"msg\": \"hi\",\n\"remote_user\": \"jsmith\"\n}"
	entry := &models.LogEntry{Raw: text, Message: "{", Fields: map[string]any{
		"stack_trace": strings.TrimPrefix(text, "{\n"),
	}}
	(&autoParser{parsers: []Parser{record}}).MaskSignIn(entry, text, "[name]")
	if strings.Contains(entry.Raw, "jsmith") || strings.Contains(entry.Fields["stack_trace"].(string), "jsmith") {
		t.Errorf("raw %q, fields %v", entry.Raw, entry.Fields)
	}
}
