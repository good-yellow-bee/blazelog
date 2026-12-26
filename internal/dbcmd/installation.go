package dbcmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/storage"
)

func AddInstallationCommands(parent *cobra.Command) {
	for _, name := range []string{"backup", "restore"} {
		var o storage.InstallationOptions
		cmd := &cobra.Command{
			Use:   name,
			Short: "Archive stopped volumes or restore into empty volumes",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				cmd.SilenceUsage = true
				o.DBKey = []byte(os.Getenv("BLAZELOG_DB_KEY"))
				o.MasterKey = []byte(os.Getenv("BLAZELOG_MASTER_KEY"))
				o.BackupKey = []byte(os.Getenv("BLAZELOG_BACKUP_KEY"))
				defer clear(o.DBKey)
				defer clear(o.MasterKey)
				defer clear(o.BackupKey)
				run := storage.BackupInstallation
				if name == "restore" {
					run = storage.RestoreInstallation
				}
				res, err := run(cmd.Context(), &o)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s complete, schema %d, logical_digest %s, ssh_creds_ok %d\n", name, res.SchemaVersion, res.LogicalDigest, res.SSHCredentialsChecked)
				return nil
			},
		}
		f := cmd.Flags()
		f.StringVar(&o.Data, "data-dir", "", "SQLite volume")
		f.StringVar(&o.DBName, "db-name", "blazelog.db", "SQLite filename in the volume")
		f.StringVar(&o.ClickHouse, "clickhouse-dir", "", "ClickHouse volume")
		f.StringVar(&o.Certificates, "certs-dir", "", "public certificate tree")
		f.StringVar(&o.BackupDir, "backup-dir", "", "installation archive directory")
		f.UintVar(&o.DBVersion, "db-version", 0, "database key version")
		f.UintVar(&o.MasterVersion, "master-version", 0, "master key version")
		f.UintVar(&o.BackupVersion, "backup-version", 0, "archive key version")
		parent.AddCommand(cmd)
	}
}
