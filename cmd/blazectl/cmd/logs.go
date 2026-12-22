package cmd

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/storage"
)

var (
	logsDBPath      string
	logsProjectName string
	logsProjectID   string
	logsSearchText  string
	logsForce       bool
	chAddr          string
	chDatabase      string
	chUsername      string
	chPassword      string
)

var logsCmd = &cobra.Command{
	Use:   "logs",
	Short: "Log management and erasure commands (admin)",
	Long: `Admin commands for managing stored logs in ClickHouse.

Examples:
  # Preview and erase entries matching a searched text within a project
  blazectl logs erase --project my-shop --text "jan.kowalski@example.com" --clickhouse-addr 127.0.0.1:9000`,
}

var logsEraseCmd = &cobra.Command{
	Use:   "erase",
	Short: "Delete entries matching a searched text within a project",
	Long: `Find and delete log entries matching a searched text within a project.

First displays the number of matching log entries and asks for confirmation
before deleting them from ClickHouse and updating the summary tables.

Examples:
  blazectl logs erase --project my-shop --text "user@example.com" --clickhouse-addr 127.0.0.1:9000
  blazectl logs erase --project-id <uuid> --text "order-123" --clickhouse-addr 127.0.0.1:9000 --force`,
	RunE: func(cmd *cobra.Command, args []string) error {
		text := strings.TrimSpace(logsSearchText)
		if text == "" {
			return fmt.Errorf("--text is required")
		}
		if logsProjectName == "" && logsProjectID == "" {
			return fmt.Errorf("specify --project or --project-id")
		}

		ctx := context.Background()
		projectID := logsProjectID
		projectLabel := logsProjectID

		if logsProjectName != "" {
			projectDBPath = logsDBPath
			store, err := openProjectDB()
			if err != nil {
				return err
			}
			defer store.Close()

			p, err := resolveProject(ctx, store.Projects(), logsProjectName, logsProjectID)
			if err != nil {
				return err
			}
			projectID = p.ID
			projectLabel = fmt.Sprintf("%s (%s)", p.Name, p.ID)
		}

		logStore, err := openClickHouseFromFlags()
		if err != nil {
			return err
		}
		defer logStore.Close()

		count, err := logStore.Logs().CountByProjectText(ctx, projectID, text)
		if err != nil {
			return fmt.Errorf("count matching logs: %w", err)
		}

		fmt.Printf("Found %d matching log entries in project %s.\n", count, projectLabel)
		if count == 0 {
			return nil
		}

		if !logsForce {
			if !confirmPrompt(fmt.Sprintf("Delete %d matching log entries from project %s? [y/N]: ", count, projectLabel)) {
				fmt.Println("Canceled.")
				return nil
			}
		}

		deleted, err := logStore.Logs().DeleteByProjectText(ctx, projectID, text)
		if err != nil {
			return fmt.Errorf("erase logs: %w", err)
		}

		fmt.Printf("Deleted %d matching log entries from project %s.\n", deleted, projectLabel)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(logsCmd)
	logsCmd.AddCommand(logsEraseCmd)

	logsEraseCmd.Flags().StringVar(&logsDBPath, "db", defaultDBPath, "path to SQLite database file (when using --project)")
	logsEraseCmd.Flags().StringVar(&logsProjectName, "project", "", "project name")
	logsEraseCmd.Flags().StringVar(&logsProjectID, "project-id", "", "project ID")
	logsEraseCmd.Flags().StringVar(&logsSearchText, "text", "", "text to search and erase (required)")
	logsEraseCmd.Flags().BoolVar(&logsForce, "force", false, "skip confirmation prompt")
	addClickHouseFlags(logsEraseCmd)
	_ = logsEraseCmd.MarkFlagRequired("text")
}

func addClickHouseFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&chAddr, "clickhouse-addr", os.Getenv("BLAZELOG_CLICKHOUSE_ADDR"), "ClickHouse native address (host:port, or BLAZELOG_CLICKHOUSE_ADDR)")
	cmd.Flags().StringVar(&chDatabase, "clickhouse-db", envOrDefault("BLAZELOG_CLICKHOUSE_DB", "blazelog"), "ClickHouse database name")
	cmd.Flags().StringVar(&chUsername, "clickhouse-user", envOrDefault("BLAZELOG_CLICKHOUSE_USER", "blazelog"), "ClickHouse username")
	cmd.Flags().StringVar(&chPassword, "clickhouse-password", "", "ClickHouse password (or CLICKHOUSE_PASSWORD env var)")
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func openClickHouseFromFlags() (*storage.ClickHouseStorage, error) {
	addr := strings.TrimSpace(chAddr)
	if addr == "" {
		return nil, fmt.Errorf("--clickhouse-addr (or BLAZELOG_CLICKHOUSE_ADDR) is required")
	}
	password := chPassword
	if password == "" {
		password = os.Getenv("CLICKHOUSE_PASSWORD")
	}
	store := storage.NewClickHouseStorage(&storage.ClickHouseConfig{
		Addresses:   strings.Split(addr, ","),
		Database:    chDatabase,
		Username:    chUsername,
		Password:    password,
		DialTimeout: 5 * time.Second,
		Compression: true,
	})
	if err := store.Open(); err != nil {
		return nil, fmt.Errorf("connect to clickhouse at %s: %w", addr, err)
	}
	return store, nil
}

func confirmPrompt(prompt string) bool {
	fmt.Print(prompt)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}
