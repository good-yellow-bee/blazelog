// Package cmd contains the CLI commands for blazelog.
package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var (
	// Used for flags
	verbose bool
	output  outputFormat
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "blazelog",
	Short: "BlazeLog - Universal Log Analyzer",
	Long: `BlazeLog collects and analyzes log files. This command reads log files on this
machine and manages the users, projects and agents of a BlazeLog server.

Supported log formats:
  - Nginx (access and error logs)
  - Apache (access and error logs)
  - Magento (system, exception, debug logs)
  - PrestaShop (application logs)
  - WordPress (debug.log) and WooCommerce
  - Shopware
  - PHP (error log, PHP-FPM)

Examples:
  # Parse a nginx log file
  blazelog parse nginx /var/log/nginx/access.log

  # Print new lines of a log file
  blazelog tail /var/log/nginx/error.log

  # Auto-detect log format
  blazelog parse auto /var/log/myapp.log`,
	// Run when no subcommand is specified
	Run: func(cmd *cobra.Command, args []string) {
		// Show help by default
		cmd.Help()
	},
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() error {
	return rootCmd.Execute()
}

func init() {
	// Global flags
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "verbose output")
}

// addOutputFlag gives --output to a command that uses it.
func addOutputFlag(cmd *cobra.Command) {
	output = "table"
	cmd.Flags().VarP(&output, "output", "o", "output format (table, json, plain)")
}

// outputFormat is a flag value that refuses formats no command prints.
type outputFormat string

func (f *outputFormat) String() string { return string(*f) }

func (f *outputFormat) Type() string { return "string" }

func (f *outputFormat) Set(value string) error {
	switch value {
	case "table", "json", "plain":
		*f = outputFormat(value)
		return nil
	}
	return errors.New("want table, json or plain")
}

// IsVerbose returns whether verbose mode is enabled.
func IsVerbose() bool {
	return verbose
}

// GetOutput returns the output format.
func GetOutput() string {
	return string(output)
}

// PrintError prints an error message and exits if fatal is true.
func PrintError(msg string, fatal bool) {
	fmt.Fprintln(os.Stderr, "Error:", msg)
	if fatal {
		os.Exit(1)
	}
}

// PrintVerbose prints a message only if verbose mode is enabled.
func PrintVerbose(format string, args ...interface{}) {
	if verbose {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
	}
}
