package cmd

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
	dbcmd.AddInstallationCommands(dbCmd)
	dbCmd.AddCommand(newDBConvertCmd())
	dbCmd.AddCommand(newDBRotateKeyCmd())
	dbCmd.AddCommand(newDBResumeCmd())
	dbCmd.AddCommand(newDBAbortCmd())
	dbCmd.AddCommand(newDBRollbackCmd())
	dbCmd.AddCommand(newDBVerifyCmd())
}

func printDBOpSummary(w io.Writer, title string, res *storage.OperationResult) {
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

func envBytes(name string) []byte {
	v := os.Getenv(name)
	if v == "" {
		return nil
	}
	return []byte(v)
}

func zeroBytes(slices ...[]byte) {
	for _, b := range slices {
		clear(b)
	}
}

func newDBConvertCmd() *cobra.Command {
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
		Long: `Convert an existing stopped unencrypted SQLite database to SQLCipher 4 encryption.
Requires BLAZELOG_DB_KEY (target key), BLAZELOG_BACKUP_KEY (independent key for the cold
copy, unless --unencrypted-backup is passed on an already-encrypted backup volume), and
BLAZELOG_MASTER_KEY when encrypted SSH credentials are present.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			newKey := envBytes("BLAZELOG_DB_KEY")
			backupKey := envBytes("BLAZELOG_BACKUP_KEY")
			masterKey := envBytes("BLAZELOG_MASTER_KEY")
			defer zeroBytes(newKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.ConvertDatabase(ctx, &storage.ConvertOptions{
				DBPath:                 dbPath,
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
				target := dbPath
				if res != nil && res.DBPath != "" {
					target = res.DBPath
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Database at %s is already encrypted with the provided BLAZELOG_DB_KEY; no conversion performed.\n", target)
				return nil
			}
			if err != nil {
				return err
			}
			printDBOpSummary(cmd.OutOrStdout(), "Database converted and verified successfully.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", defaultDBPath, "path to SQLite database file")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "empty directory for the verified cold backup of the original database set (required)")
	cmd.Flags().StringVar(&workDir, "work-dir", "", "base directory for the temporary recovery workspace (recommended: encrypted filesystem)")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path for the durable operation record, on storage that survives a reboot")
	cmd.Flags().StringVar(&keyID, "key-id", "", "non-secret identifier for the new database key version")
	cmd.Flags().BoolVar(&unencryptedBackup, "unencrypted-backup", false, "store cold backup unencrypted (use only on an independently encrypted backup volume)")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "preserve pre-existing BlazeLog foreign key orphan rows verified identical in target")
	return cmd
}

func newDBRotateKeyCmd() *cobra.Command {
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
		Long: `Rotate the SQLCipher encryption key of a stopped encrypted database from
BLAZELOG_OLD_DB_KEY to BLAZELOG_DB_KEY using the same durable offline procedure.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			oldKey := envBytes("BLAZELOG_OLD_DB_KEY")
			newKey := envBytes("BLAZELOG_DB_KEY")
			backupKey := envBytes("BLAZELOG_BACKUP_KEY")
			masterKey := envBytes("BLAZELOG_MASTER_KEY")
			defer zeroBytes(oldKey, newKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.RotateDatabaseKey(ctx, &storage.RotateKeyOptions{
				DBPath:                 dbPath,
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
			printDBOpSummary(cmd.OutOrStdout(), "Database encryption key rotated and verified successfully.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", defaultDBPath, "path to SQLite database file")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "empty directory for the verified cold backup of the previous generation (required)")
	cmd.Flags().StringVar(&workDir, "work-dir", "", "base directory for the temporary recovery workspace")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path for the durable operation record, on storage that survives a reboot")
	cmd.Flags().StringVar(&oldKeyID, "old-key-id", "", "non-secret identifier for the previous database key version")
	cmd.Flags().StringVar(&newKeyID, "key-id", "", "non-secret identifier for the new database key version")
	cmd.Flags().BoolVar(&unencryptedBackup, "unencrypted-backup", false, "store cold backup unencrypted (use only on an independently encrypted backup volume)")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "preserve pre-existing BlazeLog foreign key orphan rows verified identical in target")
	return cmd
}

func newDBResumeCmd() *cobra.Command {
	var (
		dbPath    string
		stateFile string
	)
	cmd := &cobra.Command{
		Use:   "resume",
		Args:  cobra.NoArgs,
		Short: "Explicitly resume an interrupted offline convert or rotate-key operation",
		Long: `Resume an interrupted offline database conversion or key rotation after inspecting
the actual files on disk independently of the operation record.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			oldKey := envBytes("BLAZELOG_OLD_DB_KEY")
			newKey := envBytes("BLAZELOG_DB_KEY")
			backupKey := envBytes("BLAZELOG_BACKUP_KEY")
			masterKey := envBytes("BLAZELOG_MASTER_KEY")
			defer zeroBytes(oldKey, newKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.ResumeDatabaseOperation(ctx, &storage.ResumeOptions{
				DBPath:    dbPath,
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
			printDBOpSummary(cmd.OutOrStdout(), "Interrupted database operation resumed and verified successfully.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", defaultDBPath, "path to SQLite database file")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path of the durable operation record")
	return cmd
}

func newDBAbortCmd() *cobra.Command {
	var (
		dbPath    string
		stateFile string
	)
	cmd := &cobra.Command{
		Use:   "abort",
		Args:  cobra.NoArgs,
		Short: "Safely abort an operation interrupted before atomic swap",
		Long: `Verify that the original database is intact (only allowed before the atomic rename
has taken effect), remove uncommitted temporary/staging files, and clear the maintenance marker.
Never deletes --backup-dir.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			oldKey := envBytes("BLAZELOG_OLD_DB_KEY")
			defer zeroBytes(oldKey)

			if err := storage.AbortDatabaseOperation(cmd.Context(), storage.AbortOptions{
				DBPath:    dbPath,
				StateFile: stateFile,
				OldDBKey:  oldKey,
			}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Aborted pre-swap operation and cleared maintenance marker for %s.\n", dbPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", defaultDBPath, "path to SQLite database file")
	cmd.Flags().StringVar(&stateFile, "state-file", "", "optional external path of the durable operation record")
	return cmd
}

func newDBRollbackCmd() *cobra.Command {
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
		Long: `Explicitly restore the verified previous generation from --backup-dir into a new,
empty --target-dir and confirm its readability before switching volumes or configuration.
Requires --db (with BLAZELOG_DB_KEY) to confirm no new writes occurred since conversion,
or explicit --accept-data-loss.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			newKey := envBytes("BLAZELOG_DB_KEY")
			oldKey := envBytes("BLAZELOG_OLD_DB_KEY")
			backupKey := envBytes("BLAZELOG_BACKUP_KEY")
			masterKey := envBytes("BLAZELOG_MASTER_KEY")
			defer zeroBytes(newKey, oldKey, backupKey, masterKey)

			ctx, stop := dbcmd.SignalContext(cmd.Context())
			defer stop()
			res, err := storage.RollbackDatabase(ctx, &storage.RollbackOptions{
				BackupDir:              backupDir,
				TargetDir:              targetDir,
				DBPath:                 dbPath,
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
			printDBOpSummary(cmd.OutOrStdout(), "Previous database generation restored and verified in clean directory.", res)
			fmt.Fprintf(cmd.OutOrStdout(), "Next steps: switch database directory/volume and previous configuration/keys to %s before starting the server.\n", res.TargetDir)
			return nil
		},
	}
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "verified cold backup directory created by convert or rotate-key (required)")
	cmd.Flags().StringVar(&targetDir, "target-dir", "", "new or empty destination directory for the restored old generation (required)")
	cmd.Flags().StringVar(&dbPath, "db", "", "path to active database to lock and check for post-conversion writes")
	cmd.Flags().StringVar(&workDir, "work-dir", "", "temporary directory for rollback verification probe (recommended: encrypted filesystem)")
	cmd.Flags().BoolVar(&acceptDataLoss, "accept-data-loss", false, "explicitly accept potential loss of writes made after conversion")
	cmd.Flags().BoolVar(&unencryptedBackup, "unencrypted-backup", false, "accept an unencrypted cold backup directory")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "allow pre-existing BlazeLog foreign key orphan rows during verification")
	return cmd
}

func newDBVerifyCmd() *cobra.Command {
	var (
		dbPath                 string
		allowExistingFKOrphans bool
	)
	cmd := &cobra.Command{
		Use:   "verify",
		Args:  cobra.NoArgs,
		Short: "Verify an encrypted SQLite database without modifying it",
		Long: `Perform a read-only SQLCipher 4 engine, cipher_integrity_check, integrity_check,
schema version history, foreign key, and SSH credentials check on an encrypted database.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			dbKey := envBytes("BLAZELOG_DB_KEY")
			masterKey := envBytes("BLAZELOG_MASTER_KEY")
			defer zeroBytes(dbKey, masterKey)

			res, err := storage.VerifyDatabase(cmd.Context(), storage.VerifyOptions{
				DBPath:                 dbPath,
				DBKey:                  dbKey,
				MasterKey:              masterKey,
				AllowExistingFKOrphans: allowExistingFKOrphans,
			})
			if err != nil {
				return err
			}
			printDBOpSummary(cmd.OutOrStdout(), "Encrypted database verification passed.", res)
			return nil
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", defaultDBPath, "path to SQLite database file")
	cmd.Flags().BoolVar(&allowExistingFKOrphans, "allow-existing-fk-orphans", false, "report pre-existing BlazeLog foreign key orphan counts instead of failing")
	return cmd
}
