// Package parser provides log parsing functionality for various log formats.
package parser

import (
	"context"
	"html"
	"regexp"
	"strconv"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

// PrestaShopParser parses PrestaShop logs: prod.log and dev.log, written by Monolog, and
// <YYYYMMDD>_exception.log, written by PrestaShop itself.
type PrestaShopParser struct {
	monologParser
}

const prestashopFileTimeFormat = "2006/01/02 - 15:04:05"

var (
	// *ERROR* \tv8.2.9\t2026/12/22 - 20:54:52: message at line 2 in file x.php
	prestashopFileRegex = regexp.MustCompile(`^\*(\w+)\* \s*(?:v(\S+)\s+)?(\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2}): (.*)$`)
	prestashopFilePlace = regexp.MustCompile(` at line (\d+) in file (.+)$`)
)

// NewPrestaShopParser creates a new PrestaShop log parser.
func NewPrestaShopParser(opts *Options) *PrestaShopParser {
	return &PrestaShopParser{monologParser{
		BaseParser: NewBaseParser(opts),
		name:       "prestashop",
		logType:    models.LogTypePrestaShop,
		addContext: addPrestaShopContext,
	}}
}

func addPrestaShopContext(entry *models.LogEntry, context map[string]interface{}) {
	if exception, ok := context["exception"]; ok {
		entry.SetField("is_exception", true)
		if details, ok := exception.(map[string]interface{}); ok {
			if class, ok := details["class"].(string); ok {
				entry.SetField("exception_class", class)
			}
			if file, ok := details["file"].(string); ok {
				entry.SetField("exception_file", file)
			}
			if line, ok := details["line"].(float64); ok {
				entry.SetField("exception_line", int(line))
			}
		}
	}
	if uri, ok := context["uri"].(string); ok {
		entry.SetField("uri", uri)
	}
	if method, ok := context["method"].(string); ok {
		entry.SetField("method", method)
	}
}

// Parse parses a single PrestaShop log line.
func (p *PrestaShopParser) Parse(line string) (*models.LogEntry, error) {
	return p.ParseWithContext(context.Background(), line)
}

// ParseWithContext parses a single PrestaShop log line with context support.
func (p *PrestaShopParser) ParseWithContext(ctx context.Context, line string) (*models.LogEntry, error) {
	if strings.HasPrefix(line, "*") {
		return p.parseExceptionFile([]string{line})
	}
	return p.monologParser.ParseWithContext(ctx, line)
}

// ParseMultiLine parses the lines of one entry.
func (p *PrestaShopParser) ParseMultiLine(lines []string) (*models.LogEntry, error) {
	if len(lines) > 0 && strings.HasPrefix(lines[0], "*") {
		return p.parseExceptionFile(lines)
	}
	return p.monologParser.ParseMultiLine(lines)
}

// parseExceptionFile parses an entry of <YYYYMMDD>_exception.log.
func (p *PrestaShopParser) parseExceptionFile(lines []string) (*models.LogEntry, error) {
	m := prestashopFileRegex.FindStringSubmatch(lines[0])
	if m == nil {
		return nil, ErrInvalidFormat
	}
	timestamp, err := p.parseLocal(prestashopFileTimeFormat, m[3])
	if err != nil {
		return nil, err
	}

	entry := models.NewLogEntry()
	entry.Type = p.logType
	entry.Timestamp = timestamp
	entry.Level = psrLevel(m[1])
	entry.SetField("prestashop_level", m[1])
	if m[2] != "" {
		entry.SetField("prestashop_version", m[2])
	}
	// The text is written for HTML, with ó as &oacute;
	entry.Message = html.UnescapeString(m[4])
	setTrace(entry, strings.Split(html.UnescapeString(strings.Join(lines, "\n")), "\n")[1:])
	last := lines[len(lines)-1]
	if place := prestashopFilePlace.FindStringSubmatch(last); place != nil {
		number, _ := strconv.Atoi(place[1])
		entry.SetField("exception_file", place[2])
		entry.SetField("exception_line", number)
	}

	p.ApplyOptions(entry, strings.Join(lines, "\n"))
	return entry, nil
}

// CanParse returns true if the line looks like a PrestaShop log.
func (p *PrestaShopParser) CanParse(line string) bool {
	return p.monologParser.CanParse(line) || prestashopFileRegex.MatchString(line)
}

// IsStartOfEntry returns true if the line is the start of a new log entry.
func (p *PrestaShopParser) IsStartOfEntry(line string) bool {
	return p.monologParser.IsStartOfEntry(line) || prestashopFileRegex.MatchString(line)
}
