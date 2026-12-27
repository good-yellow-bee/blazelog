package storage

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/good-yellow-bee/blazelog/internal/security"
	"github.com/good-yellow-bee/blazelog/pkg/config"
)

type InstallationOptions struct {
	Data, ClickHouse, Certificates, BackupDir, DBName string
	DBKey, MasterKey, BackupKey                       []byte
	DBVersion, MasterVersion, BackupVersion           uint
}

type installationManifest struct {
	Format, Program, Commit, ID, DBName     string
	DBVersion, MasterVersion, BackupVersion uint
	Schema                                  int
	LogicalDigest                           string
	Counts                                  map[string]int64
	Files                                   []BackupFileEntry
	Salt, MAC                               string
}

const installationFormat = "blazelog-installation-1/BLZENC01/SQLCipher4"

func (o *InstallationOptions) roots() map[string]string {
	return map[string]string{"data": o.Data, "clickhouse": o.ClickHouse, "certs": o.Certificates}
}

func (o *InstallationOptions) validate() error {
	if err := conversionSupportedOS(); err != nil {
		return err
	}
	if !isSafeBaseName(o.DBName) || o.DBVersion == 0 || o.MasterVersion == 0 || o.BackupVersion == 0 {
		return errors.New("provide a database filename and three positive key versions")
	}
	for _, key := range [][]byte{o.DBKey, o.MasterKey, o.BackupKey} {
		if problem := security.SecretProblem(string(key), security.MinKeyLength); problem != "" {
			return fmt.Errorf("installation key %s", problem)
		}
	}
	if bytes.Equal(o.BackupKey, o.DBKey) || bytes.Equal(o.BackupKey, o.MasterKey) || bytes.Equal(o.DBKey, o.MasterKey) {
		return errors.New("three distinct keys of at least 32 bytes are required")
	}
	dirs := o.roots()
	dirs["backup"] = o.BackupDir
	seen := make([]os.FileInfo, 0, len(dirs))
	for name, dir := range dirs {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%s must be an existing directory", name)
		}
		for _, prev := range seen {
			if os.SameFile(prev, info) {
				return errors.New("duplicate volume")
			}
		}
		seen = append(seen, info)
	}
	return validateDisjointDirs(dirs)
}

func (o *InstallationOptions) verify(ctx context.Context) (*OperationResult, error) {
	return VerifyDatabase(ctx, VerifyOptions{DBPath: filepath.Join(o.Data, o.DBName), DBKey: o.DBKey, MasterKey: o.MasterKey, AllowExistingFKOrphans: true})
}

func (o *InstallationOptions) metadata() installationManifest {
	return installationManifest{Format: installationFormat, Program: config.Version, Commit: config.Commit, DBName: o.DBName, DBVersion: o.DBVersion, MasterVersion: o.MasterVersion, BackupVersion: o.BackupVersion}
}

// Bind the actual key pair even when the database contains no SSH credentials.
func (o *InstallationOptions) manifestPayload(m *installationManifest) ([]byte, error) {
	return json.Marshal(struct {
		Manifest   *installationManifest
		DB, Master []byte
	}{m, o.DBKey, o.MasterKey})
}

func BackupInstallation(ctx context.Context, o *InstallationOptions) (*OperationResult, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if err := ensureEmptyOrNewDir(o.BackupDir, 0700); err != nil {
		return nil, err
	}
	db, err := resolveDBPath(filepath.Join(o.Data, o.DBName))
	if err != nil {
		return nil, err
	}
	lock, err := acquireDBLock(dbLockPath(db), true, false, -1, -1)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		return nil, errors.New("missing database lock file: verify the stopped installation")
	}
	defer lock.Close()
	if err := checkOpMarkerAbsent(db); err != nil {
		return nil, err
	}
	if err := checkSQLiteProcessLocks(db); err != nil {
		return nil, err
	}
	res, err := verifyLockedDatabase(ctx, db, VerifyOptions{DBPath: db, DBKey: o.DBKey, MasterKey: o.MasterKey, AllowExistingFKOrphans: true})
	if err != nil {
		return nil, err
	}
	m := o.metadata()
	m.ID = uuid.NewString()
	m.Schema, m.LogicalDigest, m.Counts = res.SchemaVersion, res.LogicalDigest, res.TableCounts
	roots := o.roots()
	for _, part := range []string{"data", "clickhouse", "certs"} {
		f := BackupFileEntry{Name: part, StoredName: part + ".tar.enc"}
		r, w := io.Pipe()
		done := make(chan error, 1)
		go func() {
			tw := tar.NewWriter(w)
			packErr := packVolume(ctx, tw, roots[part], part, o.DBName)
			packErr = errors.Join(packErr, tw.Close())
			_ = w.CloseWithError(packErr)
			done <- packErr
		}()
		f.PlainSHA256, f.StoredSHA256, f.Size, err = encryptStreamToFile(r, filepath.Join(o.BackupDir, f.StoredName), o.BackupKey, m.ID, f.StoredName)
		_ = r.CloseWithError(err)
		if err = errors.Join(err, <-done); err != nil {
			return nil, fmt.Errorf("archive %s: %w", part, err)
		}
		m.Files = append(m.Files, f)
	}
	salt := make([]byte, backupSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	m.Salt = hex.EncodeToString(salt)
	payload, err := o.manifestPayload(&m)
	defer clear(payload)
	if err != nil {
		return nil, err
	}
	m.MAC = computeManifestMAC(payload, o.BackupKey, salt)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := writeJSONAtomic(filepath.Join(o.BackupDir, "manifest.json"), m); err != nil {
		return nil, err
	}
	return res, nil
}

func validLink(name, target string) bool {
	if path.IsAbs(target) {
		return strings.HasPrefix(target, "/var/lib/clickhouse/") && path.Clean(target) == strings.TrimSuffix(target, "/")
	}
	return target != "" && fs.ValidPath(path.Join(path.Dir(name), target))
}

func publicCertificate(root *os.Root, file string) ([]byte, error) {
	f, err := root.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) == 1<<20 {
		return nil, errors.New("invalid certificate length")
	}
	var out bytes.Buffer
	for len(data) > 0 {
		block, rest := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("expected public certificate")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, errors.New("invalid certificate")
		}
		if err := pem.Encode(&out, block); err != nil {
			return nil, err
		}
		data = bytes.TrimSpace(rest)
	}
	return out.Bytes(), nil
}

func packVolume(ctx context.Context, tw *tar.Writer, dir, part, db string) error {
	required := map[string]bool{}
	switch part {
	case "data":
		required[db] = true
	case "clickhouse":
		required["metadata/blazelog.sql"] = true
		required["store"] = true
		required["metadata/blazelog"] = true
	case "certs":
		for _, name := range []string{"ca/ca.crt", "server/ca.crt", "server/server.crt", "server/web.crt", "agent/ca.crt", "agent/agent.crt"} {
			required[name] = true
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// A killed process can leave an operation record that never took effect.
		if part == "data" && info.Mode().IsRegular() && strings.HasPrefix(name, filepath.Base(opStateMarkerPath(db))+".tmp.") {
			return nil
		}
		if part == "clickhouse" && name == "preprocessed_configs" && info.IsDir() {
			return fs.SkipDir // holds the password, ClickHouse writes it again
		}
		if name != "." {
			if part == "data" && name != db && name != db+"-wal" && name != db+"-journal" && name != db+"-shm" && name != db+".dblock" {
				return errors.New("unexpected SQLite volume entry")
			}
			base := strings.ToLower(d.Name())
			if part == "certs" && !d.IsDir() && !strings.HasSuffix(base, ".crt") {
				return nil
			}
			if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".key") || base == "blazelog-key" || strings.HasSuffix(base, ".pem") {
				return errors.New("keep secrets outside data volumes")
			}
			if name == "metadata/blazelog" && part == "clickhouse" {
				if !d.IsDir() && info.Mode()&os.ModeSymlink == 0 {
					return errors.New("invalid ClickHouse metadata")
				}
			} else if required[name] && ((name == "store" && !d.IsDir()) || (name != "store" && (!info.Mode().IsRegular() || info.Size() == 0))) {
				return errors.New("invalid required volume entry")
			}
			delete(required, name)
		}
		var link string
		if info.Mode()&os.ModeSymlink != 0 {
			link, err = root.Readlink(name)
			if err != nil || part != "clickhouse" || !validLink(name, link) {
				return errors.New("unsupported volume link")
			}
		} else if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("unsupported volume entry")
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = name
		h.Mode = int64(info.Mode().Perm())
		var cert []byte
		if part == "certs" && info.Mode().IsRegular() {
			cert, err = publicCertificate(root, name)
			if err != nil {
				return err
			}
			h.Size = int64(len(cert))
		}
		if part == "clickhouse" && name == "metadata/blazelog" {
			rel := name
			if link != "" {
				if path.IsAbs(link) {
					rel = strings.TrimPrefix(link, "/var/lib/clickhouse/")
				} else {
					rel = path.Join(path.Dir(name), link)
				}
			}
			table, err := root.Lstat(path.Join(rel, "logs.sql"))
			if err != nil || !table.Mode().IsRegular() || table.Size() == 0 {
				return errors.New("missing ClickHouse logs metadata")
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if cert != nil {
			_, err = tw.Write(cert)
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	for name := range required {
		return fmt.Errorf("missing required %s entry %s", part, name)
	}
	return nil
}

func (o *InstallationOptions) readManifest() (*installationManifest, error) {
	name := filepath.Join(o.BackupDir, "manifest.json")
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("missing or invalid installation manifest")
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var m installationManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, errors.New("invalid installation manifest")
	}
	canonical, err := json.MarshalIndent(m, "", "  ")
	if err != nil || !bytes.Equal(append(canonical, '\n'), data) {
		return nil, errors.New("unexpected manifest encoding")
	}
	mac := m.MAC
	m.MAC = ""
	payload, err := o.manifestPayload(&m)
	defer clear(payload)
	if err != nil {
		return nil, err
	}
	if err := verifyManifestMAC(payload, o.BackupKey, m.Salt, mac); err != nil {
		return nil, err
	}
	want := o.metadata()
	if m.Format != want.Format || m.Program != want.Program || m.Commit != want.Commit || m.DBName != want.DBName || m.DBVersion != want.DBVersion || m.MasterVersion != want.MasterVersion || m.BackupVersion != want.BackupVersion {
		return nil, errors.New("installation format, build, database or key versions differ")
	}
	if len(m.Files) != 3 {
		return nil, errors.New("incomplete installation")
	}
	for i, name := range []string{"data", "clickhouse", "certs"} {
		f := m.Files[i]
		if f.Name != name || f.StoredName != name+".tar.enc" || f.Size <= 0 {
			return nil, errors.New("invalid archive list")
		}
		sum, _, err := hashRegularFile(filepath.Join(o.BackupDir, f.StoredName))
		if err != nil || sum != f.StoredSHA256 {
			return nil, fmt.Errorf("missing or changed %s archive", name)
		}
	}
	return &m, nil
}

func RestoreInstallation(ctx context.Context, o *InstallationOptions) (*OperationResult, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	roots := o.roots()
	for name, dir := range roots {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			return nil, fmt.Errorf("%s target must be empty and readable", name)
		}
	}
	m, err := o.readManifest()
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(tempBaseDir(), "blazelog-restore-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	needs := make([]spaceRequirement, 0, 2*len(m.Files)+1)
	for _, f := range m.Files {
		needs = append(needs, spaceRequirement{"staging", work, uint64(f.Size)}, spaceRequirement{f.Name, roots[f.Name], uint64(f.Size)})
	}
	needs = append(needs, spaceRequirement{"verification", work, uint64(m.Files[0].Size) + recoveryCopyMarginBytes})
	if err := checkSpaceRequirements(needs); err != nil {
		return nil, err
	}
	for _, f := range m.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		plain, stored, size, err := decryptFileToFile(filepath.Join(o.BackupDir, f.StoredName), filepath.Join(work, f.Name), o.BackupKey, m.ID, f.StoredName)
		if err != nil {
			return nil, err
		}
		if plain != f.PlainSHA256 || stored != f.StoredSHA256 || size != f.Size {
			return nil, errors.New("archive content mismatch")
		}
	}
	for _, f := range m.Files {
		if err := unpackVolume(ctx, filepath.Join(work, f.Name), roots[f.Name], f.Name); err != nil {
			return nil, fmt.Errorf("restore %s: %w", f.Name, err)
		}
	}
	res, err := o.verify(ctx)
	if err != nil {
		return nil, err
	}
	if res.SchemaVersion != m.Schema || res.LogicalDigest != m.LogicalDigest || !maps.Equal(res.TableCounts, m.Counts) {
		return nil, errors.New("restored SQLite content differs")
	}
	return res, nil
}

func unpackVolume(ctx context.Context, file, dir, part string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(f)
	var dirs, links []*tar.Header
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if !fs.ValidPath(h.Name) || h.Mode < 0 || h.Mode > 0777 || h.Uid < 0 || h.Gid < 0 {
			return errors.New("invalid archive entry")
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if h.Name == "." {
				if len(dirs) != 0 {
					return errors.New("duplicate volume root")
				}
			} else if err := root.Mkdir(h.Name, 0700); err != nil {
				return err
			}
			dirs = append(dirs, h)
		case tar.TypeReg:
			out, err := root.OpenFile(h.Name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, err = io.CopyN(out, tr, h.Size)
			if err := errors.Join(err, finishVolumeEntry(out, h)); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if part != "clickhouse" || !validLink(h.Name, h.Linkname) {
				return errors.New("unsafe link")
			}
			links = append(links, h)
		default:
			return errors.New("unsupported archive entry")
		}
	}
	if len(dirs) == 0 || dirs[0].Name != "." {
		return errors.New("missing volume root")
	}
	for _, h := range links {
		if err := root.Symlink(h.Linkname, h.Name); err != nil {
			return err
		}
		if err := root.Lchown(h.Name, h.Uid, h.Gid); err != nil {
			return err
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		h := dirs[i]
		d, err := root.Open(h.Name)
		if err != nil {
			return err
		}
		if err := finishVolumeEntry(d, h); err != nil {
			return err
		}
	}
	return nil
}

func finishVolumeEntry(f *os.File, h *tar.Header) error {
	defer f.Close()
	if err := f.Chown(h.Uid, h.Gid); err != nil {
		return err
	}
	if err := f.Chmod(os.FileMode(h.Mode)); err != nil {
		return err
	}
	return syncFileHandle(f)
}
