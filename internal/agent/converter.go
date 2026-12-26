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
	"google.golang.org/protobuf/encoding/protowire"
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
	if year := timestamp.Year(); year < 1970 || year > 2105 {
		timestamp = time.Now() // missing, or one the database cannot hold
	}
	protoEntry := &blazelogv1.LogEntry{
		Timestamp:  timestamppb.New(timestamp),
		Level:      ToProtoLogLevel(entry.Level),
		Message:    fitText(entry.Message, maxMessageBytes),
		Source:     fitText(entry.Source, maxMessageBytes),
		Type:       ToProtoLogType(entry.Type),
		Raw:        fitText(entry.Raw, maxRawBytes),
		LineNumber: entry.LineNumber,
		FilePath:   fitText(entry.FilePath, maxMessageBytes),
	}

	if len(entry.Labels) > 0 {
		protoEntry.Labels = make(map[string]string, len(entry.Labels))
		for k, v := range entry.Labels {
			protoEntry.Labels[fitText(k, maxMessageBytes)] = fitText(v, maxMessageBytes)
		}
	}

	if len(entry.Fields) > 0 {
		protoEntry.Fields = &structpb.Struct{Fields: make(map[string]*structpb.Value, len(entry.Fields))}
		for k, v := range entry.Fields {
			value, err := structpb.NewValue(fitValue(v))
			if err != nil {
				log.Printf("[agent] warning: left out field %q of an entry from %s: %v", k, entry.Source, err)
				continue
			}
			protoEntry.Fields.Fields[fitText(k, maxMessageBytes)] = value
		}
	}

	return protoEntry
}

// marshalEntry encodes an entry, without its fields if they make it too large or
// nest it too deeply.
func marshalEntry(entry *blazelogv1.LogEntry) ([]byte, error) {
	data, err := proto.Marshal(entry)
	if err != nil {
		return nil, err
	}
	if len(data) > maxEntryBytes && entry.Fields != nil {
		log.Printf("[agent] warning: left out the fields of an entry from %s, its %d bytes are over the limit of %d", entry.Source, len(data), maxEntryBytes)
		entry.Fields = nil
		return proto.Marshal(entry)
	}
	return fitDepth(data), nil
}

// maxEntryDepth bounds the nesting of an encoded entry: about 1000 objects or 1500
// arrays. The server decodes at most 10000 levels and ends the stream above that.
const maxEntryDepth = 3000

var fieldsNumber = (&blazelogv1.LogEntry{}).ProtoReflect().Descriptor().Fields().ByName("fields").Number()

// fitDepth returns an encoded entry without its fields if they are nested too deeply,
// with everything else as it was.
func fitDepth(data []byte) []byte {
	// A level takes at least two bytes, so a short entry is not looked into.
	if len(data) < 2*maxEntryDepth {
		return data
	}
	kept := make([]byte, 0, len(data))
	for rest := data; len(rest) > 0; {
		number, _, n := protowire.ConsumeField(rest)
		if n < 0 {
			return data // not an entry: the server says what is wrong with it
		}
		if number != fieldsNumber {
			kept = append(kept, rest[:n]...)
		}
		rest = rest[n:]
	}
	if len(data)-len(kept) < 2*maxEntryDepth {
		return data // long texts, small fields
	}
	entry := &blazelogv1.LogEntry{}
	cause := proto.UnmarshalOptions{RecursionLimit: maxEntryDepth}.Unmarshal(data, entry)
	if cause == nil {
		return data
	}
	if err := proto.Unmarshal(kept, entry); err != nil {
		return data
	}
	log.Printf("[agent] warning: left out the fields of an entry from %s: %v", entry.Source, cause)
	return kept
}

// The server cuts message and raw to these lengths. Together with the limit on
// an entry they keep it well under the size of a gRPC message.
const (
	maxMessageBytes = 64 * 1024
	maxRawBytes     = 128 * 1024
	maxEntryBytes   = 1024 * 1024
)

// fitText makes text fit for protobuf, which takes only valid UTF-8, and cuts it
// at a character to at most limit bytes.
func fitText(text string, limit int) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) <= limit {
		return text
	}
	for !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// fitValue applies fitText to all texts in a field value.
func fitValue(value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return fitText(v, maxMessageBytes)
	case []interface{}:
		out := make([]interface{}, len(v))
		for i := range v {
			out[i] = fitValue(v[i])
		}
		return out
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for k := range v {
			out[fitText(k, maxMessageBytes)] = fitValue(v[k])
		}
		return out
	default:
		return value
	}
}

// entryNamespace is the UUID namespace of entry IDs. Changing it would make an
// entry that is read again look new.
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
	case models.LogTypeShopware:
		return blazelogv1.LogType_LOG_TYPE_SHOPWARE
	case models.LogTypePHP:
		return blazelogv1.LogType_LOG_TYPE_PHP
	case models.LogTypeWooCommerce:
		return blazelogv1.LogType_LOG_TYPE_WOOCOMMERCE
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
