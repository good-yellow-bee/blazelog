package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/security"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

var dbInitPath string

var dbCmd = &cobra.Command{
	Use:   "db",
	Short: "Database management commands",
	Long: `Commands for managing the BlazeLog SQLite database.

Examples:
  # Initialize a new encrypted database
  BLAZELOG_DB_KEY="..." blazelog db init --db /data/blazelog.db`,
}

var dbInitCmd = &cobra.Command{
	Use:   "init",
	Args:  cobra.NoArgs,
	Short: "Initialize a new encrypted SQLite database",
	Long: `Create and initialize a new encrypted SQLite database into an empty location
using BLAZELOG_DB_KEY. Refuses to overwrite an existing file or orphaned sidecar.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true

		dbKey := os.Getenv("BLAZELOG_DB_KEY")
		if problem := security.SecretProblem(dbKey, security.MinKeyLength); problem != "" {
			return fmt.Errorf("BLAZELOG_DB_KEY %s; %s", problem, security.MakeKeyHint)
		}

		store := storage.NewSQLiteStorage(dbInitPath, nil, []byte(dbKey))
		if err := store.Init(); err != nil {
			return fmt.Errorf("initialize database at %s: %w", dbInitPath, err)
		}
		if err := store.Close(); err != nil {
			return fmt.Errorf("close database at %s: %w", dbInitPath, err)
		}

		fmt.Fprintf(cmd.OutOrStdout(), "Initialized encrypted database at %s\n", dbInitPath)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(dbCmd)
	dbCmd.AddCommand(dbInitCmd)
	dbInitCmd.Flags().StringVar(&dbInitPath, "db", defaultDBPath, "path to SQLite database file")
}
