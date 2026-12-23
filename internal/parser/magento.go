// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"github.com/good-yellow-bee/blazelog/internal/models"
)

// MagentoParser parses Magento logs (system.log, exception.log, debug.log).
type MagentoParser struct {
	monologParser
}

// NewMagentoParser creates a new Magento log parser.
func NewMagentoParser(opts *Options) *MagentoParser {
	return &MagentoParser{monologParser{
		BaseParser: NewBaseParser(opts),
		name:       "magento",
		logType:    models.LogTypeMagento,
		utc:        true,
		addContext: addMagentoContext,
	}}
}

func addMagentoContext(entry *models.LogEntry, context map[string]interface{}) {
	if isException, ok := context["is_exception"].(bool); ok {
		entry.SetField("is_exception", isException)
	}
	if className, ok := context["class"].(string); ok {
		entry.SetField("exception_class", className)
	}
	if file, ok := context["file"].(string); ok {
		entry.SetField("exception_file", file)
	}
	if line, ok := context["line"].(float64); ok {
		entry.SetField("exception_line", int(line))
	}
}
