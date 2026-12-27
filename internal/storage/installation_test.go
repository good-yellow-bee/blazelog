package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/security"
)

func TestInstallationArchive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("offline maintenance")
	}
	ctx := t.Context()
	o := InstallationOptions{Data: t.TempDir(), ClickHouse: t.TempDir(), Certificates: t.TempDir(), BackupDir: t.TempDir(), DBName: "blazelog.db", DBKey: []byte(testKeyV1), MasterKey: []byte(testMasterKey), BackupKey: []byte(testBackupKey), DBVersion: 1, MasterVersion: 2, BackupVersion: 3}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(o.Data, o.DBName)
	createRichPlainDB(t, src, len(migrations), true)
	plain, err := sql.Open("sqlite3", src)
	must(err)
	_, err = plain.ExecContext(ctx, "INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at) VALUES ('orphan', 'deleted-user', 'hash', '2027-01-01T00:00:00Z', '2026-12-26T10:00:00Z')")
	must(errors.Join(err, plain.Close()))
	converted, err := ConvertDatabase(ctx, &ConvertOptions{DBPath: src, BackupDir: t.TempDir(), WorkDir: t.TempDir(), NewDBKey: o.DBKey, MasterKey: o.MasterKey, BackupKey: o.BackupKey, AllowExistingFKOrphans: true})
	must(err)
	ca := filepath.Join(o.Certificates, "ca")
	must(security.GenerateCA(ca, 30))
	cert, err := os.ReadFile(filepath.Join(ca, "ca.crt"))
	must(err)
	for _, file := range []string{"server/ca.crt", "server/server.crt", "server/web.crt", "agent/ca.crt", "agent/agent.crt"} {
		name := filepath.Join(o.Certificates, file)
		must(os.MkdirAll(filepath.Dir(name), 0700))
		must(os.WriteFile(name, cert, 0600))
	}
	must(os.WriteFile(filepath.Join(o.Certificates, ".env"), o.MasterKey, 0600))
	must(os.Mkdir(filepath.Join(o.ClickHouse, "store"), 0700))
	must(os.Mkdir(filepath.Join(o.ClickHouse, "preprocessed_configs"), 0700))
	must(os.WriteFile(filepath.Join(o.ClickHouse, "preprocessed_configs/users.xml"), []byte("password"), 0600))
	must(os.Mkdir(filepath.Join(o.ClickHouse, "store/abc"), 0700))
	must(os.WriteFile(filepath.Join(o.ClickHouse, "store/abc/logs.sql"), []byte("table"), 0600))
	must(os.Mkdir(filepath.Join(o.ClickHouse, "metadata"), 0700))
	must(os.Symlink("/var/lib/clickhouse/store/abc/", filepath.Join(o.ClickHouse, "metadata", "blazelog")))
	if _, err := BackupInstallation(ctx, &o); err == nil {
		t.Fatal("missing ClickHouse metadata")
	}
	o.BackupDir = t.TempDir()
	must(os.WriteFile(filepath.Join(o.ClickHouse, "metadata/blazelog.sql"), []byte(testRowSecret), 0600))
	busy, err := acquireDBLock(dbLockPath(src), false, false, -1, -1)
	must(err)
	if busy == nil {
		t.Fatal("missing lock file")
	}
	if _, err := BackupInstallation(ctx, &o); !errors.Is(err, ErrDatabaseOperationInProgress) {
		t.Fatalf("busy database: %v", err)
	}
	must(busy.Close())
	leftover := o.DBName + ".dbop.json.tmp.1234abcd"
	must(os.WriteFile(filepath.Join(o.Data, leftover), []byte("{"), 0600))
	res, err := BackupInstallation(ctx, &o)
	must(err)
	if res.LogicalDigest != converted.LogicalDigest || res.SSHCredentialsChecked == 0 {
		t.Fatal("source verification")
	}
	archive, err := os.ReadDir(o.BackupDir)
	must(err)
	for _, entry := range archive {
		b, err := os.ReadFile(filepath.Join(o.BackupDir, entry.Name()))
		must(err)
		for _, secret := range [][]byte{o.DBKey, o.MasterKey, o.BackupKey, []byte(testRowSecret), []byte("PRIVATE KEY")} {
			if bytes.Contains(b, secret) {
				t.Fatal("archive disclosure")
			}
		}
	}
	old, _, err := hashRegularFile(src)
	must(err)
	target := o
	target.Data, target.ClickHouse, target.Certificates = t.TempDir(), t.TempDir(), t.TempDir()
	refuse := func(c context.Context, x *InstallationOptions) {
		t.Helper()
		_, err := RestoreInstallation(c, x)
		if err == nil {
			t.Fatal("accepted invalid restore")
		}
		for _, key := range [][]byte{o.DBKey, o.MasterKey, o.BackupKey} {
			if bytes.Contains([]byte(err.Error()), key) {
				t.Fatal("error disclosure")
			}
		}
		if now, _, err := hashRegularFile(src); err != nil || now != old {
			t.Fatal("active changed")
		}
	}
	wrong := target
	wrong.BackupKey = []byte(testKeyV2)
	refuse(ctx, &wrong)
	wrong = target
	wrong.DBVersion++
	refuse(ctx, &wrong)
	wrong = target
	wrong.MasterKey, wrong.DBKey = wrong.DBKey, wrong.MasterKey
	wrong.Data, wrong.ClickHouse, wrong.Certificates = t.TempDir(), t.TempDir(), t.TempDir()
	refuse(ctx, &wrong)
	refuse(ctx, &o)
	for _, name := range []string{"manifest.json", "clickhouse.tar.enc", "data.tar.enc", "certs.tar.enc"} {
		file := filepath.Join(o.BackupDir, name)
		b, err := os.ReadFile(file)
		must(err)
		must(os.Rename(file, file+".saved"))
		refuse(ctx, &target)
		must(os.WriteFile(file, b[:len(b)/2], 0600))
		refuse(ctx, &target)
		b[len(b)/2] ^= 1
		must(os.WriteFile(file, b, 0600))
		refuse(ctx, &target)
		must(os.Rename(file+".saved", file))
	}
	manifest := filepath.Join(o.BackupDir, "manifest.json")
	original, err := os.ReadFile(manifest)
	must(err)
	m, err := target.readManifest()
	must(err)
	space, err := availableSpace(target.Data)
	must(err)
	t.Setenv("BLAZELOG_TEMP_DIR", t.TempDir())
	for i := range m.Files {
		m.Files[i].Size = int64(space.AvailBytes / 3)
	}
	payload, err := o.manifestPayload(m)
	must(err)
	salt, err := hex.DecodeString(m.Salt)
	must(err)
	m.MAC = computeManifestMAC(payload, o.BackupKey, salt)
	oversized, err := json.MarshalIndent(m, "", "  ")
	must(err)
	must(os.WriteFile(manifest, append(oversized, '\n'), 0600))
	if _, err := RestoreInstallation(ctx, &target); !errors.Is(err, ErrDatabaseInsufficientSpace) {
		t.Fatalf("space: %v", err)
	}
	must(os.WriteFile(manifest, original, 0600))
	partial := target
	partial.Data = t.TempDir()
	interrupted := cancelAfterFile{Context: ctx, file: filepath.Join(partial.Data, o.DBName)}
	if _, err := RestoreInstallation(interrupted, &partial); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupt: %v", err)
	}
	refuse(ctx, &partial)
	restored, err := RestoreInstallation(ctx, &target)
	must(err)
	if restored.LogicalDigest != res.LogicalDigest || restored.SSHCredentialsChecked != res.SSHCredentialsChecked {
		t.Fatal("restore differs")
	}
	if _, err := os.Stat(filepath.Join(target.Data, leftover)); !os.IsNotExist(err) {
		t.Fatal("restored an unfinished operation record")
	}
	for _, file := range []string{"ca/ca.key", ".env"} {
		if _, err := os.Stat(filepath.Join(target.Certificates, file)); !os.IsNotExist(err) {
			t.Fatal("unexpected secret")
		}
	}
	if _, err := os.Stat(filepath.Join(target.ClickHouse, "preprocessed_configs")); !os.IsNotExist(err) {
		t.Fatal("archived the ClickHouse password")
	}
	if b, err := os.ReadFile(filepath.Join(target.ClickHouse, "metadata/blazelog.sql")); err != nil || string(b) != testRowSecret {
		t.Fatal("ClickHouse mismatch")
	}
	if link, err := os.Readlink(filepath.Join(target.ClickHouse, "metadata/blazelog")); err != nil || link != "/var/lib/clickhouse/store/abc/" {
		t.Fatal("lost link")
	}
}

type cancelAfterFile struct {
	context.Context
	file string
}

func (c cancelAfterFile) Err() error {
	if _, err := os.Stat(c.file); err == nil {
		return context.Canceled
	}
	return c.Context.Err()
}
