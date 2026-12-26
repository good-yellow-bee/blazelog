package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/agent/buffer"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/privacy"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"google.golang.org/protobuf/proto"
)

func nested(open, closing string, levels int) string {
	return `{"data":` + strings.Repeat(open, levels) + "0" + strings.Repeat(closing, levels) + "}"
}

func deepEntry(t *testing.T, message, doc string) *blazelogv1.LogEntry {
	t.Helper()
	e := models.NewLogEntry()
	if err := json.Unmarshal([]byte(doc), &e.Fields); err != nil {
		t.Fatal(err)
	}
	e.Message, e.Raw = message, doc
	maskEntry(privacy.Default(), e, 0)
	entry := ToProtoLogEntry(e)
	entry.Id = message
	return entry
}

func TestMaskedDepthRoundTrip(t *testing.T) {
	for name, c := range map[string]struct {
		doc  string
		kept bool
	}{
		"500 arrays":   {nested("[", "]", 500), true},
		"500 objects":  {nested(`{"a":`, "}", 500), true},
		"4990 arrays":  {nested("[", "]", 4990), false},
		"5000 arrays":  {nested("[", "]", 5000), false},
		"6000 arrays":  {nested("[", "]", 6000), false},
		"3332 objects": {nested(`{"a":`, "}", 3332), false},
		"6000 objects": {nested(`{"a":`, "}", 6000), false},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := marshalEntry(deepEntry(t, name, c.doc))
			if err != nil {
				t.Fatal(err)
			}
			batch := &blazelogv1.LogBatch{}
			if err := proto.Unmarshal(entriesField([][]byte{data}), batch); err != nil {
				t.Fatal(err)
			}
			got := batch.Entries[0]
			if (got.Fields != nil) != c.kept {
				t.Errorf("fields kept: %v, want %v", got.Fields != nil, c.kept)
			}
			if got.Id != name || got.Message != name || got.Raw == "" {
				t.Errorf("entry lost its text: id %q, message %q", got.Id, got.Message)
			}
		})
	}
}

func TestAgent_SendsAnEntryStoredTooDeep(t *testing.T) {
	server := newStoreServer()
	addr, _ := server.serve(t, "127.0.0.1:0")
	a := newTestAgent(t, addr)
	var records [][]byte
	for _, entry := range []*blazelogv1.LogEntry{
		{Id: "before", Message: "before"},
		deepEntry(t, "deep", nested("[", "]", 6000)),
		{Id: "after", Message: "after"},
	} {
		record, err := proto.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	queue, err := buffer.NewDiskBuffer(buffer.Config{Dir: a.cfg.BufferDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Write(records, nil); err != nil {
		t.Fatal(err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	eventually(t, "all are stored", func() bool { return server.count() == 3 && a.BufferLen() == 0 })
	server.mu.Lock()
	defer server.mu.Unlock()
	if server.ids["deep"] != "deep" {
		t.Errorf("ID %q", server.ids["deep"])
	}
}
