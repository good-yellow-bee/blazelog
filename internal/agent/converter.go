// Package agent provides the BlazeLog agent implementation.
package agent

import (
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/position"
	blazelogv1 "github.com/good-yellow-bee/blazelog/internal/proto/blazelog/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ToProtoLogEntry converts a models.LogEntry to a protobuf LogEntry.
func ToProtoLogEntry(entry *models.LogEntry) *blazelogv1.LogEntry {
	if entry == nil {
		return nil
	}

	timestamp := entry.Timestamp
	if timestamp.IsZero() {
		timestamp = time.Now()
	}
	protoEntry := &blazelogv1.LogEntry{
		Timestamp:  timestamppb.New(timestamp),
		Level:      ToProtoLogLevel(entry.Level),
		Message:    limitProtoText(entry.Message, maxMessageBytes),
		Source:     limitProtoText(entry.Source, maxMessageBytes),
		Type:       ToProtoLogType(entry.Type),
		Raw:        limitProtoText(entry.Raw, maxRawBytes),
		LineNumber: entry.LineNumber,
		FilePath:   limitProtoText(entry.FilePath, maxMessageBytes),
	}

	if len(entry.Labels) > 0 {
		protoEntry.Labels = make(map[string]string, len(entry.Labels))
		for k, v := range entry.Labels {
			protoEntry.Labels[limitProtoText(k, maxMessageBytes)] = limitProtoText(v, maxMessageBytes)
		}
	}

	if len(entry.Fields) > 0 {
		protoEntry.Fields = &structpb.Struct{Fields: make(map[string]*structpb.Value, len(entry.Fields))}
		for k, v := range entry.Fields {
			value, err := structpb.NewValue(limitValue(v))
			if err != nil {
				log.Printf("[agent] warning: left out field %q of an entry from %s: %v", k, entry.Source, err)
				continue
			}
			protoEntry.Fields.Fields[limitProtoText(k, maxMessageBytes)] = value
		}
		if size := proto.Size(protoEntry.Fields); size > maxFieldsBytes {
			log.Printf("[agent] warning: left out the fields of an entry from %s, %d bytes are over the limit of %d", entry.Source, size, maxFieldsBytes)
			protoEntry.Fields = nil
		}
	}

	return protoEntry
}

// The server cuts message and raw to these lengths. Together with the limit on
// fields they keep every entry well under the size of a gRPC message.
const (
	maxMessageBytes = 64 * 1024
	maxRawBytes     = 128 * 1024
	maxFieldsBytes  = 1024 * 1024
)

// limitProtoText makes text fit for protobuf, which takes only valid UTF-8, and cuts it
// at a character to at most limit bytes.
func limitProtoText(text string, limit int) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) <= limit {
		return text
	}
	for !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// limitValue applies limitProtoText to all texts in a field value.
func limitValue(value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return limitProtoText(v, maxMessageBytes)
	case []interface{}:
		out := make([]interface{}, len(v))
		for i := range v {
			out[i] = limitValue(v[i])
		}
		return out
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for k := range v {
			out[limitProtoText(k, maxMessageBytes)] = limitValue(v[k])
		}
		return out
	default:
		return value
	}
}

// entryNamespace is the UUID namespace of entry IDs. Changing it would make a
// resent entry look new.
var entryNamespace = uuid.MustParse("5f0f2f0e-3a55-4c52-9d0c-0f6f3b7c1c1a")

// entryID returns the ID of the entry that ends at pos: the same one each time the
// agent reads it.
func entryID(agentID string, pos *position.Position) string {
	if pos == nil {
		return uuid.NewString()
	}
	return uuid.NewSHA1(entryNamespace, []byte(agentID+"\x00"+pos.Key())).String()
}

// ToProtoLogLevel converts a models.LogLevel to a protobuf LogLevel.
func ToProtoLogLevel(level models.LogLevel) blazelogv1.LogLevel {
	switch level {
	case models.LevelDebug:
		return blazelogv1.LogLevel_LOG_LEVEL_DEBUG
	case models.LevelInfo:
		return blazelogv1.LogLevel_LOG_LEVEL_INFO
	case models.LevelWarning:
		return blazelogv1.LogLevel_LOG_LEVEL_WARNING
	case models.LevelError:
		return blazelogv1.LogLevel_LOG_LEVEL_ERROR
	case models.LevelFatal:
		return blazelogv1.LogLevel_LOG_LEVEL_FATAL
	default:
		return blazelogv1.LogLevel_LOG_LEVEL_UNSPECIFIED
	}
}

// ToProtoLogType converts a models.LogType to a protobuf LogType.
func ToProtoLogType(logType models.LogType) blazelogv1.LogType {
	switch logType {
	case models.LogTypeNginx:
		return blazelogv1.LogType_LOG_TYPE_NGINX
	case models.LogTypeApache:
		return blazelogv1.LogType_LOG_TYPE_APACHE
	case models.LogTypeMagento:
		return blazelogv1.LogType_LOG_TYPE_MAGENTO
	case models.LogTypePrestaShop:
		return blazelogv1.LogType_LOG_TYPE_PRESTASHOP
	case models.LogTypeWordPress:
		return blazelogv1.LogType_LOG_TYPE_WORDPRESS
	default:
		return blazelogv1.LogType_LOG_TYPE_UNSPECIFIED
	}
}

// ToProtoLogSource converts a SourceConfig to a protobuf LogSource.
// Note: LogSource.Type is a string field in the proto, not an enum.
func ToProtoLogSource(name, path, sourceType string, follow bool) *blazelogv1.LogSource {
	return &blazelogv1.LogSource{
		Name:   name,
		Path:   path,
		Type:   sourceType,
		Follow: follow,
	}
}
