package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"

	"github.com/good-yellow-bee/blazelog/internal/security"
)

// DBOperationKind identifies an offline database maintenance operation.
type DBOperationKind string

const (
	OpConvert   DBOperationKind = "convert"
	OpRotateKey DBOperationKind = "rotate-key"
)

// DBOperationStatus is the lifecycle status of an offline operation record.
type DBOperationStatus string

const (
	OpStatusInProgress DBOperationStatus = "in_progress"
	OpStatusCompleted  DBOperationStatus = "completed"
	OpStatusAborted    DBOperationStatus = "aborted"
)

// DBOperationStep marks durable progress checkpoints in the 10-step offline procedure.
type DBOperationStep string

const (
	StepLocked                    DBOperationStep = "locked"
	StepColdCopyStarted           DBOperationStep = "cold_copy_started"
	StepColdCopyVerified          DBOperationStep = "cold_copy_verified"
	StepTrialRestoreVerified      DBOperationStep = "trial_restore_verified"
	StepOriginalCheckpointStarted DBOperationStep = "original_checkpoint_started"
	StepCheckpointVerified        DBOperationStep = "checkpoint_verified"
	StepExportStarted             DBOperationStep = "export_started"
	StepExportDone                DBOperationStep = "export_done"
	StepTargetVerified            DBOperationStep = "target_verified"
	StepSwapPrepared              DBOperationStep = "swap_prepared"
	StepSwapped                   DBOperationStep = "swapped"
	StepPostSwapVerified          DBOperationStep = "post_swap_verified"
	StepCompleted                 DBOperationStep = "completed"
)

const (
	opRecordVersion       = 1
	backupManifestVersion = 1
	backupManifestName    = "manifest.json"
	backupAuditRecordName = "operation-record.json"
	workSubdirPrefix      = "blazelog-dbop-"
	minBackupMarginBytes  = 16 * 1024 * 1024
	minWorkMarginBytes    = 32 * 1024 * 1024
	minTargetMarginBytes  = 32 * 1024 * 1024
)

// BackupFileEntry describes one file captured in a cold backup directory.
type BackupFileEntry struct {
	Name         string `json:"name"`
	StoredName   string `json:"stored_name"`
	Size         int64  `json:"size"`
	PlainSHA256  string `json:"plain_sha256"`
	StoredSHA256 string `json:"stored_sha256"`
	Mode         uint32 `json:"mode"`
}

// BackupManifest is stored in <backup-dir>/manifest.json and authenticated with HMAC-SHA256
// when encrypted with BLAZELOG_BACKUP_KEY. Contains no secrets or row values.
type BackupManifest struct {
	Version      int               `json:"version"`
	OpID         string            `json:"op_id"`
	Operation    DBOperationKind   `json:"operation"`
	CreatedAt    string            `json:"created_at"`
	Encrypted    bool              `json:"encrypted"`
	SourceDBName string            `json:"source_db_name"`
	SourceUID    int               `json:"source_uid"`
	SourceGID    int               `json:"source_gid"`
	OldKeyID     string            `json:"old_key_id,omitempty"`
	Files        []BackupFileEntry `json:"files"`
	MACSaltHex   string            `json:"mac_salt_hex,omitempty"`
	MAC          string            `json:"mac,omitempty"`
}

// SourceFileHash records a source file's size and SHA-256 captured during Step 3.
type SourceFileHash struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// OperationRecord is the durable, secret-free operation state written atomically outside the DB.
type OperationRecord struct {
	Version                   int               `json:"version"`
	OpID                      string            `json:"op_id"`
	Operation                 DBOperationKind   `json:"operation"`
	Status                    DBOperationStatus `json:"status"`
	Step                      DBOperationStep   `json:"step"`
	DBPath                    string            `json:"db_path"`
	BackupDir                 string            `json:"backup_dir"`
	WorkDir                   string            `json:"work_dir"`
	StagingPath               string            `json:"staging_path"`
	StateFile                 string            `json:"state_file,omitempty"`
	BackupEncrypted           bool              `json:"backup_encrypted"`
	AllowExistingFKOrphans    bool              `json:"allow_existing_fk_orphans,omitempty"`
	OldKeyID                  string            `json:"old_key_id,omitempty"`
	NewKeyID                  string            `json:"new_key_id,omitempty"`
	NewKeyCheck               string            `json:"new_key_check,omitempty"` // newKeyCheck, only while in progress
	SourceUID                 int               `json:"source_uid"`
	SourceGID                 int               `json:"source_gid"`
	SourceMode                uint32            `json:"source_mode"`
	SourceFiles               []SourceFileHash  `json:"source_files,omitempty"`
	BackupManifestSHA256      string            `json:"backup_manifest_sha256,omitempty"`
	SchemaVersion             int               `json:"schema_version,omitempty"`
	UserVersion               int64             `json:"user_version,omitempty"`
	ApplicationID             int64             `json:"application_id,omitempty"`
	AutoVacuum                int               `json:"auto_vacuum,omitempty"`
	LogicalDigest             string            `json:"logical_digest,omitempty"`
	TableCounts               map[string]int64  `json:"table_counts,omitempty"`
	AllowedFKViolationsDigest string            `json:"allowed_fk_violations_digest,omitempty"`
	FKViolationCounts         map[string]int    `json:"fk_violation_counts,omitempty"`
	SSHCredentialsCount       int               `json:"ssh_credentials_count,omitempty"`
	SourceCleanSHA256         string            `json:"source_clean_sha256,omitempty"`
	SourceCleanSize           int64             `json:"source_clean_size,omitempty"`
	SourceCleanDev            uint64            `json:"source_clean_dev,omitempty"`
	SourceCleanIno            uint64            `json:"source_clean_ino,omitempty"`
	RestoredCleanSHA256       string            `json:"restored_clean_sha256,omitempty"`
	TargetCleanSHA256         string            `json:"target_clean_sha256,omitempty"`
	TargetCleanSize           int64             `json:"target_clean_size,omitempty"`
	WALEnabled                bool              `json:"wal_enabled,omitempty"`
	StartedAt                 string            `json:"started_at"`
	UpdatedAt                 string            `json:"updated_at"`
	CompletedAt               string            `json:"completed_at,omitempty"`
}

// opMarkerPointer is stored at <db>.dbop.json when an external --state-file is used.
type opMarkerPointer struct {
	Version   int    `json:"version"`
	OpID      string `json:"op_id"`
	StateFile string `json:"state_file"`
	Pointer   bool   `json:"pointer"`
}

// ConvertOptions configures offline conversion of a plain SQLite database to SQLCipher 4.
type ConvertOptions struct {
	DBPath                 string
	BackupDir              string
	WorkDir                string
	StateFile              string
	KeyID                  string
	NewDBKey               []byte
	BackupKey              []byte
	MasterKey              []byte
	UnencryptedBackup      bool
	AllowExistingFKOrphans bool
	Warnf                  func(format string, args ...any)

	hooks *convertHooks // internal test fault-injection hooks (nil in production)
}

// RotateKeyOptions configures offline key rotation of an encrypted SQLCipher 4 database.
type RotateKeyOptions struct {
	DBPath                 string
	BackupDir              string
	WorkDir                string
	StateFile              string
	OldKeyID               string
	NewKeyID               string
	OldDBKey               []byte
	NewDBKey               []byte
	BackupKey              []byte
	MasterKey              []byte
	UnencryptedBackup      bool
	AllowExistingFKOrphans bool
	Warnf                  func(format string, args ...any)

	hooks *convertHooks
}

// ResumeOptions configures explicit resumption of an interrupted offline operation.
type ResumeOptions struct {
	DBPath    string
	StateFile string
	OldDBKey  []byte
	NewDBKey  []byte
	BackupKey []byte
	MasterKey []byte
	Warnf     func(format string, args ...any)

	hooks *convertHooks
}

// AbortOptions configures explicit safe abort of an operation interrupted before rename.
type AbortOptions struct {
	DBPath    string
	StateFile string
	OldDBKey  []byte
}

// RollbackOptions configures explicit restoration of the verified old generation into a clean dir.
type RollbackOptions struct {
	BackupDir              string
	TargetDir              string
	DBPath                 string
	WorkDir                string
	NewDBKey               []byte
	OldDBKey               []byte
	BackupKey              []byte
	MasterKey              []byte
	AcceptDataLoss         bool
	UnencryptedBackup      bool
	AllowExistingFKOrphans bool
	Warnf                  func(format string, args ...any)
}

// VerifyOptions configures read-only verification of an encrypted SQLite database.
type VerifyOptions struct {
	DBPath                 string
	DBKey                  []byte
	MasterKey              []byte
	AllowExistingFKOrphans bool
}

// OperationResult summarizes a completed offline operation without any secrets or row values.
type OperationResult struct {
	OpID                  string
	Operation             DBOperationKind
	DBPath                string
	BackupDir             string
	TargetDir             string
	SchemaVersion         int
	TableCounts           map[string]int64
	LogicalDigest         string
	SSHCredentialsChecked int
	FKViolationCounts     map[string]int
	AlreadyEncrypted      bool
	BackupEncrypted       bool
	SourceCleanSHA256     string
	TargetCleanSHA256     string
	Duration              time.Duration
}

type convertHooks struct {
	beforeStep               func(step DBOperationStep) error
	afterStep                func(step DBOperationStep) error
	afterRenameBeforeDirSync func() error
}

func (h *convertHooks) runBefore(step DBOperationStep) error {
	if h != nil && h.beforeStep != nil {
		return h.beforeStep(step)
	}
	return nil
}

func (h *convertHooks) runAfter(step DBOperationStep) error {
	if h != nil && h.afterStep != nil {
		return h.afterStep(step)
	}
	return nil
}

func (h *convertHooks) runAfterRenameBeforeDirSync() error {
	if h != nil && h.afterRenameBeforeDirSync != nil {
		return h.afterRenameBeforeDirSync()
	}
	return nil
}

func warnOut(fn func(string, ...any), format string, args ...any) {
	if fn != nil {
		fn(format, args...)
	}
}

// evalPathResolvingExisting resolves symlinks on the longest existing prefix of p
// so disjointness checks cannot be bypassed via symlinks or relative segments.
func evalPathResolvingExisting(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	var suffix []string
	cur := abs
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return "", fmt.Errorf("resolve symlinks for %s: %w", cur, rerr)
			}
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func pathsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	sep := string(filepath.Separator)
	aPrefix := a
	if !strings.HasSuffix(aPrefix, sep) {
		aPrefix += sep
	}
	bPrefix := b
	if !strings.HasSuffix(bPrefix, sep) {
		bPrefix += sep
	}
	return strings.HasPrefix(b, aPrefix) || strings.HasPrefix(a, bPrefix)
}

func validateDisjointDirs(namedDirs map[string]string) error {
	names := make([]string, 0, len(namedDirs))
	resolved := make(map[string]string, len(namedDirs))
	for name, p := range namedDirs {
		if strings.TrimSpace(p) == "" {
			continue
		}
		r, err := evalPathResolvingExisting(p)
		if err != nil {
			return fmt.Errorf("resolve %s (%s): %w", name, p, err)
		}
		names = append(names, name)
		resolved[name] = r
	}
	sort.Strings(names)
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			a, b := names[i], names[j]
			if pathsOverlap(resolved[a], resolved[b]) {
				return fmt.Errorf("directories %s (%s) and %s (%s) must be disjoint (neither may equal or contain the other)",
					a, resolved[a], b, resolved[b])
			}
		}
	}
	return nil
}

func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

func isSafeBaseName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return false
	}
	return filepath.Base(name) == name
}

func validateStateFilePath(statePath, absDB, absBackup, absWorkBase string, allowExisting bool) error {
	if strings.TrimSpace(statePath) == "" {
		return nil
	}
	fileExists := false
	if info, err := os.Lstat(statePath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("--state-file %s must not be a symbolic link", statePath)
		}
		if info.IsDir() {
			return fmt.Errorf("--state-file %s must be a file path, not a directory", statePath)
		}
		fileExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat --state-file %s: %w", statePath, err)
	}

	resolvedState, err := evalPathResolvingExisting(statePath)
	if err != nil {
		return fmt.Errorf("resolve --state-file %s: %w", statePath, err)
	}
	resolvedDB, err := evalPathResolvingExisting(absDB)
	if err != nil {
		return fmt.Errorf("resolve database path %s: %w", absDB, err)
	}
	forbiddenFiles := append([]string{resolvedDB, dbLockPath(resolvedDB), opStateMarkerPath(resolvedDB)}, sidecarPaths(resolvedDB)...)
	for _, f := range forbiddenFiles {
		if resolvedState == f {
			return fmt.Errorf("--state-file %s must not collide with database or sidecar file %s", statePath, f)
		}
	}
	if strings.HasPrefix(filepath.Base(resolvedState), filepath.Base(resolvedDB)+".new.") &&
		filepath.Dir(resolvedState) == filepath.Dir(resolvedDB) {
		return fmt.Errorf("--state-file %s must not collide with staging files", statePath)
	}
	for label, dir := range map[string]string{"backup-dir": absBackup, "work-dir": absWorkBase} {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		rDir, derr := evalPathResolvingExisting(dir)
		if derr != nil {
			return fmt.Errorf("resolve %s: %w", label, derr)
		}
		if pathsOverlap(resolvedState, rDir) {
			return fmt.Errorf("--state-file %s must not lie inside or overlap %s (%s)", statePath, label, dir)
		}
	}

	if fileExists && !allowExisting {
		raw, rerr := os.ReadFile(statePath)
		if rerr != nil {
			return fmt.Errorf("read existing --state-file %s: %w", statePath, rerr)
		}
		var prev OperationRecord
		if jerr := json.Unmarshal(raw, &prev); jerr != nil ||
			prev.Version != opRecordVersion ||
			filepath.Clean(prev.DBPath) != filepath.Clean(absDB) ||
			(prev.Status != OpStatusCompleted && prev.Status != OpStatusAborted) {
			return fmt.Errorf("--state-file %s already exists and is not a completed or aborted operation record for %s; choose a new path", statePath, absDB)
		}
	}
	return nil
}

func validateLoadedOpRecord(rec *OperationRecord) error {
	if rec.OpID == "" || strings.ContainsAny(rec.OpID, `/\`) || strings.Contains(rec.OpID, "..") {
		return fmt.Errorf("invalid op_id in operation record: %q", rec.OpID)
	}
	expectedStaging := fmt.Sprintf("%s.new.%s.tmp", rec.DBPath, rec.OpID)
	if filepath.Clean(rec.StagingPath) != filepath.Clean(expectedStaging) {
		return fmt.Errorf("invalid staging_path in operation record: got %q, want %q", rec.StagingPath, expectedStaging)
	}
	if info, err := os.Lstat(rec.WorkDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("invalid work_dir in operation record: %s is a symbolic link", rec.WorkDir)
	}
	wantWorkBase := workSubdirPrefix + rec.OpID
	if filepath.Base(filepath.Clean(rec.WorkDir)) != wantWorkBase {
		return fmt.Errorf("invalid work_dir in operation record: %s", rec.WorkDir)
	}
	if err := validateDisjointDirs(map[string]string{
		"db-dir":     filepath.Dir(rec.DBPath),
		"backup-dir": rec.BackupDir,
		"work-dir":   rec.WorkDir,
	}); err != nil {
		return fmt.Errorf("invalid paths in operation record: %w", err)
	}
	if err := validateDisjointDirs(map[string]string{
		"db-dir":     filepath.Dir(rec.DBPath),
		"backup-dir": rec.BackupDir,
		"work-base":  filepath.Dir(filepath.Clean(rec.WorkDir)),
	}); err != nil {
		return fmt.Errorf("invalid work base in operation record: %w", err)
	}
	if err := validateStateFilePath(rec.StateFile, rec.DBPath, rec.BackupDir, filepath.Dir(filepath.Clean(rec.WorkDir)), true); err != nil {
		return fmt.Errorf("invalid state_file in operation record: %w", err)
	}
	for _, sf := range rec.SourceFiles {
		if !isSafeBaseName(sf.Name) {
			return fmt.Errorf("invalid source file name in operation record: %q", sf.Name)
		}
	}
	return nil
}

func safeRemoveWorkDir(workOpDir string) error {
	if workOpDir == "" {
		return nil
	}
	base := filepath.Base(filepath.Clean(workOpDir))
	if !strings.HasPrefix(base, workSubdirPrefix) {
		return fmt.Errorf("refusing to remove non-operation work directory %s", workOpDir)
	}
	return os.RemoveAll(workOpDir)
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal json for %s: %w", path, err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create parent directory for %s: %w", path, err)
	}
	tmpPath := fmt.Sprintf("%s.tmp.%s", path, uuid.NewString()[:8])
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temp file %s: %w", tmpPath, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := syncFileHandle(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("fsync temp file %s: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename %s to %s: %w", tmpPath, path, err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("fsync directory for %s: %w", path, err)
	}
	return nil
}

// saveOpRecord writes the durable operation record atomically.
// When an external --state-file is configured, the external file is ALWAYS written and fsynced
// BEFORE writing the active pointer marker <db>.dbop.json.
func saveOpRecord(rec *OperationRecord) error {
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	markerPath := opStateMarkerPath(rec.DBPath)
	if rec.StateFile != "" && filepath.Clean(rec.StateFile) != filepath.Clean(markerPath) {
		if err := writeJSONAtomic(rec.StateFile, rec); err != nil {
			return fmt.Errorf("save external state file: %w", err)
		}
		ptr := opMarkerPointer{
			Version:   opRecordVersion,
			OpID:      rec.OpID,
			StateFile: rec.StateFile,
			Pointer:   true,
		}
		if err := writeJSONAtomic(markerPath, ptr); err != nil {
			return fmt.Errorf("save operation marker: %w", err)
		}
		return nil
	}
	if err := writeJSONAtomic(markerPath, rec); err != nil {
		return fmt.Errorf("save operation record: %w", err)
	}
	return nil
}

func loadOpRecord(absDBPath, explicitStateFile string) (*OperationRecord, error) {
	markerPath := opStateMarkerPath(absDBPath)
	targetPath := markerPath
	var ptr opMarkerPointer

	if data, err := os.ReadFile(markerPath); err == nil {
		if jerr := json.Unmarshal(data, &ptr); jerr == nil && ptr.Pointer && ptr.StateFile != "" {
			if explicitStateFile != "" {
				absExplicit, err := filepath.Abs(explicitStateFile)
				if err != nil {
					return nil, err
				}
				if filepath.Clean(absExplicit) != filepath.Clean(ptr.StateFile) {
					return nil, fmt.Errorf("state file mismatch: active marker points to %s, got --state-file %s", ptr.StateFile, absExplicit)
				}
			}
			targetPath = ptr.StateFile
		} else if explicitStateFile != "" {
			return nil, fmt.Errorf("the active operation does not use a state file, its record is %s; repeat the command without --state-file", markerPath)
		}
	} else if explicitStateFile != "" && errors.Is(err, os.ErrNotExist) {
		absExplicit, err := filepath.Abs(explicitStateFile)
		if err != nil {
			return nil, err
		}
		targetPath = absExplicit
	} else {
		return nil, fmt.Errorf("no unfinished operation record found at %s: %w", markerPath, err)
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return nil, fmt.Errorf("read operation record %s: %w", targetPath, err)
	}
	var rec OperationRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("parse operation record %s: %w", targetPath, err)
	}
	if rec.Version != opRecordVersion || rec.OpID == "" || rec.DBPath == "" {
		return nil, fmt.Errorf("invalid operation record %s: missing required fields", targetPath)
	}
	if filepath.Clean(rec.DBPath) != filepath.Clean(absDBPath) {
		return nil, fmt.Errorf("operation record %s belongs to %s, not %s", targetPath, rec.DBPath, absDBPath)
	}
	if targetPath != markerPath && ptr.OpID != "" && rec.OpID != ptr.OpID {
		return nil, fmt.Errorf("state file %s belongs to operation %s, but %s was interrupted; put back the state file of that operation", targetPath, rec.OpID, ptr.OpID)
	}
	return &rec, nil
}

func checkSourceRegularSet(absPath string) (fileIdent, []string, int64, error) {
	info, err := os.Lstat(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileIdent{}, nil, 0, fmt.Errorf("%w: %s", ErrDatabaseNotFound, absPath)
		}
		return fileIdent{}, nil, 0, fmt.Errorf("stat database %s: %w", absPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fileIdent{}, nil, 0, fmt.Errorf("%w: %s is not a regular file", ErrDatabaseUnrecognized, absPath)
	}
	if info.Size() == 0 {
		return fileIdent{}, nil, 0, fmt.Errorf("%w: %s is 0 bytes", ErrDatabaseEmpty, absPath)
	}
	id, err := fileIdentity(absPath)
	if err != nil {
		return fileIdent{}, nil, 0, err
	}

	files := []string{absPath}
	totalSize := info.Size()
	for _, side := range sidecarPaths(absPath) {
		sinfo, exists, err := statRegularOptional(side)
		if err != nil {
			return fileIdent{}, nil, 0, err
		}
		if exists {
			files = append(files, side)
			totalSize += sinfo.Size()
		}
	}
	return id, files, totalSize, nil
}

type spaceRequirement struct {
	label string
	dir   string
	need  uint64
}

func checkDiskSpaceRequirements(dbDir, backupDir, workBaseDir string, sourceSetBytes int64) error {
	if sourceSetBytes < 0 {
		sourceSetBytes = 0
	}
	s := uint64(sourceSetBytes)
	backupNeed := s + (s / 20) + minBackupMarginBytes
	workNeed := 2*s + minWorkMarginBytes
	targetNeed := s + (s / 5) + minTargetMarginBytes

	return checkSpaceRequirements([]spaceRequirement{
		{"backup-dir", backupDir, backupNeed},
		{"work-dir", workBaseDir, workNeed},
		{"db-dir", dbDir, targetNeed},
	})
}

func checkSpaceRequirements(reqs []spaceRequirement) error {
	perFSNeed := make(map[string]uint64)
	perFSAvail := make(map[string]uint64)
	perFSLabels := make(map[string][]string)
	for _, r := range reqs {
		sp, err := availableSpace(r.dir)
		if err != nil {
			return fmt.Errorf("check free space for %s (%s): %w", r.label, r.dir, err)
		}
		if r.need > ^uint64(0)-perFSNeed[sp.FSKey] {
			return ErrDatabaseInsufficientSpace
		}
		perFSNeed[sp.FSKey] += r.need
		perFSAvail[sp.FSKey] = sp.AvailBytes
		perFSLabels[sp.FSKey] = append(perFSLabels[sp.FSKey], r.label)
	}

	for fsKey, need := range perFSNeed {
		avail := perFSAvail[fsKey]
		if avail < need {
			return fmt.Errorf("%w: need at least %d bytes free for %s, only %d bytes available",
				ErrDatabaseInsufficientSpace, need, strings.Join(perFSLabels[fsKey], "+"), avail)
		}
	}
	return nil
}

func ensureEmptyOrNewDir(dir string, perm os.FileMode) error {
	return ensureDirSynced(dir, perm, syncDir)
}

func ensureDirSynced(dir string, perm os.FileMode, syncDir func(string) error) (err error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		ancestor := existingAncestorDir(filepath.Dir(dir))
		var missing []string
		for current := filepath.Clean(dir); current != ancestor; current = filepath.Dir(current) {
			missing = append(missing, current)
		}
		// Remove only empty directories we created, so a retry repeats any failed sync.
		created := make([]os.FileInfo, len(missing))
		defer func() {
			if err == nil {
				return
			}
			for i, path := range missing {
				if created[i] == nil {
					continue
				}
				current, statErr := os.Lstat(path)
				if statErr != nil || !os.SameFile(created[i], current) {
					err = errors.Join(err, statErr)
					continue
				}
				if removeErr := syscall.Rmdir(path); removeErr != nil {
					err = errors.Join(err, fmt.Errorf("remove directory %s: %w", path, removeErr))
				}
			}
		}()
		for i := len(missing) - 1; i >= 0; i-- {
			if err := os.Mkdir(missing[i], perm); err != nil {
				return fmt.Errorf("create directory %s: %w", missing[i], err)
			}
			created[i], err = os.Lstat(missing[i])
			if err != nil {
				return err
			}
		}
		if err := os.Chmod(dir, perm); err != nil {
			return fmt.Errorf("chmod directory %s: %w", dir, err)
		}
		for _, path := range missing {
			if err := syncDir(path); err != nil {
				return err
			}
		}
		return syncDir(ancestor)
	}
	if err != nil {
		return fmt.Errorf("stat directory %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s must be a directory (not a file or symlink)", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", dir, err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("directory %s is not empty; choose a fresh empty directory", dir)
	}
	if err := os.Chmod(dir, perm); err != nil {
		return fmt.Errorf("chmod directory %s: %w", dir, err)
	}
	return nil
}

// openPlainSQLite opens an unencrypted SQLite database exclusively for the offline migrator.
func openPlainSQLite(path string, exclusive bool) (*sql.DB, error) {
	dsn, err := buildSQLiteURI(path, "rw")
	if err != nil {
		return nil, err
	}
	drv := &sqlite3.SQLiteDriver{
		KeyHook: func(conn *sqlite3.SQLiteConn) error {
			for _, p := range []string{
				"PRAGMA cipher_memory_security = ON",
				"PRAGMA temp_store = MEMORY",
				"PRAGMA busy_timeout = 5000",
			} {
				if _, err := conn.Exec(p, nil); err != nil {
					return fmt.Errorf("execute %s: %w", p, err)
				}
			}
			probe := probeCipherEngine(conn)
			// Unkeyed (plain) connections do not attach a cipher_provider until sqlite3_key is called;
			// verify SQLCipher 4 build and compile options here (full provider check runs on keyed connections).
			if probe.cipherVersionErr != nil || !strings.HasPrefix(probe.cipherVersion, "4.") {
				return fmt.Errorf("%w (cipher_version=%q)", ErrDatabaseEngineInvalid, probe.cipherVersion)
			}
			if probe.tempStoreErr != nil || probe.tempStore != "2" {
				return fmt.Errorf("%w (temp_store=%q)", ErrDatabaseEngineInvalid, probe.tempStore)
			}
			if probe.compileOptionsErr != nil || !probe.compileOptions["HAS_CODEC"] || !probe.compileOptions["TEMP_STORE=3"] {
				return fmt.Errorf("%w (missing required compile options HAS_CODEC/TEMP_STORE=3)", ErrDatabaseEngineInvalid)
			}
			return nil
		},
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			if exclusive {
				if _, err := conn.Exec("PRAGMA locking_mode = EXCLUSIVE", nil); err != nil {
					return fmt.Errorf("enable locking_mode=EXCLUSIVE: %w", err)
				}
			}
			return nil
		},
	}
	db := sql.OpenDB(&sqlCipherConnector{dsn: dsn, drv: drv})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open plain sqlite %s: %w", path, err)
	}
	return db, nil
}

// openEncryptedForMaintenance opens an encrypted SQLCipher 4 database WITHOUT switching to WAL.
func openEncryptedForMaintenance(path string, key []byte, exclusive bool, readOnly bool) (*sql.DB, *sqlCipherConnector, error) {
	mode := "rw"
	if readOnly {
		mode = "ro"
	}
	dsn, err := buildSQLiteURI(path, mode)
	if err != nil {
		return nil, nil, err
	}
	if readOnly {
		dsn += "&immutable=1"
	}
	holder := &sqlCipherConnector{
		dsn:     dsn,
		keyCopy: bytes.Clone(key),
	}
	holder.drv = &sqlite3.SQLiteDriver{
		KeyHook: func(conn *sqlite3.SQLiteConn) error {
			k, err := holder.keyBytes()
			if err != nil {
				return err
			}
			defer clear(k)
			if err := conn.Key(k); err != nil {
				return sanitizeKeyError(fmt.Errorf("apply database key: %w", err), k)
			}
			pragmas := []string{
				"PRAGMA cipher_compatibility = 4",
				"PRAGMA cipher_memory_security = ON",
				"PRAGMA temp_store = MEMORY",
				"PRAGMA busy_timeout = 5000",
			}
			if readOnly {
				pragmas = append(pragmas, "PRAGMA query_only = ON")
			}
			for _, p := range pragmas {
				if _, err := conn.Exec(p, nil); err != nil {
					return sanitizeKeyError(fmt.Errorf("execute %s: %w", p, err), k)
				}
			}
			probe := probeCipherEngine(conn)
			if err := validateEngineProbe(&probe); err != nil {
				return err
			}
			if _, err := queryStringSet(conn, "SELECT name FROM sqlite_schema WHERE type = 'table'"); err != nil {
				return sanitizeKeyError(fmt.Errorf("verify database key and format: %w", err), k)
			}
			return nil
		},
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			if exclusive && !readOnly {
				if _, err := conn.Exec("PRAGMA locking_mode = EXCLUSIVE", nil); err != nil {
					return fmt.Errorf("enable locking_mode=EXCLUSIVE: %w", err)
				}
			}
			return nil
		},
	}
	db := sql.OpenDB(holder)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(context.Background()); err != nil {
		_ = db.Close()
		holder.zeroKey()
		return nil, nil, sanitizeKeyError(fmt.Errorf("open encrypted database %s: %w", path, err), key)
	}
	return db, holder, nil
}

// openSourceDB opens the source database (plain for convert, encrypted under oldDBKey for rotate-key).
func openSourceDB(path string, op DBOperationKind, oldDBKey []byte, exclusive bool) (*sql.DB, func() error, error) {
	if op == OpConvert {
		db, err := openPlainSQLite(path, exclusive)
		if err != nil {
			return nil, nil, err
		}
		return db, db.Close, nil
	}
	db, holder, err := openEncryptedForMaintenance(path, oldDBKey, exclusive, false)
	if err != nil {
		return nil, nil, err
	}
	return db, func() error {
		cerr := db.Close()
		holder.zeroKey()
		return cerr
	}, nil
}

// testEncryptedOnPrivateCopy checks whether absPath (with any -wal/-journal) is a valid
// encrypted BlazeLog database under key WITHOUT touching the original files.
func testEncryptedOnPrivateCopy(absPath string, key []byte) error {
	probe := NewSQLiteStorage(absPath, nil, key)
	defer probe.Close()
	return probe.validateWithPrivateCopy(absPath)
}

// lockSource keeps other SQLite programs from changing the original until unlock is called.
// A program that opened the file earlier cannot write to it after the rename: with a journal
// on disk, SQLite refuses a moved file.
func lockSource(ctx context.Context, rec *OperationRecord, oldDBKey []byte) (unlock func() error, err error) {
	db, closeFn, err := openSourceDB(rec.DBPath, rec.Operation, oldDBKey, true)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		return nil, errors.Join(err, closeFn())
	}
	return closeFn, nil
}

func assertNoSidecars(path string) error {
	for _, side := range sidecarPaths(path) {
		if _, err := os.Lstat(side); err == nil {
			return fmt.Errorf("unexpected sidecar file remains on disk: %s", side)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat sidecar %s: %w", side, err)
		}
	}
	return nil
}

func removeFileAndSidecars(path string) error {
	var errs []error
	for _, p := range append([]string{path}, sidecarPaths(path)...) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove %s: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

// recoverAndCheckpointToDelete lets SQLite recover any WAL/journal, checkpoints WAL with TRUNCATE
// verifying busy==0 and zero remaining frames, switches to journal_mode=DELETE, checks logical_digest,
// closes all handles, and verifies zero sidecars remain. Never deletes WAL manually.
// The returned checksum is taken before the lock is released, so it cannot cover a later commit.
func recoverAndCheckpointToDelete(ctx context.Context, path string, op DBOperationKind, oldDBKey []byte, exclusive bool, expectedLogicalDigest string) (sha string, size int64, err error) {
	db, closeFn, err := openSourceDB(path, op, oldDBKey, exclusive)
	if err != nil {
		return "", 0, err
	}

	var jm string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm); err != nil {
		closeFn()
		return "", 0, sanitizeKeyError(fmt.Errorf("read journal_mode: %w", err), oldDBKey)
	}
	if strings.EqualFold(jm, "wal") {
		var busy, logFrames, checkpointed int
		if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
			closeFn()
			return "", 0, sanitizeKeyError(fmt.Errorf("wal_checkpoint(TRUNCATE): %w", err), oldDBKey)
		}
		if busy != 0 || logFrames < 0 || checkpointed != logFrames {
			closeFn()
			return "", 0, fmt.Errorf("wal_checkpoint(TRUNCATE) incomplete or busy (busy=%d log=%d checkpointed=%d)", busy, logFrames, checkpointed)
		}
		// Second TRUNCATE pass confirms zero frames remain in the WAL.
		if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
			closeFn()
			return "", 0, sanitizeKeyError(fmt.Errorf("verify empty wal_checkpoint(TRUNCATE): %w", err), oldDBKey)
		}
		if busy != 0 || logFrames != 0 || checkpointed != 0 {
			closeFn()
			return "", 0, fmt.Errorf("wal_checkpoint(TRUNCATE) left uncheckpointed frames (busy=%d log=%d checkpointed=%d)", busy, logFrames, checkpointed)
		}
	}

	var newMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = DELETE").Scan(&newMode); err != nil {
		_ = closeFn()
		return "", 0, sanitizeKeyError(fmt.Errorf("switch to journal_mode=DELETE: %w", err), oldDBKey)
	}
	if !strings.EqualFold(newMode, "delete") {
		_ = closeFn()
		return "", 0, fmt.Errorf("failed to switch journal_mode to DELETE (got %q)", newMode)
	}
	// A killed process can leave an empty -journal. SQLite ignores it when reading and unlinks it
	// only when it commits a write, so store the unchanged user_version once.
	if _, hasJournal, err := statRegularOptional(path + "-journal"); err != nil {
		_ = closeFn()
		return "", 0, err
	} else if hasJournal {
		var userVersion int64
		err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion)
		if err == nil {
			_, err = db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", userVersion))
		}
		if err != nil {
			_ = closeFn()
			return "", 0, sanitizeKeyError(fmt.Errorf("clear leftover rollback journal: %w", err), oldDBKey)
		}
	}

	if err := checkSQLiteIntegrity(ctx, db); err != nil {
		closeFn()
		return "", 0, sanitizeKeyError(err, oldDBKey)
	}
	if op == OpRotateKey {
		if err := checkCipherIntegrity(ctx, db); err != nil {
			closeFn()
			return "", 0, sanitizeKeyError(err, oldDBKey)
		}
	}

	snap, err := computeLogicalSnapshot(ctx, db)
	if err != nil {
		closeFn()
		return "", 0, sanitizeKeyError(err, oldDBKey)
	}
	if expectedLogicalDigest != "" && snap.LogicalDigest != expectedLogicalDigest {
		closeFn()
		return "", 0, fmt.Errorf("logical state mismatch after recovery/checkpoint (expected digest %s, got %s)", expectedLogicalDigest, snap.LogicalDigest)
	}

	sha, size, err = hashFileViaVFS(path)
	if err != nil {
		closeFn()
		return "", 0, fmt.Errorf("hash checkpointed database: %w", err)
	}
	if err := closeFn(); err != nil {
		return "", 0, sanitizeKeyError(fmt.Errorf("close database after checkpoint: %w", err), oldDBKey)
	}

	if err := assertNoSidecars(path); err != nil {
		return "", 0, err
	}
	if err := syncFilePath(path); err != nil {
		return "", 0, err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return "", 0, err
	}
	return sha, size, nil
}

func canonicalManifestPayload(m *BackupManifest) ([]byte, error) {
	cp := *m
	cp.MAC = ""
	return json.Marshal(cp)
}

func loadAndVerifyBackupManifest(backupDir string, backupKey []byte, allowUnencrypted bool) (*BackupManifest, string, error) {
	manifestPath := filepath.Join(backupDir, backupManifestName)
	if _, exists, err := statRegularOptional(manifestPath); err != nil {
		return nil, "", fmt.Errorf("stat backup manifest %s: %w", manifestPath, err)
	} else if !exists {
		return nil, "", fmt.Errorf("backup manifest %s not found", manifestPath)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("read backup manifest %s: %w", manifestPath, err)
	}
	manifestHashBytes := sha256.Sum256(raw)
	manifestSHA := hex.EncodeToString(manifestHashBytes[:])

	var m BackupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("parse backup manifest %s: %w", manifestPath, err)
	}
	if m.Version != backupManifestVersion || m.OpID == "" || !isSafeBaseName(m.SourceDBName) || len(m.Files) == 0 {
		return nil, "", fmt.Errorf("incomplete or invalid backup manifest %s", manifestPath)
	}
	if m.Encrypted {
		if len(backupKey) == 0 {
			return nil, "", errors.New("backup is encrypted; BLAZELOG_BACKUP_KEY is required")
		}
		payload, err := canonicalManifestPayload(&m)
		if err != nil {
			return nil, "", err
		}
		if err := verifyManifestMAC(payload, backupKey, m.MACSaltHex, m.MAC); err != nil {
			return nil, "", sanitizeKeyError(err, backupKey)
		}
	} else {
		if len(backupKey) > 0 {
			return nil, "", errors.New("BLAZELOG_BACKUP_KEY was provided, but backup manifest marks backup unencrypted; refusing possible downgrade")
		}
		if !allowUnencrypted {
			return nil, "", errors.New("backup is unencrypted; pass --unencrypted-backup explicitly to accept an unencrypted backup")
		}
	}

	seenNames := make(map[string]bool, len(m.Files))
	hasMainDB := false
	for _, fe := range m.Files {
		if !isSafeBaseName(fe.Name) || !isSafeBaseName(fe.StoredName) {
			return nil, "", fmt.Errorf("invalid file name in backup manifest: %q / %q", fe.Name, fe.StoredName)
		}
		if seenNames[fe.Name] {
			return nil, "", fmt.Errorf("duplicate file entry %q in backup manifest", fe.Name)
		}
		seenNames[fe.Name] = true
		if fe.Name == m.SourceDBName {
			hasMainDB = true
		}
		p := filepath.Join(backupDir, fe.StoredName)
		if _, exists, err := statRegularOptional(p); err != nil {
			return nil, "", fmt.Errorf("stat backup file %s: %w", fe.StoredName, err)
		} else if !exists {
			return nil, "", fmt.Errorf("backup file %s missing", fe.StoredName)
		}
		gotSHA, _, err := hashRegularFile(p)
		if err != nil {
			return nil, "", fmt.Errorf("verify backup file %s: %w", fe.StoredName, err)
		}
		if gotSHA != fe.StoredSHA256 {
			return nil, "", fmt.Errorf("backup file %s checksum mismatch (expected %s, got %s)", fe.StoredName, fe.StoredSHA256, gotSHA)
		}
	}
	if !hasMainDB {
		return nil, "", fmt.Errorf("backup manifest missing main database file %q", m.SourceDBName)
	}
	return &m, manifestSHA, nil
}

func restoreBackupSet(ctx context.Context, backupDir, dstDir string, m *BackupManifest, backupKey []byte) error {
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return fmt.Errorf("create restore directory %s: %w", dstDir, err)
	}
	if err := os.Chmod(dstDir, 0o700); err != nil {
		return fmt.Errorf("chmod restore directory %s: %w", dstDir, err)
	}
	for _, fe := range m.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !isSafeBaseName(fe.Name) || !isSafeBaseName(fe.StoredName) {
			return fmt.Errorf("invalid file name in backup manifest: %q / %q", fe.Name, fe.StoredName)
		}
		src := filepath.Join(backupDir, fe.StoredName)
		if _, exists, err := statRegularOptional(src); err != nil {
			return fmt.Errorf("stat backup file %s: %w", fe.StoredName, err)
		} else if !exists {
			return fmt.Errorf("backup file %s missing", fe.StoredName)
		}
		dst := filepath.Join(dstDir, fe.Name)
		var plainSHA, storedSHA string
		var plainSize int64
		var err error
		if m.Encrypted {
			plainSHA, storedSHA, plainSize, err = decryptFileToFile(src, dst, backupKey, m.OpID, fe.Name)
			if err != nil {
				return sanitizeKeyError(err, backupKey)
			}
			if storedSHA != fe.StoredSHA256 {
				return fmt.Errorf("backup file %s stored checksum mismatch during restore", fe.StoredName)
			}
		} else {
			f, oerr := os.Open(src)
			if oerr != nil {
				return fmt.Errorf("open backup file %s: %w", src, oerr)
			}
			plainSHA, plainSize, err = copyStreamToFile(f, dst)
			_ = f.Close()
			if err != nil {
				return err
			}
		}
		if plainSize != fe.Size || plainSHA != fe.PlainSHA256 {
			return fmt.Errorf("restored file %s failed integrity verification (size %d vs %d, sha mismatch=%v)",
				fe.Name, plainSize, fe.Size, plainSHA != fe.PlainSHA256)
		}
	}
	return syncDir(dstDir)
}

func writeColdCopy(ctx context.Context, absDBPath, backupDir string, rec *OperationRecord, sourceFiles []string, backupKey []byte) error {
	var manifestFiles []BackupFileEntry
	var recSourceFiles []SourceFileHash

	for _, srcPath := range sourceFiles {
		if err := ctx.Err(); err != nil {
			return err
		}
		baseName := filepath.Base(srcPath)
		info, err := os.Lstat(srcPath)
		if err != nil {
			return fmt.Errorf("stat source file %s: %w", srcPath, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is not a regular file", ErrDatabaseUnrecognized, srcPath)
		}

		// Read source via VFS for main DB (and regular open for sidecars).
		var reader io.ReadCloser
		if srcPath == absDBPath {
			reader, err = sqlite3.OpenVFSReader(srcPath)
		} else {
			reader, err = os.Open(srcPath)
		}
		if err != nil {
			return fmt.Errorf("open source %s for cold copy: %w", srcPath, err)
		}

		var entry BackupFileEntry
		entry.Name = baseName
		entry.Mode = uint32(info.Mode().Perm())

		if rec.BackupEncrypted {
			entry.StoredName = baseName + ".enc"
			dstPath := filepath.Join(backupDir, entry.StoredName)
			plainSHA, storedSHA, plainSize, cerr := encryptStreamToFile(reader, dstPath, backupKey, rec.OpID, baseName)
			_ = reader.Close()
			if cerr != nil {
				return sanitizeKeyError(cerr, backupKey)
			}
			entry.Size = plainSize
			entry.PlainSHA256 = plainSHA
			entry.StoredSHA256 = storedSHA
		} else {
			entry.StoredName = baseName
			dstPath := filepath.Join(backupDir, entry.StoredName)
			plainSHA, plainSize, cerr := copyStreamToFile(reader, dstPath)
			_ = reader.Close()
			if cerr != nil {
				return cerr
			}
			entry.Size = plainSize
			entry.PlainSHA256 = plainSHA
			entry.StoredSHA256 = plainSHA
		}

		// Re-hash original right after copy to detect any concurrent modification.
		var recheckSHA string
		var recheckSize int64
		if srcPath == absDBPath {
			recheckSHA, recheckSize, err = hashFileViaVFS(srcPath)
		} else {
			recheckSHA, recheckSize, err = hashRegularFile(srcPath)
		}
		if err != nil {
			return fmt.Errorf("re-verify source file %s after cold copy: %w", srcPath, err)
		}
		if recheckSize != entry.Size || recheckSHA != entry.PlainSHA256 {
			return fmt.Errorf("%w: source file %s changed during cold copy (another process is still writing to the database)", ErrDatabaseOperationInProgress, srcPath)
		}

		manifestFiles = append(manifestFiles, entry)
		recSourceFiles = append(recSourceFiles, SourceFileHash{
			Name:   entry.Name,
			Size:   entry.Size,
			SHA256: entry.PlainSHA256,
		})
	}

	manifest := BackupManifest{
		Version:      backupManifestVersion,
		OpID:         rec.OpID,
		Operation:    rec.Operation,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339Nano),
		Encrypted:    rec.BackupEncrypted,
		SourceDBName: filepath.Base(absDBPath),
		SourceUID:    rec.SourceUID,
		SourceGID:    rec.SourceGID,
		OldKeyID:     rec.OldKeyID,
		Files:        manifestFiles,
	}
	if rec.BackupEncrypted {
		salt := make([]byte, backupSaltSize)
		if _, err := rand.Read(salt); err != nil {
			return fmt.Errorf("generate manifest MAC salt: %w", err)
		}
		manifest.MACSaltHex = hex.EncodeToString(salt)
		payload, err := canonicalManifestPayload(&manifest)
		if err != nil {
			return err
		}
		manifest.MAC = computeManifestMAC(payload, backupKey, salt)
	}

	manifestPath := filepath.Join(backupDir, backupManifestName)
	if err := writeJSONAtomic(manifestPath, &manifest); err != nil {
		return fmt.Errorf("write backup manifest: %w", err)
	}

	// Verify completeness and sums from the written manifest on disk.
	_, manifestSHA, err := loadAndVerifyBackupManifest(backupDir, backupKey, !rec.BackupEncrypted)
	if err != nil {
		return fmt.Errorf("verify cold backup: %w", err)
	}
	rec.SourceFiles = recSourceFiles
	rec.BackupManifestSHA256 = manifestSHA
	return nil
}

// exportToStaging exports cleanRestoredDB via ATTACH DATABASE ? AS target KEY ? + sqlcipher_export
// into a brand-new private file in the target database directory with journal_mode=DELETE.
func exportToStaging(ctx context.Context, cleanRestoredDB, stagingPath string, op DBOperationKind, oldDBKey, newDBKey []byte) error {
	if err := removeFileAndSidecars(stagingPath); err != nil {
		return err
	}
	f, err := os.OpenFile(stagingPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create staging file %s: %w", stagingPath, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(stagingPath)
		return fmt.Errorf("close staging file %s: %w", stagingPath, err)
	}

	srcDB, closeFn, err := openSourceDB(cleanRestoredDB, op, oldDBKey, false)
	if err != nil {
		_ = removeFileAndSidecars(stagingPath)
		return err
	}

	uv, appID, av, err := queryDBPragmas(ctx, srcDB)
	if err != nil {
		_ = closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return err
	}

	// Bind both path and key ([]byte) as SQL parameters; key never enters SQL text, URI, or Go string.
	if _, err := srcDB.ExecContext(ctx, "ATTACH DATABASE ? AS target KEY ?", stagingPath, newDBKey); err != nil {
		_ = closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return sanitizeKeyError(fmt.Errorf("ATTACH target database: %w", err), oldDBKey, newDBKey)
	}

	// Configure SQLCipher 4, DELETE journal mode (no WAL during export), and auto_vacuum before creating tables.
	preExportPragmas := []string{
		"PRAGMA target.cipher_compatibility = 4",
		"PRAGMA target.cipher_memory_security = ON",
		"PRAGMA target.journal_mode = DELETE",
		fmt.Sprintf("PRAGMA target.auto_vacuum = %d", av),
	}
	for _, p := range preExportPragmas {
		if _, err := srcDB.ExecContext(ctx, p); err != nil {
			_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
			closeFn()
			_ = removeFileAndSidecars(stagingPath)
			return sanitizeKeyError(fmt.Errorf("execute %s: %w", p, err), oldDBKey, newDBKey)
		}
	}

	if _, err := srcDB.ExecContext(ctx, "SELECT sqlcipher_export('target')"); err != nil {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return sanitizeKeyError(fmt.Errorf("sqlcipher_export: %w", err), oldDBKey, newDBKey)
	}

	// Explicitly carry over user_version and application_id (validated int64 integers).
	if _, err := srcDB.ExecContext(ctx, fmt.Sprintf("PRAGMA target.user_version = %d", uv)); err != nil {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return sanitizeKeyError(fmt.Errorf("set target user_version: %w", err), oldDBKey, newDBKey)
	}
	if _, err := srcDB.ExecContext(ctx, fmt.Sprintf("PRAGMA target.application_id = %d", appID)); err != nil {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return sanitizeKeyError(fmt.Errorf("set target application_id: %w", err), oldDBKey, newDBKey)
	}

	var gotUV, gotApp int64
	var gotAV int
	var gotJM string
	if err := srcDB.QueryRowContext(ctx, "PRAGMA target.user_version").Scan(&gotUV); err != nil || gotUV != uv {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return fmt.Errorf("verify target user_version (got %d, want %d): %w", gotUV, uv, err)
	}
	if err := srcDB.QueryRowContext(ctx, "PRAGMA target.application_id").Scan(&gotApp); err != nil || gotApp != appID {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return fmt.Errorf("verify target application_id (got %d, want %d): %w", gotApp, appID, err)
	}
	if err := srcDB.QueryRowContext(ctx, "PRAGMA target.auto_vacuum").Scan(&gotAV); err != nil || gotAV != av {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return fmt.Errorf("verify target auto_vacuum (got %d, want %d): %w", gotAV, av, err)
	}
	if err := srcDB.QueryRowContext(ctx, "PRAGMA target.journal_mode").Scan(&gotJM); err != nil || !strings.EqualFold(gotJM, "delete") {
		_, _ = srcDB.ExecContext(ctx, "DETACH DATABASE target")
		closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return fmt.Errorf("verify target journal_mode=DELETE (got %q): %w", gotJM, err)
	}

	if _, err := srcDB.ExecContext(ctx, "DETACH DATABASE target"); err != nil {
		_ = closeFn()
		_ = removeFileAndSidecars(stagingPath)
		return sanitizeKeyError(fmt.Errorf("DETACH target database: %w", err), oldDBKey, newDBKey)
	}
	if err := closeFn(); err != nil {
		_ = removeFileAndSidecars(stagingPath)
		return sanitizeKeyError(fmt.Errorf("close source after export: %w", err), oldDBKey, newDBKey)
	}

	if err := assertNoSidecars(stagingPath); err != nil {
		return err
	}
	if err := syncFilePath(stagingPath); err != nil {
		return err
	}
	return syncDir(filepath.Dir(stagingPath))
}

// verifyStagingTarget performs Step 7: fresh open under newDBKey, plaintext header absence,
// cipher/sqlite/FK integrity, direct lock-step comparison against cleanRestoredDB, SSH check,
// old-key rejection proof for rotation, owner/mode enforcement, and fsync.
func verifyStagingTarget(ctx context.Context, cleanRestoredDB, stagingPath string, rec *OperationRecord, oldDBKey, newDBKey, masterKey []byte) error {
	header, err := sqlite3.ReadFileHeader(stagingPath, len(sqlitePlainHeader))
	if err != nil {
		return fmt.Errorf("read staging header: %w", err)
	}
	if len(header) == len(sqlitePlainHeader) && bytes.Equal(header, sqlitePlainHeader) {
		return errors.New("exported staging file still starts with plaintext SQLite header")
	}

	dstDB, dstHolder, err := openEncryptedForMaintenance(stagingPath, newDBKey, false, false)
	if err != nil {
		return sanitizeKeyError(fmt.Errorf("reopen exported target with BLAZELOG_DB_KEY: %w", err), newDBKey)
	}
	defer func() {
		_ = dstDB.Close()
		dstHolder.zeroKey()
	}()

	valRes, err := validateBlazeLogSchema(ctx, dstDB, masterKey, rec.AllowExistingFKOrphans, true)
	if err != nil {
		return sanitizeKeyError(fmt.Errorf("validate exported target schema: %w", err), newDBKey, masterKey)
	}
	if valRes.SchemaVersion != rec.SchemaVersion {
		return fmt.Errorf("target schema version mismatch: expected %d, got %d", rec.SchemaVersion, valRes.SchemaVersion)
	}
	if valRes.FKViolationsDigest != rec.AllowedFKViolationsDigest {
		return errors.New("target foreign_key_check set differs from source")
	}
	if valRes.SSHCredentialsOK != rec.SSHCredentialsCount {
		return fmt.Errorf("target SSH credentials count mismatch: expected %d, got %d", rec.SSHCredentialsCount, valRes.SSHCredentialsOK)
	}

	// Direct lock-step cell-by-cell comparison against cleanRestoredDB.
	srcDB, closeSrc, err := openSourceDB(cleanRestoredDB, rec.Operation, oldDBKey, false)
	if err != nil {
		return sanitizeKeyError(fmt.Errorf("reopen restored source for full comparison: %w", err), oldDBKey)
	}
	cmpErr := compareDatabasesFull(ctx, srcDB, dstDB)
	srcCloseErr := closeSrc()
	if cmpErr != nil {
		return fmt.Errorf("full source-to-target content comparison failed: %w", cmpErr)
	}
	if srcCloseErr != nil {
		return fmt.Errorf("close restored source after comparison: %w", srcCloseErr)
	}

	snap, err := computeLogicalSnapshot(ctx, dstDB)
	if err != nil {
		return fmt.Errorf("compute target logical snapshot: %w", err)
	}
	if snap.LogicalDigest != rec.LogicalDigest {
		return fmt.Errorf("target logical digest mismatch (expected %s, got %s)", rec.LogicalDigest, snap.LogicalDigest)
	}

	if err := dstDB.Close(); err != nil {
		dstHolder.zeroKey()
		return sanitizeKeyError(fmt.Errorf("close staging target after verification: %w", err), newDBKey)
	}
	dstHolder.zeroKey()

	// For key rotation, prove that oldDBKey cannot open the new target and still opens the old copy.
	if rec.Operation == OpRotateKey {
		if oldTryDB, oldTryHolder, oerr := openEncryptedForMaintenance(stagingPath, oldDBKey, false, true); oerr == nil {
			_ = oldTryDB.Close()
			oldTryHolder.zeroKey()
			return errors.New("key rotation verification failed: BLAZELOG_OLD_DB_KEY unexpectedly opened the new database")
		}
		oldCheckDB, oldCheckHolder, oerr := openEncryptedForMaintenance(cleanRestoredDB, oldDBKey, false, true)
		if oerr != nil {
			return sanitizeKeyError(fmt.Errorf("key rotation verification failed: BLAZELOG_OLD_DB_KEY no longer opens the verified old copy: %w", oerr), oldDBKey)
		}
		_ = oldCheckDB.Close()
		oldCheckHolder.zeroKey()
	}

	if err := assertNoSidecars(stagingPath); err != nil {
		return fmt.Errorf("staging target sidecar check: %w", err)
	}
	if err := assertNoSidecars(rec.DBPath); err != nil {
		return fmt.Errorf("source sidecar check before swap: %w", err)
	}
	if err := ensureOwnerAndMode(stagingPath, rec.SourceUID, rec.SourceGID, 0o600); err != nil {
		return err
	}
	if err := syncFilePath(stagingPath); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(stagingPath)); err != nil {
		return err
	}

	targetSHA, targetSize, err := hashRegularFile(stagingPath)
	if err != nil {
		return fmt.Errorf("hash verified staging target: %w", err)
	}
	rec.TargetCleanSHA256 = targetSHA
	rec.TargetCleanSize = targetSize
	return nil
}

// runStartupTrialOnCopy copies dbPath into <workOpDir>/startup-trial/, runs full SQLiteStorage.Open()
// + Migrate() + integrity/FK/SSH verification, and discards the trial copy.
func runStartupTrialOnCopy(ctx context.Context, dbPath, workOpDir string, rec *OperationRecord, newDBKey, masterKey []byte) error {
	trialDir := filepath.Join(workOpDir, "startup-trial")
	_ = os.RemoveAll(trialDir)
	if err := os.MkdirAll(trialDir, 0o700); err != nil {
		return fmt.Errorf("create startup trial directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(trialDir) }()

	trialDBPath := filepath.Join(trialDir, filepath.Base(dbPath))
	src, err := sqlite3.OpenVFSReader(dbPath)
	if err != nil {
		return fmt.Errorf("open db for startup trial copy: %w", err)
	}
	_, _, copyErr := copyStreamToFile(src, trialDBPath)
	_ = src.Close()
	if copyErr != nil {
		return fmt.Errorf("copy db for startup trial: %w", copyErr)
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		if _, exists, serr := statRegularOptional(dbPath + suffix); serr != nil {
			return fmt.Errorf("stat %s for startup trial: %w", suffix, serr)
		} else if exists {
			if _, _, cerr := copyRegularFileWithHash(dbPath+suffix, trialDBPath+suffix); cerr != nil {
				return fmt.Errorf("copy %s for startup trial: %w", suffix, cerr)
			}
		}
	}

	trialStore := NewSQLiteStorage(trialDBPath, masterKey, newDBKey)
	if err := trialStore.Open(); err != nil {
		return sanitizeKeyError(fmt.Errorf("startup trial Open() failed: %w", err), newDBKey, masterKey)
	}
	defer trialStore.Close()

	if err := trialStore.Migrate(); err != nil {
		return sanitizeKeyError(fmt.Errorf("startup trial Migrate() failed: %w", err), newDBKey, masterKey)
	}
	if err := checkCipherIntegrity(ctx, trialStore.DB()); err != nil {
		return fmt.Errorf("startup trial cipher_integrity_check: %w", err)
	}
	if err := checkSQLiteIntegrity(ctx, trialStore.DB()); err != nil {
		return fmt.Errorf("startup trial integrity_check: %w", err)
	}
	// After Migrate(), schema is at latest version (migration 6 has cleaned any project_id orphans).
	// If the user did not allow legacy non-migration-6 FK orphans, foreign_key_check must now be empty.
	_, _, fkErr := inspectForeignKeys(ctx, trialStore.DB(), len(migrations), rec.AllowExistingFKOrphans)
	if fkErr != nil {
		return fmt.Errorf("startup trial foreign_key_check after Migrate(): %w", fkErr)
	}
	if _, err := verifySSHCredentials(ctx, trialStore.DB(), masterKey); err != nil {
		return sanitizeKeyError(fmt.Errorf("startup trial SSH credentials check: %w", err), masterKey)
	}
	return nil
}

// ensureRestoredWorkCopy guarantees <rec.WorkDir>/restored/<db> exists and is clean (Step 4+5)
// by reusing an already-restored work copy when present or re-restoring from rec.BackupDir if absent.
func ensureRestoredWorkCopy(ctx context.Context, rec *OperationRecord, oldDBKey, backupKey, masterKey []byte, freshlyRestored bool) (string, error) {
	restoredDir := filepath.Join(rec.WorkDir, "restored")
	restoredDBPath := filepath.Join(restoredDir, filepath.Base(rec.DBPath))

	if rec.RestoredCleanSHA256 != "" {
		if sha, _, err := hashRegularFile(restoredDBPath); err == nil && sha == rec.RestoredCleanSHA256 {
			if err := assertNoSidecars(restoredDBPath); err == nil {
				return restoredDBPath, nil
			}
		}
	}

	if freshlyRestored {
		if _, exists, err := statRegularOptional(restoredDBPath); err == nil && exists {
			if _, _, err := recoverAndCheckpointToDelete(ctx, restoredDBPath, rec.Operation, oldDBKey, false, rec.LogicalDigest); err != nil {
				return "", err
			}
			return restoredDBPath, nil
		}
	}

	manifest, manifestSHA, err := loadAndVerifyBackupManifest(rec.BackupDir, backupKey, !rec.BackupEncrypted)
	if err != nil {
		return "", fmt.Errorf("verify backup before restoring work copy: %w", err)
	}
	if rec.BackupManifestSHA256 != "" && manifestSHA != rec.BackupManifestSHA256 {
		return "", fmt.Errorf("backup manifest digest mismatch (expected %s, got %s)", rec.BackupManifestSHA256, manifestSHA)
	}

	_ = os.RemoveAll(restoredDir)
	if err := os.MkdirAll(rec.WorkDir, 0o700); err != nil {
		return "", fmt.Errorf("create work directory %s: %w", rec.WorkDir, err)
	}
	if err := restoreBackupSet(ctx, rec.BackupDir, restoredDir, manifest, backupKey); err != nil {
		return "", fmt.Errorf("restore backup into work directory: %w", err)
	}

	db, closeFn, err := openSourceDB(restoredDBPath, rec.Operation, oldDBKey, false)
	if err != nil {
		return "", sanitizeKeyError(err, oldDBKey)
	}
	valRes, err := validateBlazeLogSchema(ctx, db, masterKey, rec.AllowExistingFKOrphans, rec.Operation == OpRotateKey)
	closeErr := closeFn()
	if err != nil {
		return "", sanitizeKeyError(err, oldDBKey, masterKey)
	}
	if closeErr != nil {
		return "", sanitizeKeyError(fmt.Errorf("close restored work copy: %w", closeErr), oldDBKey)
	}
	if rec.SchemaVersion != 0 && valRes.SchemaVersion != rec.SchemaVersion {
		return "", fmt.Errorf("restored work copy schema version mismatch (expected %d, got %d)", rec.SchemaVersion, valRes.SchemaVersion)
	}

	if _, _, err := recoverAndCheckpointToDelete(ctx, restoredDBPath, rec.Operation, oldDBKey, false, rec.LogicalDigest); err != nil {
		return "", err
	}
	return restoredDBPath, nil
}

// executeFromRecord drives the durable 10-step state machine from rec.Step to completion.
// Caller must already hold the exclusive .dblock on rec.DBPath.
func executeFromRecord(
	ctx context.Context,
	rec *OperationRecord,
	sourceFiles []string,
	oldDBKey, newDBKey, backupKey, masterKey []byte,
	warnf func(string, ...any),
	hooks *convertHooks,
) (*OperationResult, error) {
	started := time.Now()
	allKeys := [][]byte{oldDBKey, newDBKey, backupKey, masterKey}
	cleanOnErr := func(err error) error {
		if ctx.Err() != nil {
			err = errors.Join(err, safeRemoveWorkDir(rec.WorkDir))
		}
		return sanitizeKeyError(err, allKeys...)
	}

	restoredDir := filepath.Join(rec.WorkDir, "restored")
	restoredDBPath := filepath.Join(restoredDir, filepath.Base(rec.DBPath))
	freshlyRestored := false

	// Step 3: Cold copy of stopped source set to backup-dir.
	if rec.Step == StepLocked {
		if err := hooks.runBefore(StepColdCopyStarted); err != nil {
			return nil, cleanOnErr(err)
		}
		rec.Step = StepColdCopyStarted
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runAfter(StepColdCopyStarted); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runBefore(StepColdCopyVerified); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := writeColdCopy(ctx, rec.DBPath, rec.BackupDir, rec, sourceFiles, backupKey); err != nil {
			return nil, cleanOnErr(err)
		}
		rec.Step = StepColdCopyVerified
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runAfter(StepColdCopyVerified); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Step 4: Trial restore into private <work-dir>/blazelog-dbop-<op_id>/restored/ + full validation.
	if rec.Step == StepColdCopyVerified {
		if err := ctx.Err(); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runBefore(StepTrialRestoreVerified); err != nil {
			return nil, cleanOnErr(err)
		}
		manifest, manifestSHA, err := loadAndVerifyBackupManifest(rec.BackupDir, backupKey, !rec.BackupEncrypted)
		if err != nil {
			return nil, cleanOnErr(err)
		}
		if rec.BackupManifestSHA256 != "" && manifestSHA != rec.BackupManifestSHA256 {
			return nil, cleanOnErr(fmt.Errorf("backup manifest checksum changed (expected %s, got %s)", rec.BackupManifestSHA256, manifestSHA))
		}
		if rec.Operation == OpConvert {
			warnOut(warnf, "using work directory %s for temporary plaintext recovery copy; ensure it is on an encrypted filesystem", rec.WorkDir)
		}
		_ = os.RemoveAll(restoredDir)
		if err := os.MkdirAll(rec.WorkDir, 0o700); err != nil {
			return nil, cleanOnErr(fmt.Errorf("create work directory %s: %w", rec.WorkDir, err))
		}
		if err := restoreBackupSet(ctx, rec.BackupDir, restoredDir, manifest, backupKey); err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(err)
		}

		db, closeFn, err := openSourceDB(restoredDBPath, rec.Operation, oldDBKey, false)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("trial restore open failed: %w", err))
		}
		valRes, err := validateBlazeLogSchema(ctx, db, masterKey, rec.AllowExistingFKOrphans, rec.Operation == OpRotateKey)
		if err != nil {
			_ = closeFn()
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("trial restore validation failed: %w", err))
		}
		snap, err := computeLogicalSnapshot(ctx, db)
		closeErr := closeFn()
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("trial restore logical snapshot failed: %w", err))
		}
		if closeErr != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("close trial restore database: %w", closeErr))
		}

		rec.SchemaVersion = valRes.SchemaVersion
		rec.UserVersion = snap.UserVersion
		rec.ApplicationID = snap.ApplicationID
		rec.AutoVacuum = snap.AutoVacuum
		rec.LogicalDigest = snap.LogicalDigest
		rec.TableCounts = snap.TableCounts
		rec.AllowedFKViolationsDigest = valRes.FKViolationsDigest
		rec.FKViolationCounts = valRes.FKViolationCounts
		rec.SSHCredentialsCount = valRes.SSHCredentialsOK
		rec.Step = StepTrialRestoreVerified
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		freshlyRestored = true
		if err := hooks.runAfter(StepTrialRestoreVerified); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Step 5: Recovery & checkpoint to DELETE on restored copy and separately on original.
	if rec.Step == StepTrialRestoreVerified || rec.Step == StepOriginalCheckpointStarted {
		if err := hooks.runBefore(StepOriginalCheckpointStarted); err != nil {
			return nil, cleanOnErr(err)
		}
		var err error
		restoredDBPath, err = ensureRestoredWorkCopy(ctx, rec, oldDBKey, backupKey, masterKey, freshlyRestored)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("checkpoint restored copy: %w", err))
		}
		restoredCleanSHA, _, err := hashRegularFile(restoredDBPath)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("hash checkpointed restored copy: %w", err))
		}
		rec.RestoredCleanSHA256 = restoredCleanSHA

		if rec.Step == StepTrialRestoreVerified {
			rec.Step = StepOriginalCheckpointStarted
			if err := saveOpRecord(rec); err != nil {
				return nil, cleanOnErr(err)
			}
			if err := hooks.runAfter(StepOriginalCheckpointStarted); err != nil {
				return nil, cleanOnErr(err)
			}
		}

		if err := hooks.runBefore(StepCheckpointVerified); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := ctx.Err(); err != nil {
			return nil, cleanOnErr(err)
		}
		// Finish the live checkpoint before honoring cancellation again.
		origSHA, origSize, err := recoverAndCheckpointToDelete(context.WithoutCancel(ctx), rec.DBPath, rec.Operation, oldDBKey, true, rec.LogicalDigest)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("checkpoint original database (verified cold backup remains intact in %s; use 'blazelog db rollback' if recovery failed): %w", rec.BackupDir, err))
		}
		origID, err := fileIdentity(rec.DBPath)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(err)
		}
		rec.SourceCleanSHA256 = origSHA
		rec.SourceCleanSize = origSize
		rec.SourceCleanDev = origID.Dev
		rec.SourceCleanIno = origID.Ino
		rec.Step = StepCheckpointVerified
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runAfter(StepCheckpointVerified); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Step 6: Export from clean restored copy via ATTACH ? KEY ? + sqlcipher_export into staging file.
	if rec.Step == StepCheckpointVerified || rec.Step == StepExportStarted {
		if err := hooks.runBefore(StepExportStarted); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := verifyFileMatchesClean(rec.DBPath, rec.SourceCleanSHA256); err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("source database check before export: %w", err))
		}
		var err error
		restoredDBPath, err = ensureRestoredWorkCopy(ctx, rec, oldDBKey, backupKey, masterKey, false)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(err)
		}

		if rec.Step == StepCheckpointVerified {
			rec.Step = StepExportStarted
			if err := saveOpRecord(rec); err != nil {
				return nil, cleanOnErr(err)
			}
			if err := hooks.runAfter(StepExportStarted); err != nil {
				return nil, cleanOnErr(err)
			}
		}

		if err := hooks.runBefore(StepExportDone); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := exportToStaging(ctx, restoredDBPath, rec.StagingPath, rec.Operation, oldDBKey, newDBKey); err != nil {
			_ = removeFileAndSidecars(rec.StagingPath)
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(err)
		}
		rec.Step = StepExportDone
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runAfter(StepExportDone); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Step 7: Reopen staging target fresh under newDBKey, run full verification & cell-by-cell comparison.
	if rec.Step == StepExportDone {
		if err := hooks.runBefore(StepTargetVerified); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := verifyFileMatchesClean(rec.DBPath, rec.SourceCleanSHA256); err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(fmt.Errorf("source database check before target verification: %w", err))
		}
		var err error
		restoredDBPath, err = ensureRestoredWorkCopy(ctx, rec, oldDBKey, backupKey, masterKey, false)
		if err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(err)
		}
		if err := verifyStagingTarget(ctx, restoredDBPath, rec.StagingPath, rec, oldDBKey, newDBKey, masterKey); err != nil {
			_ = safeRemoveWorkDir(rec.WorkDir)
			return nil, cleanOnErr(err)
		}
		rec.Step = StepTargetVerified
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runAfter(StepTargetVerified); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Step 8: Identity re-check, single atomic rename(staging -> dbPath), fsync(dir).
	if rec.Step == StepTargetVerified || rec.Step == StepSwapPrepared {
		if err := hooks.runBefore(StepSwapPrepared); err != nil {
			return nil, cleanOnErr(err)
		}

		needRename := true
		prevTargetSHA := rec.TargetCleanSHA256
		prevTargetSize := rec.TargetCleanSize
		if rec.Step == StepSwapPrepared {
			if _, exists, serr := statRegularOptional(rec.DBPath); serr != nil {
				return nil, cleanOnErr(fmt.Errorf("interrupted during swap and %s check failed (%w); restore in isolation from %s", rec.DBPath, serr, rec.BackupDir))
			} else if !exists {
				return nil, cleanOnErr(fmt.Errorf("interrupted during swap and %s is missing; refusing automatic recovery — restore in isolation from verified backup %s", rec.DBPath, rec.BackupDir))
			}
			curSHA, _, hashErr := hashRegularFile(rec.DBPath)
			if hashErr != nil {
				return nil, cleanOnErr(fmt.Errorf("interrupted during swap and %s is unreadable (%w); refusing automatic recovery — restore in isolation from verified backup %s", rec.DBPath, hashErr, rec.BackupDir))
			}
			switch curSHA {
			case rec.TargetCleanSHA256:
				if err := syncDir(filepath.Dir(rec.DBPath)); err != nil {
					return nil, cleanOnErr(err)
				}
				needRename = false
			case rec.SourceCleanSHA256:
				if err := assertNoSidecars(rec.DBPath); err != nil {
					return nil, cleanOnErr(err)
				}
				if err := verifyRecordedBackup(rec, backupKey); err != nil {
					return nil, cleanOnErr(err)
				}
				var err error
				restoredDBPath, err = ensureRestoredWorkCopy(ctx, rec, oldDBKey, backupKey, masterKey, false)
				if err != nil {
					return nil, cleanOnErr(err)
				}
				if _, serr := os.Lstat(rec.StagingPath); serr != nil {
					if err := exportToStaging(ctx, restoredDBPath, rec.StagingPath, rec.Operation, oldDBKey, newDBKey); err != nil {
						_ = removeFileAndSidecars(rec.StagingPath)
						return nil, cleanOnErr(err)
					}
				}
				if err := verifyStagingTarget(ctx, restoredDBPath, rec.StagingPath, rec, oldDBKey, newDBKey, masterKey); err != nil {
					return nil, cleanOnErr(err)
				}
				needRename = true
			default:
				return nil, cleanOnErr(fmt.Errorf("interrupted during swap and %s matches neither source (%s) nor target (%s); refusing automatic recovery — restore in isolation from %s",
					rec.DBPath, shortHash(rec.SourceCleanSHA256), shortHash(rec.TargetCleanSHA256), rec.BackupDir))
			}
		}

		if needRename {
			swap := func() error {
				unlock, err := lockSource(ctx, rec, oldDBKey)
				if err != nil {
					return fmt.Errorf("lock original database before rename: %w", err)
				}
				defer unlock()
				if err := verifyFileMatchesClean(rec.DBPath, rec.SourceCleanSHA256); err != nil {
					return fmt.Errorf("pre-rename source check: %w", err)
				}
				curID, err := fileIdentity(rec.DBPath)
				if err != nil {
					return err
				}
				if curID.Dev != rec.SourceCleanDev || curID.Ino != rec.SourceCleanIno {
					return fmt.Errorf("source database identity changed before rename (expected dev=%d ino=%d, got dev=%d ino=%d)",
						rec.SourceCleanDev, rec.SourceCleanIno, curID.Dev, curID.Ino)
				}
				if err := verifyFileMatchesClean(rec.StagingPath, rec.TargetCleanSHA256); err != nil {
					return fmt.Errorf("pre-rename staging target check: %w", err)
				}
				if err := ensureOwnerAndMode(rec.StagingPath, rec.SourceUID, rec.SourceGID, 0o600); err != nil {
					return err
				}

				// Always persist StepSwapPrepared and any updated TargetCleanSHA256/Size before rename.
				if rec.Step != StepSwapPrepared || rec.TargetCleanSHA256 != prevTargetSHA || rec.TargetCleanSize != prevTargetSize {
					rec.Step = StepSwapPrepared
					if err := saveOpRecord(rec); err != nil {
						return err
					}
					if err := hooks.runAfter(StepSwapPrepared); err != nil {
						return err
					}
				}

				if err := hooks.runBefore(StepSwapped); err != nil {
					return err
				}

				if err := ctx.Err(); err != nil {
					return err
				}
				if err := os.Rename(rec.StagingPath, rec.DBPath); err != nil {
					return fmt.Errorf("atomic rename staging target into place: %w", err)
				}
				if err := hooks.runAfterRenameBeforeDirSync(); err != nil {
					return err
				}
				if err := syncDir(filepath.Dir(rec.DBPath)); err != nil {
					return fmt.Errorf("fsync database directory after rename: %w", err)
				}
				return nil
			}
			if err := swap(); err != nil {
				return nil, cleanOnErr(err)
			}
		}

		rec.Step = StepSwapped
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		// Swap is durable; remove restored plaintext work copy immediately since Step 9 no longer needs it.
		_ = os.RemoveAll(restoredDir)
		if err := hooks.runAfter(StepSwapped); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Step 9: Post-swap verification, startup trial on separate copy, enable WAL via shared open path, finalize.
	if rec.Step == StepSwapped || rec.Step == StepPostSwapVerified {
		// The new generation is live. Finish verification and WAL setup even on interrupt.
		ctx = context.WithoutCancel(ctx)
		if err := hooks.runBefore(StepPostSwapVerified); err != nil {
			return nil, cleanOnErr(err)
		}

		checkDB, checkHolder, err := openEncryptedForMaintenance(rec.DBPath, newDBKey, false, false)
		if err != nil {
			return nil, cleanOnErr(fmt.Errorf("post-swap open failed: %w", err))
		}
		valRes, err := validateBlazeLogSchema(ctx, checkDB, masterKey, rec.AllowExistingFKOrphans, true)
		if err != nil {
			_ = checkDB.Close()
			checkHolder.zeroKey()
			return nil, cleanOnErr(fmt.Errorf("post-swap schema/integrity check failed: %w", err))
		}
		snap, err := computeLogicalSnapshot(ctx, checkDB)
		closeErr := checkDB.Close()
		checkHolder.zeroKey()
		if err != nil {
			return nil, cleanOnErr(fmt.Errorf("post-swap logical snapshot failed: %w", err))
		}
		if closeErr != nil {
			return nil, cleanOnErr(fmt.Errorf("close database after post-swap check: %w", closeErr))
		}
		if snap.LogicalDigest != rec.LogicalDigest {
			return nil, cleanOnErr(fmt.Errorf("post-swap logical digest mismatch (expected %s, got %s)", rec.LogicalDigest, snap.LogicalDigest))
		}
		if valRes.FKViolationsDigest != rec.AllowedFKViolationsDigest {
			return nil, cleanOnErr(errors.New("post-swap foreign_key_check set mismatch"))
		}

		if err := os.MkdirAll(rec.WorkDir, 0o700); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := runStartupTrialOnCopy(ctx, rec.DBPath, rec.WorkDir, rec, newDBKey, masterKey); err != nil {
			return nil, cleanOnErr(err)
		}

		store := NewSQLiteStorage(rec.DBPath, masterKey, newDBKey)
		if err := store.openAsLockOwner(rec.DBPath); err != nil {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap WAL enable failed: %w", err))
		}
		var jm string
		if err := store.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm); err != nil || !strings.EqualFold(jm, "wal") {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap WAL verification failed (got %q): %w", jm, err))
		}
		if err := checkCipherIntegrity(ctx, store.DB()); err != nil {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap cipher_integrity_check after WAL enable: %w", err))
		}
		if err := checkSQLiteIntegrity(ctx, store.DB()); err != nil {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap integrity_check after WAL enable: %w", err))
		}
		walSnap, err := computeLogicalSnapshot(ctx, store.DB())
		if err != nil {
			_ = store.Close()
			return nil, cleanOnErr(err)
		}
		if walSnap.LogicalDigest != rec.LogicalDigest {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap logical digest mismatch after WAL enable (expected %s, got %s)", rec.LogicalDigest, walSnap.LogicalDigest))
		}
		var busy, logFrames, checkpointed int
		if err := store.DB().QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap wal_checkpoint(TRUNCATE): %w", err))
		}
		if busy != 0 || logFrames < 0 || checkpointed != logFrames {
			_ = store.Close()
			return nil, cleanOnErr(fmt.Errorf("post-swap wal_checkpoint incomplete (busy=%d log=%d checkpointed=%d)", busy, logFrames, checkpointed))
		}
		if err := store.Close(); err != nil {
			return nil, cleanOnErr(fmt.Errorf("close database after WAL enable: %w", err))
		}
		if err := ensureOwnerAndMode(rec.DBPath, rec.SourceUID, rec.SourceGID, 0o600); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := syncFilePath(rec.DBPath); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := syncDir(filepath.Dir(rec.DBPath)); err != nil {
			return nil, cleanOnErr(err)
		}

		rec.WALEnabled = true
		rec.Step = StepPostSwapVerified
		if err := saveOpRecord(rec); err != nil {
			return nil, cleanOnErr(err)
		}
		if err := hooks.runAfter(StepPostSwapVerified); err != nil {
			return nil, cleanOnErr(err)
		}
	}

	// Finalize: remove ONLY our <work-dir>/blazelog-dbop-<op_id> (never backup-dir!),
	// archive completed record into <backup-dir>/operation-record.json (and external --state-file),
	// then remove active blocker <db>.dbop.json and fsync(dbDir).
	if err := hooks.runBefore(StepCompleted); err != nil {
		return nil, cleanOnErr(err)
	}
	if err := safeRemoveWorkDir(rec.WorkDir); err != nil {
		warnOut(warnf, "warning: could not remove temporary work directory %s: %v", rec.WorkDir, err)
	}
	rec.Status = OpStatusCompleted
	rec.Step = StepCompleted
	rec.NewKeyCheck = ""
	rec.CompletedAt = time.Now().UTC().Format(time.RFC3339Nano)
	rec.UpdatedAt = rec.CompletedAt

	auditPath := filepath.Join(rec.BackupDir, backupAuditRecordName)
	if err := writeJSONAtomic(auditPath, rec); err != nil {
		return nil, cleanOnErr(fmt.Errorf("write completed operation audit record %s: %w", auditPath, err))
	}
	if rec.StateFile != "" && filepath.Clean(rec.StateFile) != filepath.Clean(opStateMarkerPath(rec.DBPath)) {
		if err := writeJSONAtomic(rec.StateFile, rec); err != nil {
			return nil, cleanOnErr(fmt.Errorf("update completed state file %s: %w", rec.StateFile, err))
		}
	}
	if err := hooks.runAfter(StepCompleted); err != nil {
		return nil, cleanOnErr(err)
	}

	markerPath := opStateMarkerPath(rec.DBPath)
	if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, cleanOnErr(fmt.Errorf("remove completed operation marker %s: %w", markerPath, err))
	}
	if err := syncDir(filepath.Dir(rec.DBPath)); err != nil {
		return nil, cleanOnErr(err)
	}

	return &OperationResult{
		OpID:                  rec.OpID,
		Operation:             rec.Operation,
		DBPath:                rec.DBPath,
		BackupDir:             rec.BackupDir,
		SchemaVersion:         rec.SchemaVersion,
		TableCounts:           rec.TableCounts,
		LogicalDigest:         rec.LogicalDigest,
		SSHCredentialsChecked: rec.SSHCredentialsCount,
		FKViolationCounts:     rec.FKViolationCounts,
		BackupEncrypted:       rec.BackupEncrypted,
		SourceCleanSHA256:     rec.SourceCleanSHA256,
		TargetCleanSHA256:     rec.TargetCleanSHA256,
		Duration:              time.Since(started),
	}, nil
}

func verifyFileMatchesClean(path, expectedSHA string) error {
	if err := assertNoSidecars(path); err != nil {
		return err
	}
	gotSHA, _, err := hashFileViaVFS(path) // closing an ordinary handle would drop the locks of lockSource
	if err != nil {
		return fmt.Errorf("hash %s: %w", path, err)
	}
	if gotSHA != expectedSHA {
		return fmt.Errorf("file %s checksum mismatch (expected %s, got %s)", path, expectedSHA, gotSHA)
	}
	return nil
}

func validateOpKeys(op DBOperationKind, oldDBKey, newDBKey, backupKey []byte, backupEncrypted bool) error {
	if problem := security.SecretProblem(string(newDBKey), security.MinKeyLength); problem != "" {
		return fmt.Errorf("BLAZELOG_DB_KEY %s; %s", problem, security.MakeKeyHint)
	}
	if op == OpRotateKey {
		if len(oldDBKey) == 0 {
			return errors.New("BLAZELOG_OLD_DB_KEY is required for key rotation")
		}
		if err := ensureDistinctKeys("BLAZELOG_DB_KEY", newDBKey, "BLAZELOG_OLD_DB_KEY", oldDBKey); err != nil {
			return err
		}
	}
	if !backupEncrypted {
		return nil
	}
	if problem := security.SecretProblem(string(backupKey), security.MinKeyLength); problem != "" {
		return fmt.Errorf("BLAZELOG_BACKUP_KEY %s (or pass --unencrypted-backup only on an encrypted backup volume); %s", problem, security.MakeKeyHint)
	}
	if err := ensureDistinctKeys("BLAZELOG_BACKUP_KEY", backupKey, "BLAZELOG_DB_KEY", newDBKey); err != nil {
		return err
	}
	if op == OpRotateKey {
		return ensureDistinctKeys("BLAZELOG_BACKUP_KEY", backupKey, "BLAZELOG_OLD_DB_KEY", oldDBKey)
	}
	return nil
}

func validateNewOpInputs(op DBOperationKind, dbPath, backupDir, workDir, stateFile string, oldDBKey, newDBKey, backupKey []byte, unencryptedBackup bool) (absDB, absBackup, absWorkBase, absState string, err error) {
	if err := conversionSupportedOS(); err != nil {
		return "", "", "", "", err
	}
	if unencryptedBackup && len(backupKey) > 0 {
		return "", "", "", "", errors.New("--unencrypted-backup cannot be combined with BLAZELOG_BACKUP_KEY; unset BLAZELOG_BACKUP_KEY or omit --unencrypted-backup")
	}
	if err := validateOpKeys(op, oldDBKey, newDBKey, backupKey, !unencryptedBackup); err != nil {
		return "", "", "", "", err
	}
	if strings.TrimSpace(backupDir) == "" {
		return "", "", "", "", errors.New("--backup-dir is required")
	}

	absDB, err = resolveDBPath(dbPath)
	if err != nil {
		return "", "", "", "", err
	}
	absBackup, err = filepath.Abs(backupDir)
	if err != nil {
		return "", "", "", "", fmt.Errorf("resolve --backup-dir: %w", err)
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = tempBaseDir()
	}
	absWorkBase, err = filepath.Abs(workDir)
	if err != nil {
		return "", "", "", "", fmt.Errorf("resolve --work-dir: %w", err)
	}
	if strings.TrimSpace(stateFile) != "" {
		absState, err = filepath.Abs(stateFile)
		if err != nil {
			return "", "", "", "", fmt.Errorf("resolve --state-file: %w", err)
		}
	}

	if err := validateDisjointDirs(map[string]string{
		"db-dir":     filepath.Dir(absDB),
		"backup-dir": absBackup,
		"work-dir":   absWorkBase,
	}); err != nil {
		return "", "", "", "", err
	}
	if err := validateStateFilePath(absState, absDB, absBackup, absWorkBase, false); err != nil {
		return "", "", "", "", err
	}
	return absDB, absBackup, absWorkBase, absState, nil
}

// ConvertDatabase performs offline conversion of an existing plain SQLite BlazeLog database
// to SQLCipher 4 encryption following the durable 10-step procedure.
func ConvertDatabase(ctx context.Context, opts *ConvertOptions) (*OperationResult, error) {
	if opts == nil {
		return nil, errors.New("convert options are required")
	}
	allKeys := [][]byte{opts.NewDBKey, opts.BackupKey, opts.MasterKey}
	absDB, absBackup, absWorkBase, absState, err := validateNewOpInputs(
		OpConvert, opts.DBPath, opts.BackupDir, opts.WorkDir, opts.StateFile,
		nil, opts.NewDBKey, opts.BackupKey, opts.UnencryptedBackup,
	)
	if err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}

	if err := checkOpMarkerAbsent(absDB); err != nil {
		return nil, err
	}
	sourceID, _, sourceBytes, err := checkSourceRegularSet(absDB)
	if err != nil {
		return nil, err
	}
	if err := checkLocalFilesystem(absDB); err != nil {
		return nil, err
	}

	// Step 2 (read-only classification BEFORE creating .dblock or .dbop.json so already-encrypted
	// or unknown files leave the directory 100% byte-for-byte unchanged).
	header, err := sqlite3.ReadFileHeader(absDB, len(sqlitePlainHeader))
	if err != nil {
		return nil, fmt.Errorf("read database header %s: %w", absDB, err)
	}
	if len(header) != len(sqlitePlainHeader) || !bytes.Equal(header, sqlitePlainHeader) {
		if sourceID.Size >= sqlCipherPageSize {
			probeErr := testEncryptedOnPrivateCopy(absDB, opts.NewDBKey)
			if probeErr == nil {
				return &OperationResult{
					Operation:        OpConvert,
					DBPath:           absDB,
					AlreadyEncrypted: true,
				}, ErrDatabaseAlreadyEncrypted
			}
			if errors.Is(probeErr, ErrDatabaseInsufficientSpace) ||
				errors.Is(probeErr, os.ErrPermission) ||
				strings.Contains(probeErr.Error(), "changed concurrently") ||
				strings.Contains(probeErr.Error(), "prepare temp directory") {
				return nil, sanitizeKeyError(probeErr, allKeys...)
			}
			return nil, sanitizeKeyError(fmt.Errorf("%w: %s is not a plain SQLite database and could not be verified as an already-encrypted BlazeLog database with BLAZELOG_DB_KEY (%w); file left untouched", ErrDatabaseUnrecognized, absDB, probeErr), allKeys...)
		}
		return nil, fmt.Errorf("%w: %s is not a plain SQLite database and is smaller than a database page; file left untouched", ErrDatabaseUnrecognized, absDB)
	}

	if err := checkDiskSpaceRequirements(filepath.Dir(absDB), absBackup, absWorkBase, sourceBytes); err != nil {
		return nil, err
	}

	// Step 1 lock & stopped-server check.
	preLockID := sourceID
	preLockBytes := sourceBytes
	lock, err := acquireDBLock(dbLockPath(absDB), true, true, sourceID.UID, sourceID.GID)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	if err := checkSQLiteProcessLocks(absDB); err != nil {
		return nil, err
	}
	if err := checkOpMarkerAbsent(absDB); err != nil {
		return nil, err
	}
	// Re-check source file identity and size under lock to close pre-lock TOCTOU window.
	var sourceFiles []string
	sourceID, sourceFiles, sourceBytes, err = checkSourceRegularSet(absDB)
	if err != nil {
		return nil, err
	}
	if sourceID.Dev != preLockID.Dev || sourceID.Ino != preLockID.Ino {
		return nil, fmt.Errorf("%w: database %s was replaced concurrently before lock acquisition; retry", ErrDatabaseOperationInProgress, absDB)
	}
	if sourceBytes > preLockBytes {
		if err := checkDiskSpaceRequirements(filepath.Dir(absDB), absBackup, absWorkBase, sourceBytes); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ensureEmptyOrNewDir(absBackup, 0o700); err != nil {
		return nil, fmt.Errorf("prepare --backup-dir: %w", err)
	}
	if err := os.MkdirAll(absWorkBase, 0o700); err != nil {
		return nil, fmt.Errorf("prepare --work-dir: %w", err)
	}

	opID := uuid.NewString()
	keyCheck, err := newKeyCheck(opts.NewDBKey)
	if err != nil {
		return nil, err
	}
	keyID := strings.TrimSpace(opts.KeyID)
	if keyID == "" {
		keyID = "unspecified"
	}
	rec := &OperationRecord{
		Version:                opRecordVersion,
		OpID:                   opID,
		Operation:              OpConvert,
		Status:                 OpStatusInProgress,
		Step:                   StepLocked,
		DBPath:                 absDB,
		BackupDir:              absBackup,
		WorkDir:                filepath.Join(absWorkBase, workSubdirPrefix+opID),
		StagingPath:            fmt.Sprintf("%s.new.%s.tmp", absDB, opID),
		StateFile:              absState,
		BackupEncrypted:        !opts.UnencryptedBackup,
		AllowExistingFKOrphans: opts.AllowExistingFKOrphans,
		OldKeyID:               "plain",
		NewKeyID:               keyID,
		NewKeyCheck:            keyCheck,
		SourceUID:              sourceID.UID,
		SourceGID:              sourceID.GID,
		SourceMode:             uint32(sourceID.Mode),
		StartedAt:              time.Now().UTC().Format(time.RFC3339Nano),
	}

	if err := opts.hooks.runBefore(StepLocked); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := saveOpRecord(rec); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	if err := opts.hooks.runAfter(StepLocked); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}

	return executeFromRecord(ctx, rec, sourceFiles, nil, opts.NewDBKey, opts.BackupKey, opts.MasterKey, opts.Warnf, opts.hooks)
}

// RotateDatabaseKey rotates the SQLCipher encryption key of an existing encrypted BlazeLog database
// from BLAZELOG_OLD_DB_KEY to BLAZELOG_DB_KEY using the same durable 10-step offline procedure.
func RotateDatabaseKey(ctx context.Context, opts *RotateKeyOptions) (*OperationResult, error) {
	if opts == nil {
		return nil, errors.New("rotate-key options are required")
	}
	allKeys := [][]byte{opts.OldDBKey, opts.NewDBKey, opts.BackupKey, opts.MasterKey}
	absDB, absBackup, absWorkBase, absState, err := validateNewOpInputs(
		OpRotateKey, opts.DBPath, opts.BackupDir, opts.WorkDir, opts.StateFile,
		opts.OldDBKey, opts.NewDBKey, opts.BackupKey, opts.UnencryptedBackup,
	)
	if err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}

	if err := checkOpMarkerAbsent(absDB); err != nil {
		return nil, err
	}
	sourceID, _, sourceBytes, err := checkSourceRegularSet(absDB)
	if err != nil {
		return nil, err
	}
	if err := checkLocalFilesystem(absDB); err != nil {
		return nil, err
	}

	// Step 2 (read-only classification without touching source directory).
	header, err := sqlite3.ReadFileHeader(absDB, len(sqlitePlainHeader))
	if err != nil {
		return nil, fmt.Errorf("read database header %s: %w", absDB, err)
	}
	if len(header) == len(sqlitePlainHeader) && bytes.Equal(header, sqlitePlainHeader) {
		return nil, fmt.Errorf("%w: %s is unencrypted; use 'blazelog db convert' instead of rotate-key", ErrDatabasePlaintext, absDB)
	}
	if sourceID.Size < sqlCipherPageSize {
		return nil, fmt.Errorf("%w: %s is smaller than a database page", ErrDatabaseUnrecognized, absDB)
	}
	if err := testEncryptedOnPrivateCopy(absDB, opts.OldDBKey); err != nil {
		if newErr := testEncryptedOnPrivateCopy(absDB, opts.NewDBKey); newErr == nil {
			return &OperationResult{
				Operation:        OpRotateKey,
				DBPath:           absDB,
				AlreadyEncrypted: true,
			}, fmt.Errorf("%w: %s already opens with BLAZELOG_DB_KEY and not BLAZELOG_OLD_DB_KEY (check for swapped keys or already-completed rotation); file left untouched", ErrDatabaseAlreadyEncrypted, absDB)
		}
		return nil, sanitizeKeyError(fmt.Errorf("verify source database with BLAZELOG_OLD_DB_KEY: %w", err), allKeys...)
	}

	if err := checkDiskSpaceRequirements(filepath.Dir(absDB), absBackup, absWorkBase, sourceBytes); err != nil {
		return nil, err
	}

	preLockID := sourceID
	preLockBytes := sourceBytes
	lock, err := acquireDBLock(dbLockPath(absDB), true, true, sourceID.UID, sourceID.GID)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	if err := checkSQLiteProcessLocks(absDB); err != nil {
		return nil, err
	}
	if err := checkOpMarkerAbsent(absDB); err != nil {
		return nil, err
	}
	var sourceFiles []string
	sourceID, sourceFiles, sourceBytes, err = checkSourceRegularSet(absDB)
	if err != nil {
		return nil, err
	}
	if sourceID.Dev != preLockID.Dev || sourceID.Ino != preLockID.Ino {
		return nil, fmt.Errorf("%w: database %s was replaced concurrently before lock acquisition; retry", ErrDatabaseOperationInProgress, absDB)
	}
	if sourceBytes > preLockBytes {
		if err := checkDiskSpaceRequirements(filepath.Dir(absDB), absBackup, absWorkBase, sourceBytes); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ensureEmptyOrNewDir(absBackup, 0o700); err != nil {
		return nil, fmt.Errorf("prepare --backup-dir: %w", err)
	}
	if err := os.MkdirAll(absWorkBase, 0o700); err != nil {
		return nil, fmt.Errorf("prepare --work-dir: %w", err)
	}

	opID := uuid.NewString()
	keyCheck, err := newKeyCheck(opts.NewDBKey)
	if err != nil {
		return nil, err
	}
	oldKeyID := strings.TrimSpace(opts.OldKeyID)
	if oldKeyID == "" {
		oldKeyID = "previous"
	}
	newKeyID := strings.TrimSpace(opts.NewKeyID)
	if newKeyID == "" {
		newKeyID = "unspecified"
	}
	rec := &OperationRecord{
		Version:                opRecordVersion,
		OpID:                   opID,
		Operation:              OpRotateKey,
		Status:                 OpStatusInProgress,
		Step:                   StepLocked,
		DBPath:                 absDB,
		BackupDir:              absBackup,
		WorkDir:                filepath.Join(absWorkBase, workSubdirPrefix+opID),
		StagingPath:            fmt.Sprintf("%s.new.%s.tmp", absDB, opID),
		StateFile:              absState,
		BackupEncrypted:        !opts.UnencryptedBackup,
		AllowExistingFKOrphans: opts.AllowExistingFKOrphans,
		OldKeyID:               oldKeyID,
		NewKeyID:               newKeyID,
		NewKeyCheck:            keyCheck,
		SourceUID:              sourceID.UID,
		SourceGID:              sourceID.GID,
		SourceMode:             uint32(sourceID.Mode),
		StartedAt:              time.Now().UTC().Format(time.RFC3339Nano),
	}

	if err := opts.hooks.runBefore(StepLocked); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := saveOpRecord(rec); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	if err := opts.hooks.runAfter(StepLocked); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}

	return executeFromRecord(ctx, rec, sourceFiles, opts.OldDBKey, opts.NewDBKey, opts.BackupKey, opts.MasterKey, opts.Warnf, opts.hooks)
}

// ResumeDatabaseOperation explicitly resumes an interrupted convert or rotate-key operation,
// independently verifying the actual files on disk rather than trusting the operation record alone.
func ResumeDatabaseOperation(ctx context.Context, opts *ResumeOptions) (*OperationResult, error) {
	if opts == nil {
		return nil, errors.New("resume options are required")
	}
	if err := conversionSupportedOS(); err != nil {
		return nil, err
	}
	allKeys := [][]byte{opts.OldDBKey, opts.NewDBKey, opts.BackupKey, opts.MasterKey}
	absDB, err := resolveDBPath(opts.DBPath)
	if err != nil {
		return nil, err
	}

	rec, err := loadOpRecord(absDB, opts.StateFile)
	if err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}

	if err := validateLoadedOpRecord(rec); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}

	if rec.BackupEncrypted && len(opts.BackupKey) == 0 {
		return nil, errors.New("BLAZELOG_BACKUP_KEY is required to resume operation with encrypted backup")
	}
	if err := validateOpKeys(rec.Operation, opts.OldDBKey, opts.NewDBKey, opts.BackupKey, rec.BackupEncrypted); err != nil {
		return nil, err
	}
	if rec.Status == OpStatusInProgress {
		if err := verifyKeyCheck(rec.NewKeyCheck, opts.NewDBKey); err != nil {
			return nil, fmt.Errorf("operation %s (key id %q): %w", rec.OpID, rec.NewKeyID, err)
		}
	}

	lock, err := acquireDBLock(dbLockPath(absDB), true, true, rec.SourceUID, rec.SourceGID)
	if err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	defer lock.Close()

	if err := checkSQLiteProcessLocks(absDB); err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	// Device numbers can change with a reboot. The checksum taken before the rename identifies the file.
	if _, isRegular, err := statRegularOptional(rec.DBPath); err != nil {
		return nil, err
	} else if isRegular {
		id, err := fileIdentity(rec.DBPath)
		if err != nil {
			return nil, err
		}
		rec.SourceCleanDev, rec.SourceCleanIno = id.Dev, id.Ino
	}

	if rec.Status == OpStatusAborted {
		return nil, fmt.Errorf("operation %s was already marked aborted; run 'blazelog db abort --db %s' to finish removing the marker", rec.OpID, absDB)
	}
	if rec.Status == OpStatusCompleted || rec.Step == StepCompleted {
		checkDB, checkHolder, err := openEncryptedForMaintenance(rec.DBPath, opts.NewDBKey, false, false)
		if err != nil {
			return nil, sanitizeKeyError(fmt.Errorf("verify completed database on resume: %w", err), allKeys...)
		}
		snap, serr := computeLogicalSnapshot(ctx, checkDB)
		cerr := checkDB.Close()
		checkHolder.zeroKey()
		if serr != nil {
			return nil, sanitizeKeyError(serr, allKeys...)
		}
		if cerr != nil {
			return nil, sanitizeKeyError(fmt.Errorf("close completed database on resume: %w", cerr), allKeys...)
		}
		if snap.LogicalDigest != rec.LogicalDigest {
			return nil, fmt.Errorf("completed database logical digest mismatch on resume (expected %s, got %s)", rec.LogicalDigest, snap.LogicalDigest)
		}
		if err := safeRemoveWorkDir(rec.WorkDir); err != nil {
			warnOut(opts.Warnf, "remove %s by hand, it can hold plain data: %v", rec.WorkDir, err)
		}
		markerPath := opStateMarkerPath(rec.DBPath)
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove completed marker %s: %w", markerPath, err)
		}
		if err := syncDir(filepath.Dir(rec.DBPath)); err != nil {
			return nil, err
		}
		return &OperationResult{
			OpID:                  rec.OpID,
			Operation:             rec.Operation,
			DBPath:                rec.DBPath,
			BackupDir:             rec.BackupDir,
			SchemaVersion:         rec.SchemaVersion,
			TableCounts:           rec.TableCounts,
			LogicalDigest:         rec.LogicalDigest,
			SSHCredentialsChecked: rec.SSHCredentialsCount,
			FKViolationCounts:     rec.FKViolationCounts,
			BackupEncrypted:       rec.BackupEncrypted,
			SourceCleanSHA256:     rec.SourceCleanSHA256,
			TargetCleanSHA256:     rec.TargetCleanSHA256,
		}, nil
	}

	if rec.Step == StepLocked || rec.Step == StepColdCopyStarted {
		return nil, fmt.Errorf("operation %s was interrupted before cold backup completed (step=%s); original database was not modified — run 'blazelog db abort --db %s' and restart with a fresh --backup-dir",
			rec.OpID, rec.Step, absDB)
	}

	switch rec.Step {
	case StepSwapPrepared, StepSwapped, StepPostSwapVerified: // executeFromRecord checks it when the rename is still to come
	default:
		if err := verifyRecordedBackup(rec, opts.BackupKey); err != nil {
			return nil, sanitizeKeyError(err, allKeys...)
		}
	}

	switch rec.Step {
	case StepColdCopyVerified, StepTrialRestoreVerified:
		if err := verifySourceSetMatchesRecord(rec); err != nil {
			return nil, sanitizeKeyError(err, allKeys...)
		}
	case StepOriginalCheckpointStarted:
	case StepCheckpointVerified, StepExportStarted:
		if err := verifyFileMatchesClean(rec.DBPath, rec.SourceCleanSHA256); err != nil {
			return nil, sanitizeKeyError(fmt.Errorf("resume check failed on source database: %w", err), allKeys...)
		}
		_ = removeFileAndSidecars(rec.StagingPath)
	case StepExportDone, StepTargetVerified:
		if err := verifyFileMatchesClean(rec.DBPath, rec.SourceCleanSHA256); err != nil {
			return nil, sanitizeKeyError(fmt.Errorf("resume check failed on source database: %w", err), allKeys...)
		}
		if _, err := os.Lstat(rec.StagingPath); err != nil {
			rec.Step = StepCheckpointVerified
		} else if rec.Step == StepTargetVerified {
			rec.Step = StepExportDone
		}
	case StepSwapPrepared:
	case StepSwapped, StepPostSwapVerified:
	default:
		return nil, fmt.Errorf("unrecognized operation step %q in record", rec.Step)
	}

	return executeFromRecord(ctx, rec, nil, opts.OldDBKey, opts.NewDBKey, opts.BackupKey, opts.MasterKey, opts.Warnf, opts.hooks)
}

// verifyRecordedBackup proves that the way back still exists before the original can be replaced.
func verifyRecordedBackup(rec *OperationRecord, backupKey []byte) error {
	_, sha, err := loadAndVerifyBackupManifest(rec.BackupDir, backupKey, !rec.BackupEncrypted)
	if err == nil && sha != rec.BackupManifestSHA256 {
		err = errors.New("the manifest is not the one this operation wrote")
	}
	if err != nil {
		return fmt.Errorf("the cold backup in %s could not be verified, the original database was not replaced; put the backup back, or run 'blazelog db abort' and start again with a fresh --backup-dir: %w", rec.BackupDir, err)
	}
	return nil
}

func verifySourceSetMatchesRecord(rec *OperationRecord) error {
	dbDir := filepath.Dir(rec.DBPath)
	recorded := make(map[string]bool, len(rec.SourceFiles))
	for _, sf := range rec.SourceFiles {
		if !isSafeBaseName(sf.Name) {
			return fmt.Errorf("invalid source file name in operation record: %q", sf.Name)
		}
		recorded[sf.Name] = true
		p := filepath.Join(dbDir, sf.Name)
		if _, exists, err := statRegularOptional(p); err != nil {
			return fmt.Errorf("stat source file %s: %w", p, err)
		} else if !exists {
			return fmt.Errorf("source file %s missing; refusing to resume — use 'blazelog db abort' to keep a valid live database", p)
		}
		gotSHA, gotSize, err := hashRegularFile(p)
		if err != nil {
			return fmt.Errorf("source file %s missing or unreadable (%w); refusing to resume — use 'blazelog db abort' to keep a valid live database", p, err)
		}
		if gotSize != sf.Size || gotSHA != sf.SHA256 {
			return fmt.Errorf("source file %s changed since cold copy (expected %s, got %s); refusing to resume — use 'blazelog db abort' to keep a valid live database", p, shortHash(sf.SHA256), shortHash(gotSHA))
		}
	}
	for _, side := range sidecarPaths(rec.DBPath) {
		if _, err := os.Lstat(side); err == nil {
			if !recorded[filepath.Base(side)] {
				return fmt.Errorf("unexpected sidecar %s appeared after cold copy; refusing to resume — use 'blazelog db abort' to keep a valid live database", side)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat sidecar %s: %w", side, err)
		}
	}
	return nil
}

// AbortDatabaseOperation safely aborts an operation interrupted BEFORE rename, after verifying
// that the original database on disk is intact, removing temporary work/staging files and
// clearing the active maintenance marker. Never deletes --backup-dir.
func AbortDatabaseOperation(ctx context.Context, opts AbortOptions) error {
	if err := conversionSupportedOS(); err != nil {
		return err
	}
	absDB, err := resolveDBPath(opts.DBPath)
	if err != nil {
		return err
	}
	rec, err := loadOpRecord(absDB, opts.StateFile)
	if err != nil {
		return err
	}
	if err := validateLoadedOpRecord(rec); err != nil {
		return err
	}

	lock, err := acquireDBLock(dbLockPath(absDB), true, true, rec.SourceUID, rec.SourceGID)
	if err != nil {
		return err
	}
	defer lock.Close()

	if err := checkSQLiteProcessLocks(absDB); err != nil {
		return err
	}

	if rec.Status == OpStatusCompleted || rec.Step == StepCompleted || rec.Step == StepSwapped || rec.Step == StepPostSwapVerified {
		return fmt.Errorf("cannot abort operation %s at step %s: atomic swap already occurred (use 'blazelog db resume' to complete verification, or 'blazelog db rollback' to restore the old generation)", rec.OpID, rec.Step)
	}

	unchanged := false
	switch rec.Step {
	case StepLocked, StepColdCopyStarted:
		if _, _, _, err := checkSourceRegularSet(rec.DBPath); err != nil {
			return fmt.Errorf("cannot abort: original database check failed: %w", err)
		}
		unchanged = true
	case StepColdCopyVerified, StepTrialRestoreVerified:
		unchanged = verifySourceSetMatchesRecord(rec) == nil
	case StepOriginalCheckpointStarted: // the checkpoint may have stopped half way
	case StepCheckpointVerified, StepExportStarted, StepExportDone, StepTargetVerified, StepSwapPrepared:
		if rec.TargetCleanSHA256 != "" && verifyFileMatchesClean(rec.DBPath, rec.TargetCleanSHA256) == nil {
			return fmt.Errorf("cannot abort operation %s: atomic swap already took effect on disk (use 'blazelog db resume' or 'blazelog db rollback')", rec.OpID)
		}
		unchanged = verifyFileMatchesClean(rec.DBPath, rec.SourceCleanSHA256) == nil
	default:
		return fmt.Errorf("cannot abort unrecognized step %q", rec.Step)
	}
	if !unchanged {
		if err := checkChangedSource(ctx, rec, opts.OldDBKey); err != nil {
			return sanitizeKeyError(fmt.Errorf("cannot abort, the original could not be verified: %w; only if it is damaged or already replaced, see 'blazelog db rollback' and the backup in %s", err, rec.BackupDir), opts.OldDBKey)
		}
	}

	if rec.StagingPath != "" {
		if err := removeFileAndSidecars(rec.StagingPath); err != nil {
			return fmt.Errorf("remove staging file %s, then repeat the abort: %w", rec.StagingPath, err)
		}
	}
	if err := safeRemoveWorkDir(rec.WorkDir); err != nil {
		return fmt.Errorf("remove work directory %s, it can hold plain data, then repeat the abort: %w", rec.WorkDir, err)
	}

	rec.Status = OpStatusAborted
	rec.NewKeyCheck = ""
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if rec.StateFile != "" && filepath.Clean(rec.StateFile) != filepath.Clean(opStateMarkerPath(rec.DBPath)) {
		if err := writeJSONAtomic(rec.StateFile, rec); err != nil {
			return fmt.Errorf("update aborted state file: %w", err)
		}
	}

	markerPath := opStateMarkerPath(rec.DBPath)
	if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove operation marker %s: %w", markerPath, err)
	}
	return syncDir(filepath.Dir(rec.DBPath))
}

// checkChangedSource checks an original that the operation itself or newer commits changed.
// It recovers a WAL or journal only on a private copy.
func checkChangedSource(ctx context.Context, rec *OperationRecord, oldDBKey []byte) error {
	if _, _, _, err := checkSourceRegularSet(rec.DBPath); err != nil {
		return err
	}
	if rec.Operation == OpRotateKey && len(oldDBKey) == 0 {
		return errors.New("BLAZELOG_OLD_DB_KEY is required to verify the original database")
	}
	probe, cleanup, err := copyDBSetForReadOnlyCheckIn(rec.DBPath, filepath.Dir(rec.WorkDir))
	if err != nil {
		return err
	}
	defer cleanup()
	db, closeFn, err := openSourceDB(probe, rec.Operation, oldDBKey, false)
	if err != nil {
		return err
	}
	_, checkErr := validateDatabaseStructure(ctx, db, rec.AllowExistingFKOrphans, rec.Operation == OpRotateKey)
	return errors.Join(checkErr, closeFn())
}

// RollbackDatabase explicitly restores the verified old generation from BackupDir into a clean,
// empty TargetDir after verifying readability on a temporary probe copy first.
// Refuses to proceed if new writes occurred after conversion unless AcceptDataLoss is explicitly set.
func RollbackDatabase(ctx context.Context, opts *RollbackOptions) (*OperationResult, error) {
	if opts == nil {
		return nil, errors.New("rollback options are required")
	}
	if err := conversionSupportedOS(); err != nil {
		return nil, err
	}
	allKeys := [][]byte{opts.NewDBKey, opts.OldDBKey, opts.BackupKey, opts.MasterKey}

	if strings.TrimSpace(opts.BackupDir) == "" {
		return nil, errors.New("--backup-dir is required")
	}
	if strings.TrimSpace(opts.TargetDir) == "" {
		return nil, errors.New("--target-dir is required")
	}
	if strings.TrimSpace(opts.DBPath) == "" && !opts.AcceptDataLoss {
		return nil, errors.New("rollback requires --db (with BLAZELOG_DB_KEY) to confirm no new writes occurred since conversion, or explicit --accept-data-loss to accept potential loss of newer writes")
	}

	absBackup, err := filepath.Abs(opts.BackupDir)
	if err != nil {
		return nil, fmt.Errorf("resolve --backup-dir: %w", err)
	}
	absTarget, err := filepath.Abs(opts.TargetDir)
	if err != nil {
		return nil, fmt.Errorf("resolve --target-dir: %w", err)
	}

	disjoint := map[string]string{
		"backup-dir": absBackup,
		"target-dir": absTarget,
	}
	var absDB string
	if strings.TrimSpace(opts.DBPath) != "" {
		absDB, err = resolveDBPath(opts.DBPath)
		if err != nil {
			return nil, err
		}
		disjoint["db-dir"] = filepath.Dir(absDB)
	}
	baseTmp := tempBaseDir()
	if strings.TrimSpace(opts.WorkDir) != "" {
		absWork, err := filepath.Abs(opts.WorkDir)
		if err != nil {
			return nil, fmt.Errorf("resolve --work-dir: %w", err)
		}
		baseTmp = absWork
		disjoint["work-dir"] = absWork
	}
	if err := validateDisjointDirs(disjoint); err != nil {
		return nil, err
	}

	if opts.UnencryptedBackup && len(opts.BackupKey) > 0 {
		return nil, errors.New("--unencrypted-backup cannot be combined with BLAZELOG_BACKUP_KEY; unset BLAZELOG_BACKUP_KEY or omit --unencrypted-backup")
	}

	manifest, manifestSHA, err := loadAndVerifyBackupManifest(absBackup, opts.BackupKey, opts.UnencryptedBackup)
	if err != nil {
		return nil, sanitizeKeyError(fmt.Errorf("verify backup manifest: %w", err), allKeys...)
	}
	if manifest.Operation == OpRotateKey && len(opts.OldDBKey) == 0 {
		return nil, errors.New("BLAZELOG_OLD_DB_KEY is required to verify restored encrypted old generation")
	}

	// Restore and verify the old generation in a private temporary probe directory BEFORE writing
	// anything to --target-dir, computing the authenticated logical digest directly from the backup.
	var totalBackupBytes uint64 = recoveryCopyMarginBytes
	for _, fe := range manifest.Files {
		if fe.Size > 0 {
			totalBackupBytes += uint64(fe.Size)
		}
	}
	if err := os.MkdirAll(baseTmp, 0o700); err != nil {
		return nil, fmt.Errorf("prepare temp directory %s: %w", baseTmp, err)
	}
	if sp, serr := availableSpace(baseTmp); serr != nil {
		return nil, fmt.Errorf("check free space in %s: %w", baseTmp, serr)
	} else if sp.AvailBytes < totalBackupBytes {
		return nil, fmt.Errorf("%w: need %d bytes in %s for rollback verification probe, only %d available",
			ErrDatabaseInsufficientSpace, totalBackupBytes, baseTmp, sp.AvailBytes)
	}

	probeDir, err := os.MkdirTemp(baseTmp, "blazelog-rollback-probe-*")
	if err != nil {
		return nil, fmt.Errorf("create rollback probe dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	if manifest.Operation == OpConvert {
		warnOut(opts.Warnf, "using temporary directory %s to verify plaintext old generation during rollback; ensure it is on an encrypted filesystem", probeDir)
	}
	if err := restoreBackupSet(ctx, absBackup, probeDir, manifest, opts.BackupKey); err != nil {
		return nil, sanitizeKeyError(fmt.Errorf("restore backup into verification probe: %w", err), allKeys...)
	}

	probeDBPath := filepath.Join(probeDir, manifest.SourceDBName)
	probeDB, closeProbe, err := openSourceDB(probeDBPath, manifest.Operation, opts.OldDBKey, false)
	if err != nil {
		return nil, sanitizeKeyError(fmt.Errorf("verify restored old generation readability: %w", err), allKeys...)
	}
	valRes, valErr := validateBlazeLogSchema(ctx, probeDB, opts.MasterKey, opts.AllowExistingFKOrphans, manifest.Operation == OpRotateKey)
	var oldSnap *LogicalSnapshot
	var snapErr error
	if valErr == nil {
		oldSnap, snapErr = computeLogicalSnapshot(ctx, probeDB)
	}
	probeCloseErr := closeProbe()
	if valErr != nil {
		return nil, sanitizeKeyError(fmt.Errorf("restored old generation failed schema/integrity verification: %w", valErr), allKeys...)
	}
	if snapErr != nil {
		return nil, sanitizeKeyError(fmt.Errorf("restored old generation logical snapshot failed: %w", snapErr), allKeys...)
	}
	if probeCloseErr != nil {
		return nil, sanitizeKeyError(fmt.Errorf("close rollback verification probe: %w", probeCloseErr), allKeys...)
	}

	// Lock active DB (if provided) and confirm no new writes occurred since conversion
	// by comparing a read-only private copy of --db against the verified backup's logical digest.
	if absDB != "" {
		lock, err := acquireDBLock(dbLockPath(absDB), true, true, manifest.SourceUID, manifest.SourceGID)
		if err != nil {
			return nil, sanitizeKeyError(err, allKeys...)
		}
		defer lock.Close()

		if err := checkSQLiteProcessLocks(absDB); err != nil {
			return nil, sanitizeKeyError(err, allKeys...)
		}

		activeRec, activeErr := loadOpRecord(absDB, "")
		if activeErr == nil && activeRec.OpID == manifest.OpID && activeRec.BackupManifestSHA256 != "" && activeRec.BackupManifestSHA256 != manifestSHA {
			return nil, errors.New("backup manifest does not match active operation record")
		}

		if !opts.AcceptDataLoss {
			preSwapConfirmed := false
			if activeErr == nil && activeRec.OpID == manifest.OpID {
				switch activeRec.Step {
				case StepColdCopyVerified, StepTrialRestoreVerified:
					if verifySourceSetMatchesRecord(activeRec) == nil {
						preSwapConfirmed = true
					} else {
						return nil, errors.New("refusing simple rollback: source database or sidecars changed after cold backup (pass --accept-data-loss only with explicit operator acceptance)")
					}
				case StepLocked, StepColdCopyStarted, StepOriginalCheckpointStarted:
					// Inspect a private copy (inside baseTmp) of the live source under the old engine;
					// return actual copy/open/digest errors directly instead of falling through to encrypted check.
					copyDBPath, cleanupCopy, cerr := copyDBSetForReadOnlyCheckIn(absDB, baseTmp)
					if cerr != nil {
						return nil, sanitizeKeyError(fmt.Errorf("copy active source database to check for new writes: %w (pass --accept-data-loss only with explicit operator acceptance)", cerr), allKeys...)
					}
					srcDB, closeSrc, oerr := openSourceDB(copyDBPath, manifest.Operation, opts.OldDBKey, false)
					if oerr != nil {
						cleanupCopy()
						return nil, sanitizeKeyError(fmt.Errorf("open active source database to check for new writes: %w (if damaged, pass --accept-data-loss explicitly)", oerr), allKeys...)
					}
					curSnap, serr := computeLogicalSnapshot(ctx, srcDB)
					closeErr := closeSrc()
					cleanupCopy()
					if serr != nil {
						return nil, sanitizeKeyError(fmt.Errorf("inspect active source database for new writes: %w", serr), allKeys...)
					}
					if closeErr != nil {
						return nil, sanitizeKeyError(fmt.Errorf("close active source database inspection copy: %w", closeErr), allKeys...)
					}
					if curSnap.LogicalDigest != oldSnap.LogicalDigest {
						return nil, errors.New("refusing simple rollback: active database contains new writes since cold backup (rollback would lose newer changes; pass --accept-data-loss only with explicit operator acceptance)")
					}
					preSwapConfirmed = true
				case StepCheckpointVerified, StepExportStarted, StepExportDone, StepTargetVerified, StepSwapPrepared:
					if verifyFileMatchesClean(absDB, activeRec.SourceCleanSHA256) == nil {
						preSwapConfirmed = true
					}
				case StepSwapped, StepPostSwapVerified, StepCompleted:
					preSwapConfirmed = false
				}
			}

			if !preSwapConfirmed {
				if len(opts.NewDBKey) == 0 {
					return nil, errors.New("BLAZELOG_DB_KEY is required with --db to verify no new writes occurred since conversion (or pass --accept-data-loss explicitly)")
				}
				copyDBPath, cleanupCopy, cerr := copyDBSetForReadOnlyCheckIn(absDB, baseTmp)
				if cerr != nil {
					return nil, sanitizeKeyError(fmt.Errorf("copy active database to check for new writes: %w (if the active database is damaged or unreachable, pass --accept-data-loss explicitly)", cerr), allKeys...)
				}
				checkDB, checkHolder, err := openEncryptedForMaintenance(copyDBPath, opts.NewDBKey, false, false)
				if err != nil {
					cleanupCopy()
					return nil, sanitizeKeyError(fmt.Errorf("open active database to check for new writes: %w (if the active database is damaged or unreachable, pass --accept-data-loss explicitly)", err), allKeys...)
				}
				curSnap, serr := computeLogicalSnapshot(ctx, checkDB)
				closeErr := checkDB.Close()
				checkHolder.zeroKey()
				cleanupCopy()
				if serr != nil {
					return nil, sanitizeKeyError(fmt.Errorf("inspect active database for new writes: %w", serr), allKeys...)
				}
				if closeErr != nil {
					return nil, sanitizeKeyError(fmt.Errorf("close active database inspection copy: %w", closeErr), allKeys...)
				}
				if curSnap.LogicalDigest != oldSnap.LogicalDigest {
					return nil, errors.New("refusing simple rollback: active database contains new writes since conversion (rollback would lose newer changes; pass --accept-data-loss only with explicit operator acceptance)")
				}
			}
		}
	}

	// Only after all checks succeed, restore verified old generation into clean --target-dir.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ensureEmptyOrNewDir(absTarget, 0o700); err != nil {
		return nil, fmt.Errorf("prepare --target-dir: %w", err)
	}
	cleanupTarget := func() {
		for _, fe := range manifest.Files {
			_ = os.Remove(filepath.Join(absTarget, fe.Name))
		}
	}
	if err := restoreBackupSet(context.WithoutCancel(ctx), absBackup, absTarget, manifest, opts.BackupKey); err != nil {
		cleanupTarget()
		return nil, sanitizeKeyError(fmt.Errorf("restore old generation to %s: %w", absTarget, err), allKeys...)
	}
	for _, fe := range manifest.Files {
		p := filepath.Join(absTarget, fe.Name)
		if err := ensureOwnerAndMode(p, manifest.SourceUID, manifest.SourceGID, 0o600); err != nil {
			cleanupTarget()
			return nil, err
		}
	}
	if err := ensureOwnerAndMode(absTarget, manifest.SourceUID, manifest.SourceGID, 0o700); err != nil {
		cleanupTarget()
		return nil, err
	}
	if err := syncDir(absTarget); err != nil {
		cleanupTarget()
		return nil, err
	}

	return &OperationResult{
		OpID:                  manifest.OpID,
		Operation:             manifest.Operation,
		DBPath:                filepath.Join(absTarget, manifest.SourceDBName),
		BackupDir:             absBackup,
		TargetDir:             absTarget,
		SchemaVersion:         valRes.SchemaVersion,
		TableCounts:           oldSnap.TableCounts,
		LogicalDigest:         oldSnap.LogicalDigest,
		SSHCredentialsChecked: valRes.SSHCredentialsOK,
		FKViolationCounts:     valRes.FKViolationCounts,
		BackupEncrypted:       manifest.Encrypted,
	}, nil
}

// VerifyDatabase performs a read-only integrity, cipher, schema, FK, and SSH verification of
// an encrypted BlazeLog SQLite database on any platform (including Windows) without modifying it.
func VerifyDatabase(ctx context.Context, opts VerifyOptions) (*OperationResult, error) {
	if len(opts.DBKey) == 0 {
		return nil, ErrDatabaseKeyRequired
	}
	absDB, err := resolveDBPath(opts.DBPath)
	if err != nil {
		return nil, err
	}
	if err := checkOpMarkerAbsent(absDB); err != nil {
		return nil, err
	}
	// Hold non-creating shared lock during copy if .dblock exists to prevent racing with offline ops.
	lock, err := acquireDBLock(dbLockPath(absDB), false, false, -1, -1)
	if err != nil {
		return nil, err
	}
	if lock != nil {
		defer lock.Close()
		if err := checkOpMarkerAbsent(absDB); err != nil {
			return nil, err
		}
	}
	return verifyLockedDatabase(ctx, absDB, opts)
}

func verifyLockedDatabase(ctx context.Context, absDB string, opts VerifyOptions) (*OperationResult, error) {
	allKeys := [][]byte{opts.DBKey, opts.MasterKey}
	if err := inspectExistingDB(absDB); err != nil {
		return nil, err
	}

	copyDBPath, cleanupCopy, err := copyDBSetForReadOnlyCheck(absDB)
	if err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	defer cleanupCopy()

	db, holder, err := openEncryptedForMaintenance(copyDBPath, opts.DBKey, false, false)
	if err != nil {
		return nil, sanitizeKeyError(err, allKeys...)
	}
	valRes, valErr := validateBlazeLogSchema(ctx, db, opts.MasterKey, opts.AllowExistingFKOrphans, true)
	var snap *LogicalSnapshot
	var snapErr error
	if valErr == nil {
		snap, snapErr = computeLogicalSnapshot(ctx, db)
	}
	closeErr := db.Close()
	holder.zeroKey()
	if valErr != nil {
		return nil, sanitizeKeyError(valErr, allKeys...)
	}
	if snapErr != nil {
		return nil, sanitizeKeyError(snapErr, allKeys...)
	}
	if closeErr != nil {
		return nil, sanitizeKeyError(fmt.Errorf("close verification copy: %w", closeErr), allKeys...)
	}

	return &OperationResult{
		DBPath:                absDB,
		SchemaVersion:         valRes.SchemaVersion,
		TableCounts:           snap.TableCounts,
		LogicalDigest:         snap.LogicalDigest,
		SSHCredentialsChecked: valRes.SSHCredentialsOK,
		FKViolationCounts:     valRes.FKViolationCounts,
	}, nil
}
