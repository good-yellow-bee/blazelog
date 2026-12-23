package cmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/spf13/cobra"
)

var (
	parseLimit    int
	parseShowRaw  bool
	parseShowLine bool
)

var parseCmd = &cobra.Command{
	Use:   "parse [type] [file]",
	Short: "Parse log files",
	Long: `Parse log files of various formats.

Supported types:
  nginx       - Nginx access and error logs
  apache      - Apache access and error logs
  magento     - Magento system, exception, debug logs
  prestashop  - PrestaShop application logs
  shopware    - Shopware 6 logs
  wordpress   - WordPress debug.log
  woocommerce - WooCommerce logs
  php         - PHP error log and PHP-FPM output
  auto        - Auto-detect log format

Examples:
  # Parse a nginx access log
  blazelog parse nginx /var/log/nginx/access.log

  # Parse with JSON output
  blazelog parse nginx /var/log/nginx/access.log -o json

  # Parse first 10 lines only
  blazelog parse nginx /var/log/nginx/access.log --limit 10

  # Auto-detect log format
  blazelog parse auto /var/log/myapp.log`,
	Args: cobra.ExactArgs(2),
	Run:  runParse,
}

func init() {
	rootCmd.AddCommand(parseCmd)

	parseCmd.Flags().IntVarP(&parseLimit, "limit", "n", 0, "limit number of entries to parse (0 = no limit)")
	addOutputFlag(parseCmd)
	parseCmd.Flags().BoolVar(&parseShowRaw, "raw", false, "show raw log line")
	parseCmd.Flags().BoolVar(&parseShowLine, "line-numbers", true, "show line numbers")
}

func runParse(cmd *cobra.Command, args []string) {
	logType := args[0]
	filePath := args[1]

	// Open the file
	file, err := os.Open(filePath)
	if err != nil {
		PrintError(fmt.Sprintf("failed to open file: %v", err), true)
		return
	}
	defer file.Close()

	// Get parser for the log type (handle auto-detection)
	var p parser.Parser
	var ok bool

	if logType == "auto" {
		// Auto-detect: read first non-empty line and detect format
		scanner := newLineScanner(file)
		var firstLine string
		for scanner.Scan() {
			line := scanner.Text()
			if line != "" {
				firstLine = line
				break
			}
		}
		if err := scanner.Err(); err != nil {
			PrintError(fmt.Sprintf("error reading file: %v", err), true)
			return
		}
		if firstLine == "" {
			PrintError("file is empty or contains only blank lines", true)
			return
		}

		p, ok = parser.AutoDetect(firstLine)
		if !ok {
			PrintError(fmt.Sprintf("could not auto-detect log format from line: %s", firstLine), true)
			return
		}
		if IsVerbose() {
			PrintVerbose("Auto-detected format: %s", p.Name())
		}

		// Reset file to beginning for full parsing
		if _, err := file.Seek(0, 0); err != nil {
			PrintError(fmt.Sprintf("failed to reset file position: %v", err), true)
			return
		}
	} else {
		p, ok = parser.New(logType, nil)
		if !ok {
			PrintError(fmt.Sprintf("unknown log type: %s, known: %s", logType, parser.Names()), true)
			return
		}
	}

	// Check if this is a multiline parser
	multiParser, isMultiLine := p.(parser.MultiLineParser)

	// Parse the file
	entries := make([]*models.LogEntry, 0)
	scanner := newLineScanner(file)
	lineNum := int64(0)

	if isMultiLine {
		// Multiline parsing mode (for Magento logs with stack traces)
		var currentLines []string
		var startLineNum int64

		for scanner.Scan() {
			lineNum++
			line := scanner.Text()

			if line == "" {
				continue
			}

			first := ""
			if len(currentLines) > 0 {
				first = currentLines[0]
			}
			if parser.StartsEntry(multiParser, first, line) {
				// Process previous entry if exists
				if len(currentLines) > 0 {
					entry, err := multiParser.ParseMultiLine(currentLines)
					if err != nil {
						if IsVerbose() {
							PrintVerbose("Line %d: parse error: %v", startLineNum, err)
						}
					} else {
						entry.LineNumber = startLineNum
						entry.FilePath = filePath
						entries = append(entries, entry)

						if parseLimit > 0 && len(entries) >= parseLimit {
							break
						}
					}
				}

				// Start new entry
				currentLines = []string{line}
				startLineNum = lineNum
			} else if len(currentLines) > 0 {
				// Continuation line (part of stack trace)
				currentLines = append(currentLines, line)
			} else if IsVerbose() {
				PrintVerbose("Line %d: not part of an entry", lineNum)
			}
		}

		// Process last entry
		if len(currentLines) > 0 && (parseLimit == 0 || len(entries) < parseLimit) {
			entry, err := multiParser.ParseMultiLine(currentLines)
			if err != nil {
				if IsVerbose() {
					PrintVerbose("Line %d: parse error: %v", startLineNum, err)
				}
			} else {
				entry.LineNumber = startLineNum
				entry.FilePath = filePath
				entries = append(entries, entry)
			}
		}
	} else {
		// Single-line parsing mode (default)
		for scanner.Scan() {
			lineNum++
			line := scanner.Text()

			if line == "" {
				continue
			}

			entry, err := p.Parse(line)
			if err != nil {
				if IsVerbose() {
					PrintVerbose("Line %d: parse error: %v", lineNum, err)
				}
				continue
			}

			entry.LineNumber = lineNum
			entry.FilePath = filePath
			entries = append(entries, entry)

			if parseLimit > 0 && len(entries) >= parseLimit {
				break
			}
		}
	}

	// Entries read before a failure are still printed.
	if len(entries) > 0 || scanner.Err() == nil {
		outputEntries(entries)
	}

	if err := scanner.Err(); err != nil {
		PrintError(fmt.Sprintf("error reading file after line %d: %v", lineNum, err), true)
	}
}

const maxParseLine = 16 << 20

func newLineScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxParseLine)
	return scanner
}

func outputEntries(entries []*models.LogEntry) {
	if len(entries) == 0 {
		fmt.Println("No entries parsed.")
		return
	}

	switch {
	case GetOutput() == "json":
		outputJSON(entries)
	case parseShowRaw || GetOutput() == "plain":
		outputPlain(entries)
	default:
		outputTable(entries)
	}
}

func outputJSON(entries []*models.LogEntry) {
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		PrintError(fmt.Sprintf("failed to marshal JSON: %v", err), true)
		return
	}
	fmt.Println(string(data))
}

func outputPlain(entries []*models.LogEntry) {
	for _, entry := range entries {
		if parseShowRaw {
			fmt.Println(entry.Raw)
			continue
		}
		fmt.Println(entry.String())
	}
}

func outputTable(entries []*models.LogEntry) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

	// Header
	if parseShowLine {
		fmt.Fprintf(w, "LINE\t")
	}
	fmt.Fprintf(w, "TIMESTAMP\tLEVEL\tMESSAGE\n")

	// Separator
	if parseShowLine {
		fmt.Fprintf(w, "----\t")
	}
	fmt.Fprintf(w, "---------\t-----\t-------\n")

	// Entries
	for _, entry := range entries {
		if parseShowLine {
			fmt.Fprintf(w, "%d\t", entry.LineNumber)
		}

		timestamp := entry.Timestamp.Format("2006-01-02 15:04:05")
		level := string(entry.Level)
		message := entry.Message

		// Truncate message if too long
		if len(message) > 80 {
			message = message[:77] + "..."
		}

		fmt.Fprintf(w, "%s\t%s\t%s\n", timestamp, level, message)
	}

	w.Flush()

	// Summary
	fmt.Printf("\nTotal entries: %d\n", len(entries))
}
