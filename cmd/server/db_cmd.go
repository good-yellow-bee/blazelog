package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/dbcmd"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

func init() {
	rootCmd.AddCommand(newServerDBCmd())
}

func resolveServerDBPath(override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return override, nil
	}
	cfg, _, err := loadServerConfig()
	if err != nil {
		return "", err
	}
	return cfg.Database.Path, nil
}

func serverEnvBytes(name string) []byte {
	v := os.Getenv(name)
	if v == "" {
		return nil
	}
	return []byte(v)
}

func zeroKeySlices(slices ...[]byte) {
	for _, b := range slices {
		clear(b)
	}
}

func printServerDBSummary(w io.Writer, title string, res *storage.OperationResult) {
	fmt.Fprintf(w, "%s\n", title)
	if res.OpID != "" {
		fmt.Fprintf(w, "  operation_id:   %s\n", res.OpID)
	}
	if res.DBPath != "" {
		fmt.Fprintf(w, "  database:       %s\n", res.DBPath)
	}
	if res.BackupDir != "" {
		fmt.Fprintf(w, "  backup_dir:     %s (encrypted=%v; retain 30 days, remove manually)\n", res.BackupDir, res.BackupEncrypted)
	}
	if res.TargetDir != "" {
		fmt.Fprintf(w, "  target_dir:     %s\n", res.TargetDir)
	}
	fmt.Fprintf(w, "  schema_version: %d\n", res.SchemaVersion)
	fmt.Fprintf(w, "  logical_digest: %s\n", res.LogicalDigest)
	fmt.Fprintf(w, "  ssh_creds_ok:   %d\n", res.SSHCredentialsChecked)
	if len(res.TableCounts) > 0 {
		tables := make([]string, 0, len(res.TableCounts))
		for t := range res.TableCounts {
			tables = append(tables, t)
		}
		sort.Strings(tables)
		parts := make([]string, 0, len(tables))
		for _, t := range tables {
			parts = append(parts, fmt.Sprintf("%s=%d", t, res.TableCounts[t]))
		}
		fmt.Fprintf(w, "  row_counts:     %s\n", strings.Join(parts, ", "))
	}
	if len(res.FKViolationCounts) > 0 {
		edges := make([]string, 0, len(res.FKViolationCounts))
		for e := range res.FKViolationCounts {
			edges = append(edges, e)
		}
		sort.Strings(edges)
		parts := make([]string, 0, len(edges))
		for _, e := range edges {
			parts = append(parts, fmt.Sprintf("%s=%d", e, res.FKViolationCounts[e]))
		}
		fmt.Fprintf(w, "  existing_fk_orphans: %s\n", strings.Join(parts, ", "))
	}
	if res.Duration > 0 {
		fmt.Fprintf(w, "  duration:       %s\n", res.Duration.Round(1e6))
	}
}

func newServerDBCmd() *cobra.Command {
	dbCmd := &cobra.Command{
		Use:   "db",
		Short: "Offline SQLite database conversion, key rotation, recovery, and verification",
	}

	dbCmd.AddCommand(
		newServerDBConvertCmd(),
		newServerDBRotateKeyCmd(),
		newServerDBResumeCmd(),
		newServerDBAbortCmd(),
		newServerDBRollbackCmd(),
		newServerDBVerifyCmd(),
	)
	dbcmd.AddInstallationCommands(dbCmd)
	return dbCmd
}

func newServerDBConvertCmd() *cobra.Command {
	var (
		dbPath                 string
		backupDir              string
		workDir                string
		stateFile              string
		keyID                  string
		unencryptedBackup      bool
		allowExistingFKOrphans bool
	)
	cmd := &cobra.Command{
		Use:   "convert",
		Args:  cobra.NoArgs,
		Short: "Convert an existing unencrypted SQLite database to encrypted SQLCipher 4 format offline",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			resolvedPath, err := resolveServerDBPath(dbPath)
			if err != nil {
				return err
			}
			newKey := serverEnvBytes("BLAZELOG_DB_KEY")
			backupKey := serverEnvBytes("BLAZELOG_BACKUP_KEY")
			masterKey := serverEnvBytes("BLAZELOG_MASTER_KEY")
			defer zeroKeySlices(newKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.ConvertDatabase(ctx, &storage.ConvertOptions{
				DBPath:                 resolvedPath,
				BackupDir:              backupDir,
				WorkDir:                workDir,
				StateFile:              stateFile,
				KeyID:                  keyID,
				NewDBKey:               newKey,
				BackupKey:              backupKey,
				MasterKey:              masterKey,
				UnencryptedBackup:      unencryptedBackup,
				AllowExistingFKOrphans: allowExistingFKOrphans,
				Warnf: func(format string, a ...any) {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: "+format+"\n", a...)
				},
			})
			if errors.Is(err, storage.ErrDatabaseAlreadyEncrypted) {
				target := resolvedPath
				if res != nil && res.DBPath != "" {
					target = res.DBPath
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Database at %s is already encrypted with the provided BLAZELOG_DB_KEY; no conversion performed.\n", target)
				return nil
			}
			if err != nil {
				return err
			}
			printServerDBSummary(cmd.OutOrStdout(), "Database converted and verified successfully.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", "", "path to SQLite database file (defaults to database.path from server config)")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "empty directory for the verified cold backup (required)")
	cmd.Flags().StringVar(&workDir, "work-dir", "", "base directory for the temporary recovery workspace")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path for the durable operation record, on storage that survives a reboot")
	cmd.Flags().StringVar(&keyID, "key-id", "", "non-secret identifier for the new database key version")
	cmd.Flags().BoolVar(&unencryptedBackup, "unencrypted-backup", false, "store cold backup unencrypted (use only on an independently encrypted backup volume)")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "preserve pre-existing BlazeLog foreign key orphan rows verified identical in target")
	return cmd
}

func newServerDBRotateKeyCmd() *cobra.Command {
	var (
		dbPath                 string
		backupDir              string
		workDir                string
		stateFile              string
		oldKeyID               string
		newKeyID               string
		unencryptedBackup      bool
		allowExistingFKOrphans bool
	)
	cmd := &cobra.Command{
		Use:   "rotate-key",
		Args:  cobra.NoArgs,
		Short: "Rotate the encryption key of an encrypted SQLite database offline",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			resolvedPath, err := resolveServerDBPath(dbPath)
			if err != nil {
				return err
			}
			oldKey := serverEnvBytes("BLAZELOG_OLD_DB_KEY")
			newKey := serverEnvBytes("BLAZELOG_DB_KEY")
			backupKey := serverEnvBytes("BLAZELOG_BACKUP_KEY")
			masterKey := serverEnvBytes("BLAZELOG_MASTER_KEY")
			defer zeroKeySlices(oldKey, newKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.RotateDatabaseKey(ctx, &storage.RotateKeyOptions{
				DBPath:                 resolvedPath,
				BackupDir:              backupDir,
				WorkDir:                workDir,
				StateFile:              stateFile,
				OldKeyID:               oldKeyID,
				NewKeyID:               newKeyID,
				OldDBKey:               oldKey,
				NewDBKey:               newKey,
				BackupKey:              backupKey,
				MasterKey:              masterKey,
				UnencryptedBackup:      unencryptedBackup,
				AllowExistingFKOrphans: allowExistingFKOrphans,
				Warnf: func(format string, a ...any) {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: "+format+"\n", a...)
				},
			})
			if err != nil {
				return err
			}
			printServerDBSummary(cmd.OutOrStdout(), "Database encryption key rotated and verified successfully.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", "", "path to SQLite database file (defaults to database.path from server config)")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "empty directory for the verified cold backup (required)")
	cmd.Flags().StringVar(&workDir, "work-dir", "", "base directory for the temporary recovery workspace")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path for the durable operation record, on storage that survives a reboot")
	cmd.Flags().StringVar(&oldKeyID, "old-key-id", "", "non-secret identifier for the previous database key version")
	cmd.Flags().StringVar(&newKeyID, "key-id", "", "non-secret identifier for the new database key version")
	cmd.Flags().BoolVar(&unencryptedBackup, "unencrypted-backup", false, "store cold backup unencrypted (use only on an independently encrypted backup volume)")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "preserve pre-existing BlazeLog foreign key orphan rows verified identical in target")
	return cmd
}

func newServerDBResumeCmd() *cobra.Command {
	var (
		dbPath    string
		stateFile string
	)
	cmd := &cobra.Command{
		Use:   "resume",
		Args:  cobra.NoArgs,
		Short: "Explicitly resume an interrupted offline convert or rotate-key operation",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			resolvedPath, err := resolveServerDBPath(dbPath)
			if err != nil {
				return err
			}
			oldKey := serverEnvBytes("BLAZELOG_OLD_DB_KEY")
			newKey := serverEnvBytes("BLAZELOG_DB_KEY")
			backupKey := serverEnvBytes("BLAZELOG_BACKUP_KEY")
			masterKey := serverEnvBytes("BLAZELOG_MASTER_KEY")
			defer zeroKeySlices(oldKey, newKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.ResumeDatabaseOperation(ctx, &storage.ResumeOptions{
				DBPath:    resolvedPath,
				StateFile: stateFile,
				OldDBKey:  oldKey,
				NewDBKey:  newKey,
				BackupKey: backupKey,
				MasterKey: masterKey,
				Warnf: func(format string, a ...any) {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: "+format+"\n", a...)
				},
			})
			if err != nil {
				return err
			}
			printServerDBSummary(cmd.OutOrStdout(), "Interrupted database operation resumed and verified successfully.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", "", "path to SQLite database file (defaults to database.path from server config)")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path of the durable operation record")
	return cmd
}

func newServerDBAbortCmd() *cobra.Command {
	var (
		dbPath    string
		stateFile string
	)
	cmd := &cobra.Command{
		Use:   "abort",
		Args:  cobra.NoArgs,
		Short: "Safely abort an operation interrupted before atomic swap",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			resolvedPath, err := resolveServerDBPath(dbPath)
			if err != nil {
				return err
			}
			oldKey := serverEnvBytes("BLAZELOG_OLD_DB_KEY")
			defer zeroKeySlices(oldKey)

			if err := storage.AbortDatabaseOperation(cmd.Context(), storage.AbortOptions{
				DBPath:    resolvedPath,
				StateFile: stateFile,
				OldDBKey:  oldKey,
			}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Aborted pre-swap operation and cleared maintenance marker for %s.\n", resolvedPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", "", "path to SQLite database file (defaults to database.path from server config)")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path of the durable operation record")
	return cmd
}

func newServerDBRollbackCmd() *cobra.Command {
	var (
		backupDir              string
		targetDir              string
		dbPath                 string
		workDir                string
		acceptDataLoss         bool
		unencryptedBackup      bool
		allowExistingFKOrphans bool
	)
	cmd := &cobra.Command{
		Use:   "rollback",
		Args:  cobra.NoArgs,
		Short: "Restore the verified previous database generation into a clean directory",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			resolvedPath := dbPath
			if strings.TrimSpace(resolvedPath) == "" && !acceptDataLoss {
				var err error
				resolvedPath, err = resolveServerDBPath("")
				if err != nil {
					return err
				}
			}
			newKey := serverEnvBytes("BLAZELOG_DB_KEY")
			oldKey := serverEnvBytes("BLAZELOG_OLD_DB_KEY")
			backupKey := serverEnvBytes("BLAZELOG_BACKUP_KEY")
			masterKey := serverEnvBytes("BLAZELOG_MASTER_KEY")
			defer zeroKeySlices(newKey, oldKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.RollbackDatabase(ctx, &storage.RollbackOptions{
				BackupDir:              backupDir,
				TargetDir:              targetDir,
				DBPath:                 resolvedPath,
				WorkDir:                workDir,
				NewDBKey:               newKey,
				OldDBKey:               oldKey,
				BackupKey:              backupKey,
				MasterKey:              masterKey,
				AcceptDataLoss:         acceptDataLoss,
				UnencryptedBackup:      unencryptedBackup,
				AllowExistingFKOrphans: allowExistingFKOrphans,
				Warnf: func(format string, a ...any) {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: "+format+"\n", a...)
				},
			})
			if err != nil {
				return err
			}
			printServerDBSummary(cmd.OutOrStdout(), "Previous database generation restored and verified in clean directory.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "verified cold backup directory (required)")
	cmd.Flags().StringVar(&targetDir, "target-dir", "", "new or empty destination directory for the restored old generation (required)")
	cmd.Flags().StringVar(&dbPath, "db", "", "path to active database to lock and check for post-conversion writes (defaults to server config unless --accept-data-loss)")
	cmd.Flags().StringVar(&workDir, "work-dir", "", "temporary directory for rollback verification probe (recommended: encrypted filesystem)")
	cmd.Flags().BoolVar(&acceptDataLoss, "accept-data-loss", false, "explicitly accept potential loss of writes made after conversion")
	cmd.Flags().BoolVar(&unencryptedBackup, "unencrypted-backup", false, "accept an unencrypted cold backup directory")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "allow pre-existing BlazeLog foreign key orphan rows during verification")
	return cmd
}

func newServerDBVerifyCmd() *cobra.Command {
	var (
		dbPath                 string
		allowExistingFKOrphans bool
	)
	cmd := &cobra.Command{
		Use:   "verify",
		Args:  cobra.NoArgs,
		Short: "Verify an encrypted SQLite database without modifying it",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			resolvedPath, err := resolveServerDBPath(dbPath)
			if err != nil {
				return err
			}
			dbKey := serverEnvBytes("BLAZELOG_DB_KEY")
			masterKey := serverEnvBytes("BLAZELOG_MASTER_KEY")
			defer zeroKeySlices(dbKey, masterKey)

			res, err := storage.VerifyDatabase(cmd.Context(), storage.VerifyOptions{
				DBPath:                 resolvedPath,
				DBKey:                  dbKey,
				MasterKey:              masterKey,
				AllowExistingFKOrphans: allowExistingFKOrphans,
			})
			if err != nil {
				return err
			}
			printServerDBSummary(cmd.OutOrStdout(), "Encrypted database verification passed.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", "", "path to SQLite database file (defaults to database.path from server config)")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "report pre-existing BlazeLog foreign key orphan counts instead of failing")
	return cmd
}
