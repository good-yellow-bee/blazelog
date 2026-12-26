package cmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/good-yellow-bee/blazelog/internal/batch"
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

	// Entries are printed while the file is read: written into it, they would be
	// read again, without end.
	if writesInto(os.Stdout, file) {
		PrintError("the output goes into the file being parsed", true)
		return
	}

	// Get parser for the log type (handle auto-detection)
	var p parser.Parser
	var ok bool

	if logType == "auto" {
		// Auto-detect: read first non-empty line and detect format
		scanner := parser.NewLineScanner(file)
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
			if err := newEntryPrinter().finish(); err != nil {
				PrintError(fmt.Sprintf("failed to write output: %v", err), true)
			}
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
	printer := newEntryPrinter()
	scanner := parser.NewLineScanner(file)
	lineNum := int64(0)

	// emit prints an entry and says whether the limit allows more.
	emit := func(entry *models.LogEntry, line int64) bool {
		entry.LineNumber = line
		entry.FilePath = filePath
		printer.print(entry)
		return !printer.failed() && (parseLimit <= 0 || printer.count < parseLimit)
	}

	if isMultiLine {
		// Multiline parsing mode (for Magento logs with stack traces)
		var current batch.EntryLines
		var startLineNum int64

		// emitCurrent parses the collected lines.
		emitCurrent := func() bool {
			if current.Truncated {
				fmt.Fprintf(os.Stderr, "Warning: the entry at line %d is longer than %d MB, the rest of it is left out\n",
					startLineNum, batch.MaxEntryBytes>>20)
			}
			entry, err := multiParser.ParseMultiLine(current.Lines)
			if err != nil {
				PrintVerbose("Line %d: parse error: %v", startLineNum, err)
				return true
			}
			if current.Truncated {
				entry.SetField("truncated", true)
			}
			return emit(entry, startLineNum)
		}

		more := true
		for more && scanner.Scan() {
			lineNum++
			line := scanner.Text()

			if line == "" {
				continue
			}

			first := ""
			if len(current.Lines) > 0 {
				first = current.Lines[0]
			}
			if parser.StartsEntry(multiParser, first, line) {
				// Process previous entry if exists
				if len(current.Lines) > 0 {
					more = emitCurrent()
				}

				// Start new entry
				current.Start(line)
				startLineNum = lineNum
			} else if len(current.Lines) > 0 {
				// Continuation line (part of stack trace)
				current.Add(line)
			} else {
				PrintVerbose("Line %d: not part of an entry", lineNum)
			}
		}

		// Process last entry
		if more && len(current.Lines) > 0 {
			emitCurrent()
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
				PrintVerbose("Line %d: parse error: %v", lineNum, err)
				continue
			}

			if !emit(entry, lineNum) {
				break
			}
		}
	}

	// Entries read before a failure are still printed.
	if printer.count > 0 || scanner.Err() == nil {
		if err := printer.finish(); err != nil {
			PrintError(fmt.Sprintf("failed to write output: %v", err), true)
		}
	}

	if err := scanner.Err(); err != nil {
		PrintError(fmt.Sprintf("error reading file after line %d: %v", lineNum, err), true)
	}
}

// writesInto reports whether out is the regular file in.
func writesInto(out, in *os.File) bool {
	outInfo, outErr := out.Stat()
	inInfo, inErr := in.Stat()
	return outErr == nil && inErr == nil && inInfo.Mode().IsRegular() && os.SameFile(outInfo, inInfo)
}

// entryPrinter prints entries as they are parsed, so that they do not have to be
// held in memory. Only the table keeps its rows, with the messages cut short.
type entryPrinter struct {
	out   *bufio.Writer
	table *tabwriter.Writer
	count int
}

func newEntryPrinter() *entryPrinter {
	out := bufio.NewWriter(os.Stdout)
	return &entryPrinter{out: out, table: tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)}
}

func (p *entryPrinter) print(entry *models.LogEntry) {
	p.count++
	switch {
	case GetOutput() == "json":
		p.printJSON(entry)
	case parseShowRaw:
		fmt.Fprintln(p.out, entry.Raw)
	case GetOutput() == "plain":
		fmt.Fprintln(p.out, entry.String())
	default:
		p.printRow(entry)
	}
}

// printJSON writes one element of a list indented by two spaces.
func (p *entryPrinter) printJSON(entry *models.LogEntry) {
	data, err := json.MarshalIndent(entry, "  ", "  ")
	if err != nil {
		p.count--      // close the list of those written
		_ = p.finish() // the marshal error is the one to report
		PrintError(fmt.Sprintf("failed to marshal JSON: %v", err), true)
		return
	}
	separator := ",\n  "
	if p.count == 1 {
		separator = "[\n  "
	}
	p.out.WriteString(separator)
	p.out.Write(data)
}

func (p *entryPrinter) printRow(entry *models.LogEntry) {
	if p.count == 1 {
		// Header and separator
		if parseShowLine {
			fmt.Fprintf(p.table, "LINE\t")
		}
		fmt.Fprintf(p.table, "TIMESTAMP\tLEVEL\tMESSAGE\n")
		if parseShowLine {
			fmt.Fprintf(p.table, "----\t")
		}
		fmt.Fprintf(p.table, "---------\t-----\t-------\n")
	}

	if parseShowLine {
		fmt.Fprintf(p.table, "%d\t", entry.LineNumber)
	}

	message := entry.Message

	// Truncate message if too long
	if len(message) > 80 {
		message = message[:77] + "..."
	}

	fmt.Fprintf(p.table, "%s\t%s\t%s\n", entry.Timestamp.Format("2006-01-02 15:04:05"), entry.Level, message)
}

// failed reports whether writing the output has failed; nothing more is written then.
func (p *entryPrinter) failed() bool {
	_, err := p.out.Write(nil)
	return err != nil
}

// finish writes what follows the last entry.
func (p *entryPrinter) finish() error {
	switch {
	case GetOutput() == "json":
		// JSON stays JSON when there is nothing to show.
		if p.count == 0 {
			p.out.WriteString("[]\n")
		} else {
			p.out.WriteString("\n]\n")
		}
	case p.count == 0:
		fmt.Fprintln(p.out, "No entries parsed.")
	case !parseShowRaw && GetOutput() != "plain":
		p.table.Flush()
		fmt.Fprintf(p.out, "\nTotal entries: %d\n", p.count)
	}
	return p.out.Flush()
}
