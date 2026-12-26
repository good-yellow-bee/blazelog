package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"slices"
	"sort"
	"syscall"
	"text/tabwriter"

	"github.com/good-yellow-bee/blazelog/internal/batch"
	"github.com/good-yellow-bee/blazelog/internal/parser"
	"github.com/spf13/cobra"
)

var (
	analyzeFrom     string
	analyzeTo       string
	analyzeWorkers  int
	analyzeParser   string
	analyzeExport   string
	analyzeExportTo string
	analyzeLimit    int
)

var analyzeCmd = &cobra.Command{
	Use:   "analyze [file...]",
	Short: "Batch analyze log files",
	Long: `Analyze log files with date range filtering and parallel processing.

Supports glob patterns for analyzing multiple files at once.
Generates summary statistics with optional export to CSV or JSON.

Examples:
  # Analyze logs from January 2024
  blazelog analyze /var/log/*.log --from 2024-01-01 --to 2024-01-31

  # Analyze with JSON output
  blazelog analyze /var/log/nginx/*.log -o json

  # Parallel processing with 8 workers
  blazelog analyze /var/log/*.log --workers 8

  # Export results to CSV
  blazelog analyze /var/log/*.log --export csv --export-to report.csv

  # Specify parser type
  blazelog analyze /var/log/*.log --parser nginx

  # Analyze with verbose progress
  blazelog analyze /var/log/*.log -v`,
	Args: cobra.MinimumNArgs(1),
	RunE: runAnalyze,
}

func init() {
	rootCmd.AddCommand(analyzeCmd)
	addOutputFlag(analyzeCmd)

	analyzeCmd.Flags().StringVar(&analyzeFrom, "from", "", "filter entries after date (YYYY-MM-DD or RFC3339)")
	analyzeCmd.Flags().StringVar(&analyzeTo, "to", "", "filter entries before date (YYYY-MM-DD or RFC3339)")
	analyzeCmd.Flags().IntVar(&analyzeWorkers, "workers", 0, "number of parallel workers (0 = auto)")
	analyzeCmd.Flags().StringVarP(&analyzeParser, "parser", "p", "auto", "parser type ("+parser.Names()+", auto)")
	analyzeCmd.Flags().StringVar(&analyzeExport, "export", "", "export format (json, csv)")
	analyzeCmd.Flags().StringVar(&analyzeExportTo, "export-to", "", "export file path (default: stdout)")
	analyzeCmd.Flags().IntVarP(&analyzeLimit, "limit", "n", 0, "limit entries per file (0 = no limit)")
}

func runAnalyze(cmd *cobra.Command, args []string) error {
	// Parse date flags
	from, err := batch.ParseDateFlag(analyzeFrom)
	if err != nil {
		return fmt.Errorf("invalid --from: %w", err)
	}

	to, err := batch.ParseDateFlagEndOfDay(analyzeTo)
	if err != nil {
		return fmt.Errorf("invalid --to: %w", err)
	}

	// The identities stay valid if a log is rotated during the analysis.
	var inputs []os.FileInfo
	if analyzeExport != "" && analyzeExportTo != "" {
		for _, path := range batch.ExpandGlobs(args) {
			if info, err := os.Stat(path); err == nil {
				inputs = append(inputs, info)
			}
		}
		if err := keepInputs(analyzeExportTo, inputs); err != nil {
			return err
		}
	}

	// Create analyzer options
	opts := &batch.AnalyzerOptions{
		Workers:    analyzeWorkers,
		From:       from,
		To:         to,
		ParserType: analyzeParser,
		Verbose:    IsVerbose(),
		Limit:      analyzeLimit,
	}

	// Create context with cancellation
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()

	// Handle signals
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		PrintVerbose("Received interrupt, stopping...")
		cancel()
	}()

	// Create and run analyzer
	analyzer := batch.NewAnalyzer(opts)

	PrintVerbose("Analyzing files with %d workers...", opts.Workers)

	report, err := analyzer.Analyze(ctx, args)
	if err != nil {
		return err
	}
	interrupted := ctx.Err() != nil
	for _, warning := range report.Errors {
		fmt.Fprintln(os.Stderr, "Warning:", warning)
	}

	if err := writeReport(report, inputs); err != nil {
		return err
	}

	cmd.SilenceUsage = true
	switch {
	case interrupted:
		return errors.New("interrupted, the report is partial")
	case report.Incomplete:
		return errors.New("the report is incomplete, see the warnings")
	}
	return nil
}

// writeReport exports the report if asked to, else prints it.
func writeReport(report *batch.Report, inputs []os.FileInfo) error {
	// Handle export if requested
	if analyzeExport != "" {
		format, ok := batch.ParseExportFormat(analyzeExport)
		if !ok {
			return fmt.Errorf("invalid export format: %s (use json or csv)", analyzeExport)
		}

		var writer = os.Stdout
		if analyzeExportTo != "" {
			file, err := createExport(analyzeExportTo, inputs)
			if err != nil {
				return err
			}
			defer file.Close()
			writer = file
		}

		exporter := batch.NewExporter(format, writer)
		if err := exporter.ExportReport(report); err != nil {
			return fmt.Errorf("export: %w", err)
		}

		if analyzeExportTo != "" {
			if err := writer.Close(); err != nil {
				return fmt.Errorf("export: %w", err)
			}
			PrintVerbose("Report exported to %s", analyzeExportTo)
		}
		return nil
	}

	// Output report based on format
	outputReport(report)
	return nil
}

// createExport is os.Create that checks the opened file before emptying it.
func createExport(target string, inputs []os.FileInfo) (*os.File, error) {
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE, 0o666)
	if err != nil {
		return nil, fmt.Errorf("create export file: %w", err)
	}
	info, err := file.Stat()
	if err == nil && isInput(info, inputs) {
		err = fmt.Errorf("export file %s is one of the files to analyze", target)
	}
	if err == nil && info.Mode().IsRegular() {
		err = file.Truncate(0)
	}
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("create export file: %w", err)
	}
	return file, nil
}

func isInput(info os.FileInfo, inputs []os.FileInfo) bool {
	return slices.ContainsFunc(inputs, func(input os.FileInfo) bool { return os.SameFile(info, input) })
}

// keepInputs refuses an export target that is one of the files to analyze.
func keepInputs(target string, inputs []os.FileInfo) error {
	targetInfo, err := os.Stat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check export file: %w", err)
	}
	if isInput(targetInfo, inputs) {
		return fmt.Errorf("export file %s is one of the files to analyze", target)
	}
	return nil
}

func outputReport(report *batch.Report) {
	switch GetOutput() {
	case "json":
		outputReportJSON(report)
	case "plain":
		outputReportPlain(report)
	default:
		outputReportTable(report)
	}
}

func outputReportJSON(report *batch.Report) {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		PrintError(fmt.Sprintf("failed to marshal JSON: %v", err), false)
		return
	}
	fmt.Println(string(data))
}

func outputReportPlain(report *batch.Report) {
	s := report.Summary
	fmt.Printf("Files: %d | Entries: %d | Errors: %d | Parse Errors: %d\n",
		s.TotalFiles, s.TotalEntries, s.TotalErrors, s.ParseErrors)
	fmt.Printf("Duration: %v | Throughput: %.0f entries/sec\n",
		report.Duration.Round(1e6), s.EntriesPerSec)
}

func outputReportTable(report *batch.Report) {
	s := report.Summary

	// Header
	fmt.Println()
	fmt.Println("Batch Analysis Report")
	fmt.Println("=====================")

	// Date range
	if report.DateRange != nil {
		if report.DateRange.Filtered {
			fmt.Printf("Date Filter: %s → %s\n",
				formatDate(report.DateRange.From),
				formatDate(report.DateRange.To))
		}
		if !report.DateRange.Earliest.IsZero() {
			fmt.Printf("Actual Range: %s → %s\n",
				report.DateRange.Earliest.Format("2006-01-02 15:04:05"),
				report.DateRange.Latest.Format("2006-01-02 15:04:05"))
		}
	}

	fmt.Printf("Files: %d | Duration: %v | Throughput: %.0f entries/sec\n",
		s.TotalFiles, report.Duration.Round(1e6), s.EntriesPerSec)
	fmt.Println()

	// Summary
	fmt.Println("Summary:")
	fmt.Printf("  Total Entries:  %d\n", s.TotalEntries)
	fmt.Printf("  Total Errors:   %d\n", s.TotalErrors)
	fmt.Printf("  Parse Errors:   %d\n", s.ParseErrors)
	fmt.Println()

	// By Level
	if len(s.LevelCounts) > 0 {
		fmt.Println("By Level:")
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintf(w, "  LEVEL\tCOUNT\t%%\n")
		fmt.Fprintf(w, "  -----\t-----\t-\n")

		// Sort levels for consistent output
		levels := sortedKeys(s.LevelCounts)
		for _, level := range levels {
			count := s.LevelCounts[level]
			pct := s.LevelPercentage(level)
			fmt.Fprintf(w, "  %s\t%d\t%.1f%%\n", level, count, pct)
		}
		w.Flush()
		fmt.Println()
	}

	// By Type
	if len(s.TypeCounts) > 0 {
		fmt.Println("By Type:")
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintf(w, "  TYPE\tCOUNT\t%%\n")
		fmt.Fprintf(w, "  ----\t-----\t-\n")

		types := sortedKeys(s.TypeCounts)
		for _, typ := range types {
			count := s.TypeCounts[typ]
			pct := s.TypePercentage(typ)
			fmt.Fprintf(w, "  %s\t%d\t%.1f%%\n", typ, count, pct)
		}
		w.Flush()
		fmt.Println()
	}

	// Top Sources (show top 10)
	if len(s.SourceCounts) > 0 && IsVerbose() {
		fmt.Println("Top Sources:")
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintf(w, "  SOURCE\tCOUNT\n")
		fmt.Fprintf(w, "  ------\t-----\n")

		sources := sortedKeysByValue(s.SourceCounts)
		limit := 10
		if len(sources) < limit {
			limit = len(sources)
		}
		for i := 0; i < limit; i++ {
			src := sources[i]
			fmt.Fprintf(w, "  %s\t%d\n", src, s.SourceCounts[src])
		}
		w.Flush()
		fmt.Println()
	}
}

func formatDate(t interface{}) string {
	switch v := t.(type) {
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

func sortedKeys(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeysByValue(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return m[keys[i]] > m[keys[j]]
	})
	return keys
}
