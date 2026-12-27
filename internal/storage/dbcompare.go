package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/security"
)

// LogicalSnapshot captures metadata, row counts, and a canonical SHA-256 digest of a database's
// schema, pragmas, sequences, and every row/cell in primary-key order without storing any cell values.
type LogicalSnapshot struct {
	SchemaVersion int              `json:"schema_version"`
	UserVersion   int64            `json:"user_version"`
	ApplicationID int64            `json:"application_id"`
	AutoVacuum    int              `json:"auto_vacuum"`
	TableCounts   map[string]int64 `json:"table_counts"`
	LogicalDigest string           `json:"logical_digest"`
}

// SchemaValidationResult summarizes schema, integrity, FK, and SSH checks without any cell values.
type SchemaValidationResult struct {
	SchemaVersion      int
	FKViolationsDigest string
	FKViolationCounts  map[string]int
	SSHCredentialsOK   int
}

type schemaObject struct {
	Type    string
	Name    string
	TblName string
	SQL     sql.NullString
}

type columnSpec struct {
	Name string
	PK   int
}

// expectedSchemaTables returns the exact set of user tables expected for BlazeLog schema version v.
func expectedSchemaTables(version int) (map[string]bool, error) {
	if version < 1 || version > len(migrations) {
		return nil, fmt.Errorf("unsupported schema version %d (supported: 1..%d)", version, len(migrations))
	}
	tables := map[string]bool{
		"schema_migrations": true,
		"users":             true,
		"projects":          true,
		"project_users":     true,
		"alerts":            true,
		"connections":       true,
	}
	if version >= 2 {
		tables["refresh_tokens"] = true
	}
	if version >= 3 {
		tables["alert_history"] = true
	}
	if version >= 4 {
		tables["agents"] = true
		tables["agent_projects"] = true
	}
	return tables, nil
}

// migration6FKEdges are the exact orphaned project_id -> projects edges cleaned up by migration 6.
var migration6FKEdges = map[string]bool{
	"agent_projects->projects": true,
	"project_users->projects":  true,
	"alerts->projects":         true,
	"connections->projects":    true,
}

// knownBlazeLogFKEdges are all foreign key edges defined in BlazeLog migrations 1..6.
var knownBlazeLogFKEdges = map[string]bool{
	"agent_projects->projects": true,
	"agent_projects->agents":   true,
	"project_users->projects":  true,
	"project_users->users":     true,
	"alerts->projects":         true,
	"connections->projects":    true,
	"refresh_tokens->users":    true,
	"alert_history->alerts":    true,
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func checkCipherIntegrity(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA cipher_integrity_check")
	if err != nil {
		return fmt.Errorf("PRAGMA cipher_integrity_check: %w", err)
	}
	defer rows.Close()
	var findings []string
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			return fmt.Errorf("scan cipher_integrity_check: %w", err)
		}
		findings = append(findings, msg)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate cipher_integrity_check: %w", err)
	}
	if len(findings) > 0 {
		return fmt.Errorf("cipher_integrity_check failed (%d findings, first: %s)", len(findings), findings[0])
	}
	return nil
}

func checkSQLiteIntegrity(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("PRAGMA integrity_check: %w", err)
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil {
			return fmt.Errorf("scan integrity_check: %w", err)
		}
		msgs = append(msgs, msg)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate integrity_check: %w", err)
	}
	if len(msgs) != 1 || msgs[0] != "ok" {
		first := "<empty>"
		if len(msgs) > 0 {
			first = msgs[0]
		}
		return fmt.Errorf("integrity_check failed (%d lines, first: %s)", len(msgs), first)
	}
	return nil
}

// validateBlazeLogSchema verifies schema_migrations continuity, exact BlazeLog table set,
// PRAGMA integrity_check, PRAGMA foreign_key_check (with controlled handling of pre-migration-6
// project_id orphans and optional --allow-existing-fk-orphans), and optional SSH credential decryption.
func validateBlazeLogSchema(ctx context.Context, db *sql.DB, masterKey []byte, allowExistingFKOrphans bool, checkCipher bool) (*SchemaValidationResult, error) {
	result, err := validateDatabaseStructure(ctx, db, allowExistingFKOrphans, checkCipher)
	if err != nil {
		return nil, err
	}
	result.SSHCredentialsOK, err = verifySSHCredentials(ctx, db, masterKey)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func validateDatabaseStructure(ctx context.Context, db *sql.DB, allowExistingFKOrphans, checkCipher bool) (*SchemaValidationResult, error) {
	if checkCipher {
		if err := checkCipherIntegrity(ctx, db); err != nil {
			return nil, err
		}
	}
	if err := checkSQLiteIntegrity(ctx, db); err != nil {
		return nil, err
	}

	// Collect actual non-internal tables.
	actualTables := make(map[string]bool)
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\'")
	if err != nil {
		return nil, fmt.Errorf("query sqlite_schema tables: %w", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan table name: %w", err)
		}
		actualTables[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate sqlite_schema tables: %w", err)
	}
	_ = rows.Close()

	if !actualTables["schema_migrations"] {
		return nil, fmt.Errorf("%w: missing schema_migrations table", ErrDatabaseUnrecognized)
	}

	// Verify contiguous migration history 1..V with exact migration names.
	mRows, err := db.QueryContext(ctx, "SELECT version, name FROM schema_migrations ORDER BY version ASC")
	if err != nil {
		return nil, fmt.Errorf("query schema_migrations: %w", err)
	}
	var appliedVersions []int
	var appliedNames []string
	for mRows.Next() {
		var v int
		var n string
		if err := mRows.Scan(&v, &n); err != nil {
			_ = mRows.Close()
			return nil, fmt.Errorf("scan schema_migrations: %w", err)
		}
		appliedVersions = append(appliedVersions, v)
		appliedNames = append(appliedNames, n)
	}
	if err := mRows.Err(); err != nil {
		_ = mRows.Close()
		return nil, fmt.Errorf("iterate schema_migrations: %w", err)
	}
	_ = mRows.Close()

	if len(appliedVersions) == 0 {
		return nil, fmt.Errorf("%w: schema_migrations has no applied versions", ErrDatabaseUnrecognized)
	}
	maxSupported := len(migrations)
	for i, v := range appliedVersions {
		expectedV := i + 1
		if v > maxSupported {
			return nil, fmt.Errorf("%w: schema version %d is newer than supported maximum %d", ErrDatabaseUnrecognized, v, maxSupported)
		}
		if v != expectedV {
			return nil, fmt.Errorf("%w: gap or unexpected version in schema_migrations (expected %d, found %d)", ErrDatabaseUnrecognized, expectedV, v)
		}
		if appliedNames[i] != migrations[expectedV-1].Name {
			return nil, fmt.Errorf("%w: unexpected migration name for version %d (got %q, expected %q)", ErrDatabaseUnrecognized, v, appliedNames[i], migrations[expectedV-1].Name)
		}
	}
	schemaVersion := appliedVersions[len(appliedVersions)-1]

	expectedTables, err := expectedSchemaTables(schemaVersion)
	if err != nil {
		return nil, err
	}
	for tbl := range expectedTables {
		if !actualTables[tbl] {
			return nil, fmt.Errorf("%w: missing expected BlazeLog table %q for schema version %d", ErrDatabaseUnrecognized, tbl, schemaVersion)
		}
	}
	for tbl := range actualTables {
		if !expectedTables[tbl] {
			return nil, fmt.Errorf("%w: foreign or unexpected table %q found in database", ErrDatabaseUnrecognized, tbl)
		}
	}

	fkDigest, fkCounts, err := inspectForeignKeys(ctx, db, schemaVersion, allowExistingFKOrphans)
	if err != nil {
		return nil, err
	}

	return &SchemaValidationResult{
		SchemaVersion:      schemaVersion,
		FKViolationsDigest: fkDigest,
		FKViolationCounts:  fkCounts,
	}, nil
}

func inspectForeignKeys(ctx context.Context, db *sql.DB, schemaVersion int, allowExistingFKOrphans bool) (string, map[string]int, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return "", nil, fmt.Errorf("PRAGMA foreign_key_check: %w", err)
	}

	type fkRaw struct {
		table  string
		rowID  sql.NullInt64
		parent string
		fkID   int
	}
	var rawList []fkRaw
	counts := make(map[string]int)
	blocked := make(map[string]int)
	unknown := make(map[string]int)

	for rows.Next() {
		var r fkRaw
		if err := rows.Scan(&r.table, &r.rowID, &r.parent, &r.fkID); err != nil {
			_ = rows.Close()
			return "", nil, fmt.Errorf("scan foreign_key_check: %w", err)
		}
		edge := r.table + "->" + r.parent
		counts[edge]++
		rawList = append(rawList, r)

		if !knownBlazeLogFKEdges[edge] {
			unknown[edge]++
			continue
		}
		if schemaVersion < 6 && migration6FKEdges[edge] {
			continue
		}
		if !allowExistingFKOrphans {
			blocked[edge]++
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", nil, fmt.Errorf("iterate foreign_key_check: %w", err)
	}
	_ = rows.Close()

	if len(unknown) > 0 {
		return "", nil, fmt.Errorf("foreign_key_check failed with unrecognized FK violations: %s", formatCountMap(unknown))
	}
	if len(blocked) > 0 {
		return "", nil, fmt.Errorf("foreign_key_check failed (%s); inspect orphaned rows or rerun with --allow-existing-fk-orphans to preserve exact existing rows", formatCountMap(blocked))
	}

	// Hash each violating row by its stable primary key cells rather than SQLite's volatile
	// hidden rowid (which sqlcipher_export renumbers contiguously if earlier rows were deleted).
	pkOrderCache := make(map[string][]columnSpec)
	entries := make([]string, 0, len(rawList))
	for _, r := range rawList {
		pkDigest := "null-rowid"
		if r.rowID.Valid {
			pkCols, ok := pkOrderCache[r.table]
			if !ok {
				cols, orderCols, cerr := queryTableColumns(ctx, db, r.table)
				if cerr != nil {
					return "", nil, fmt.Errorf("resolve primary key for FK check on %s: %w", r.table, cerr)
				}
				orderSet := make(map[string]bool, len(orderCols))
				for _, name := range orderCols {
					orderSet[name] = true
				}
				pkCols = make([]columnSpec, 0, len(orderCols))
				for _, name := range orderCols {
					for _, c := range cols {
						if c.Name == name && orderSet[c.Name] {
							pkCols = append(pkCols, c)
							break
						}
					}
				}
				pkOrderCache[r.table] = pkCols
			}
			var sel []string
			for _, c := range pkCols {
				q := quoteIdent(c.Name)
				sel = append(sel,
					fmt.Sprintf("typeof(%s)", q),
					fmt.Sprintf("CASE WHEN typeof(%s)='integer' THEN %s ELSE NULL END", q, q),
					fmt.Sprintf("CASE WHEN typeof(%s)='real' THEN %s ELSE NULL END", q, q),
					fmt.Sprintf("CASE WHEN typeof(%s) IN ('text','blob') THEN CAST(%s AS BLOB) ELSE NULL END", q, q),
				)
			}
			q := fmt.Sprintf("SELECT %s FROM %s WHERE rowid = ?", strings.Join(sel, ", "), quoteIdent(r.table))
			rRows, qerr := db.QueryContext(ctx, q, r.rowID.Int64)
			if qerr != nil {
				return "", nil, fmt.Errorf("lookup FK violation PK on %s: %w", r.table, qerr)
			}
			if !rRows.Next() {
				_ = rRows.Close()
				return "", nil, fmt.Errorf("FK violation row disappeared on %s", r.table)
			}
			cells, serr := scanExactRow(rRows, len(pkCols))
			_ = rRows.Close()
			if serr != nil {
				return "", nil, fmt.Errorf("scan FK violation PK on %s: %w", r.table, serr)
			}
			pkHash := sha256.New()
			for _, cell := range cells {
				writeExactCellHash(pkHash, cell)
			}
			pkDigest = hex.EncodeToString(pkHash.Sum(nil))
		}
		entries = append(entries, fmt.Sprintf("%s|%s|%d|%s", r.table, r.parent, r.fkID, pkDigest))
	}

	sort.Strings(entries)
	h := sha256.New()
	for _, e := range entries {
		_, _ = h.Write([]byte(e))
		_, _ = h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil)), counts, nil
}

func formatCountMap(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// verifySSHCredentials verifies that every non-empty connections.credentials_encrypted value
// decrypts cleanly with masterKey without ever logging or returning decrypted values.
func verifySSHCredentials(ctx context.Context, db *sql.DB, masterKey []byte) (int, error) {
	rows, err := db.QueryContext(ctx, "SELECT credentials_encrypted FROM connections WHERE credentials_encrypted IS NOT NULL AND length(credentials_encrypted) > 0 ORDER BY id ASC")
	if err != nil {
		return 0, fmt.Errorf("query connections credentials: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			return 0, fmt.Errorf("scan connections credentials row %d: %w", count, err)
		}
		if len(blob) == 0 {
			continue
		}
		if len(masterKey) == 0 {
			return 0, errors.New("database contains encrypted SSH credentials in connections table; BLAZELOG_MASTER_KEY is required to verify readability before conversion")
		}
		var enc security.EncryptedData
		if err := json.Unmarshal(blob, &enc); err != nil {
			return 0, fmt.Errorf("unmarshal encrypted SSH credentials (row index %d): %w", count, err)
		}
		plain, err := security.Decrypt(&enc, masterKey)
		if err != nil {
			return 0, fmt.Errorf("decrypt SSH credentials with BLAZELOG_MASTER_KEY (row index %d): %w", count, err)
		}
		clear(plain)
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate connections credentials: %w", err)
	}
	return count, nil
}

func querySchemaObjects(ctx context.Context, db *sql.DB) ([]schemaObject, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT type, name, tbl_name, sql
		FROM sqlite_schema
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\'
		ORDER BY type ASC, name ASC, tbl_name ASC, COALESCE(sql, '') ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query sqlite_schema definitions: %w", err)
	}
	defer rows.Close()
	var objs []schemaObject
	for rows.Next() {
		var o schemaObject
		if err := rows.Scan(&o.Type, &o.Name, &o.TblName, &o.SQL); err != nil {
			return nil, fmt.Errorf("scan sqlite_schema: %w", err)
		}
		objs = append(objs, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sqlite_schema: %w", err)
	}
	return objs, nil
}

func queryTableColumns(ctx context.Context, db *sql.DB, table string) ([]columnSpec, []string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteIdent(table)+")")
	if err != nil {
		return nil, nil, fmt.Errorf("PRAGMA table_info(%s): %w", table, err)
	}
	defer rows.Close()

	var cols []columnSpec
	type pkCol struct {
		ord  int
		name string
	}
	var pks []pkCol
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, nil, fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		cols = append(cols, columnSpec{Name: name, PK: pk})
		if pk > 0 {
			pks = append(pks, pkCol{ord: pk, name: name})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate table_info(%s): %w", table, err)
	}
	sort.Slice(pks, func(i, j int) bool { return pks[i].ord < pks[j].ord })
	orderCols := make([]string, 0, len(pks))
	for _, p := range pks {
		orderCols = append(orderCols, p.name)
	}
	if len(orderCols) == 0 {
		for _, c := range cols {
			orderCols = append(orderCols, c.Name)
		}
	}
	return cols, orderCols, nil
}

// buildExactSelectQuery builds a SELECT that preserves exact SQLite storage classes and raw bytes
// without driver-level DATETIME-to-time.Time coercion:
// For each column i, selects 4 expressions:
//   typeof(c),
//   CASE WHEN typeof(c)='integer' THEN c ELSE NULL END,
//   CASE WHEN typeof(c)='real' THEN c ELSE NULL END,
//   CASE WHEN typeof(c) IN ('text','blob') THEN CAST(c AS BLOB) ELSE NULL END
func buildExactSelectQuery(table string, cols []columnSpec, orderCols []string) string {
	sel := make([]string, 0, 4*len(cols))
	for _, c := range cols {
		q := quoteIdent(c.Name)
		sel = append(sel,
			fmt.Sprintf("typeof(%s)", q),
			fmt.Sprintf("CASE WHEN typeof(%s)='integer' THEN %s ELSE NULL END", q, q),
			fmt.Sprintf("CASE WHEN typeof(%s)='real' THEN %s ELSE NULL END", q, q),
			fmt.Sprintf("CASE WHEN typeof(%s) IN ('text','blob') THEN CAST(%s AS BLOB) ELSE NULL END", q, q),
		)
	}
	hasPK := false
	for _, c := range cols {
		hasPK = hasPK || c.PK > 0
	}
	ord := make([]string, 0, len(orderCols))
	for _, c := range orderCols {
		q := quoteIdent(c)
		if !hasPK { // a primary key is unique without its type, and its index saves sorting the table in memory
			ord = append(ord, fmt.Sprintf("typeof(%s) ASC", q))
		}
		ord = append(ord, q+" ASC")
	}
	return fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", strings.Join(sel, ", "), quoteIdent(table), strings.Join(ord, ", "))
}

type exactCell struct {
	Type     string
	IntVal   int64
	RealBits uint64
	RawBytes []byte
}

func scanExactRow(rows *sql.Rows, numCols int) ([]exactCell, error) {
	types := make([]string, numCols)
	ints := make([]sql.NullInt64, numCols)
	reals := make([]sql.NullFloat64, numCols)
	blobs := make([]sql.RawBytes, numCols)

	dest := make([]any, numCols*4)
	for i := 0; i < numCols; i++ {
		dest[i*4+0] = &types[i]
		dest[i*4+1] = &ints[i]
		dest[i*4+2] = &reals[i]
		dest[i*4+3] = &blobs[i]
	}
	if err := rows.Scan(dest...); err != nil {
		return nil, err
	}
	cells := make([]exactCell, numCols)
	for i := 0; i < numCols; i++ {
		c := exactCell{Type: types[i]}
		switch types[i] {
		case "null":
		case "integer":
			if !ints[i].Valid {
				return nil, fmt.Errorf("column %d reported type integer with NULL value", i)
			}
			c.IntVal = ints[i].Int64
		case "real":
			if !reals[i].Valid {
				return nil, fmt.Errorf("column %d reported type real with NULL value", i)
			}
			c.RealBits = math.Float64bits(reals[i].Float64)
		case "text", "blob":
			if blobs[i] != nil {
				c.RawBytes = append([]byte(nil), blobs[i]...)
			} else {
				c.RawBytes = []byte{}
			}
		default:
			return nil, fmt.Errorf("column %d has unexpected SQLite storage type %q", i, types[i])
		}
		cells[i] = c
	}
	return cells, nil
}

func cellsEqual(a, b exactCell) bool {
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case "null":
		return true
	case "integer":
		return a.IntVal == b.IntVal
	case "real":
		return a.RealBits == b.RealBits
	case "text", "blob":
		return bytes.Equal(a.RawBytes, b.RawBytes)
	default:
		return false
	}
}

func writeLenPrefixed(h interface{ Write([]byte) (int, error) }, b []byte) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(b)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(b)
}

func writeExactCellHash(h interface{ Write([]byte) (int, error) }, c exactCell) {
	writeLenPrefixed(h, []byte(c.Type))
	var numBuf [8]byte
	switch c.Type {
	case "null":
	case "integer":
		binary.BigEndian.PutUint64(numBuf[:], uint64(c.IntVal))
		_, _ = h.Write(numBuf[:])
	case "real":
		binary.BigEndian.PutUint64(numBuf[:], c.RealBits)
		_, _ = h.Write(numBuf[:])
	case "text", "blob":
		writeLenPrefixed(h, c.RawBytes)
	}
}

func queryDBPragmas(ctx context.Context, db *sql.DB) (userVersion, appID int64, autoVacuum int, err error) {
	if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion); err != nil {
		return 0, 0, 0, fmt.Errorf("PRAGMA user_version: %w", err)
	}
	if err = db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&appID); err != nil {
		return 0, 0, 0, fmt.Errorf("PRAGMA application_id: %w", err)
	}
	if err = db.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&autoVacuum); err != nil {
		return 0, 0, 0, fmt.Errorf("PRAGMA auto_vacuum: %w", err)
	}
	return userVersion, appID, autoVacuum, nil
}

func querySQLiteSequence(ctx context.Context, db *sql.DB) (bool, [][2]string, error) {
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='sqlite_sequence'").Scan(&exists); err != nil {
		return false, nil, fmt.Errorf("check sqlite_sequence: %w", err)
	}
	if exists == 0 {
		return false, nil, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT name, CAST(seq AS TEXT) FROM sqlite_sequence ORDER BY name ASC")
	if err != nil {
		return false, nil, fmt.Errorf("query sqlite_sequence: %w", err)
	}
	defer rows.Close()
	var seqs [][2]string
	for rows.Next() {
		var name, seq string
		if err := rows.Scan(&name, &seq); err != nil {
			return false, nil, fmt.Errorf("scan sqlite_sequence: %w", err)
		}
		seqs = append(seqs, [2]string{name, seq})
	}
	return true, seqs, rows.Err()
}

// computeLogicalSnapshot streams schema, pragmas, sequences, and every row/cell in PK order
// into a canonical SHA-256 digest with O(1) memory overhead. No cell values are stored or logged.
func computeLogicalSnapshot(ctx context.Context, db *sql.DB) (*LogicalSnapshot, error) {
	uv, appID, av, err := queryDBPragmas(ctx, db)
	if err != nil {
		return nil, err
	}
	objs, err := querySchemaObjects(ctx, db)
	if err != nil {
		return nil, err
	}
	hasSeq, seqs, err := querySQLiteSequence(ctx, db)
	if err != nil {
		return nil, err
	}

	var schemaVersion int
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&schemaVersion); err != nil {
		return nil, fmt.Errorf("query max schema version: %w", err)
	}

	h := sha256.New()
	writeLenPrefixed(h, []byte("BLAZELOG-LOGICAL-V1"))
	var metaBuf [24]byte
	binary.BigEndian.PutUint64(metaBuf[0:8], uint64(uv))
	binary.BigEndian.PutUint64(metaBuf[8:16], uint64(appID))
	binary.BigEndian.PutUint64(metaBuf[16:24], uint64(av))
	_, _ = h.Write(metaBuf[:])

	var tables []string
	for _, o := range objs {
		writeLenPrefixed(h, []byte("OBJ"))
		writeLenPrefixed(h, []byte(o.Type))
		writeLenPrefixed(h, []byte(o.Name))
		writeLenPrefixed(h, []byte(o.TblName))
		if o.SQL.Valid {
			writeLenPrefixed(h, []byte("1"))
			writeLenPrefixed(h, []byte(o.SQL.String))
		} else {
			writeLenPrefixed(h, []byte("0"))
		}
		if o.Type == "table" {
			tables = append(tables, o.Name)
		}
	}
	sort.Strings(tables)

	if hasSeq {
		writeLenPrefixed(h, []byte("SEQ:1"))
		for _, s := range seqs {
			writeLenPrefixed(h, []byte(s[0]))
			writeLenPrefixed(h, []byte(s[1]))
		}
	} else {
		writeLenPrefixed(h, []byte("SEQ:0"))
	}

	tableCounts := make(map[string]int64, len(tables))
	for _, tbl := range tables {
		cols, orderCols, err := queryTableColumns(ctx, db, tbl)
		if err != nil {
			return nil, err
		}
		writeLenPrefixed(h, []byte("TABLE"))
		writeLenPrefixed(h, []byte(tbl))
		for _, c := range cols {
			writeLenPrefixed(h, []byte(c.Name))
		}

		q := buildExactSelectQuery(tbl, cols, orderCols)
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("select table %s: %w", tbl, err)
		}
		var count int64
		for rows.Next() {
			cells, err := scanExactRow(rows, len(cols))
			if err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan table %s row %d: %w", tbl, count, err)
			}
			writeLenPrefixed(h, []byte("ROW"))
			for _, c := range cells {
				writeExactCellHash(h, c)
			}
			count++
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate table %s: %w", tbl, err)
		}
		_ = rows.Close()

		var cntBuf [8]byte
		binary.BigEndian.PutUint64(cntBuf[:], uint64(count))
		_, _ = h.Write(cntBuf[:])
		tableCounts[tbl] = count
	}

	return &LogicalSnapshot{
		SchemaVersion: schemaVersion,
		UserVersion:   uv,
		ApplicationID: appID,
		AutoVacuum:    av,
		TableCounts:   tableCounts,
		LogicalDigest: hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// compareDatabasesFull directly compares srcDB and dstDB lock-step across pragmas, sqlite_schema
// definitions, sqlite_sequence, table counts, and every row/cell in primary-key order (types,
// NULL, INTEGER, IEEE-754 REAL bits, raw UTF-8 TEXT bytes including dates, and raw BLOB bytes).
// Mismatch errors never include any cell values.
func compareDatabasesFull(ctx context.Context, srcDB, dstDB *sql.DB) error {
	srcUV, srcApp, srcAV, err := queryDBPragmas(ctx, srcDB)
	if err != nil {
		return fmt.Errorf("source pragmas: %w", err)
	}
	dstUV, dstApp, dstAV, err := queryDBPragmas(ctx, dstDB)
	if err != nil {
		return fmt.Errorf("target pragmas: %w", err)
	}
	if srcUV != dstUV {
		return fmt.Errorf("user_version mismatch: source=%d target=%d", srcUV, dstUV)
	}
	if srcApp != dstApp {
		return fmt.Errorf("application_id mismatch: source=%d target=%d", srcApp, dstApp)
	}
	if srcAV != dstAV {
		return fmt.Errorf("auto_vacuum mismatch: source=%d target=%d", srcAV, dstAV)
	}

	srcObjs, err := querySchemaObjects(ctx, srcDB)
	if err != nil {
		return fmt.Errorf("source schema: %w", err)
	}
	dstObjs, err := querySchemaObjects(ctx, dstDB)
	if err != nil {
		return fmt.Errorf("target schema: %w", err)
	}
	if len(srcObjs) != len(dstObjs) {
		return fmt.Errorf("sqlite_schema object count mismatch: source=%d target=%d", len(srcObjs), len(dstObjs))
	}
	var tables []string
	for i := range srcObjs {
		if srcObjs[i] != dstObjs[i] {
			return fmt.Errorf("sqlite_schema mismatch at index %d (source=%s/%s target=%s/%s)",
				i, srcObjs[i].Type, srcObjs[i].Name, dstObjs[i].Type, dstObjs[i].Name)
		}
		if srcObjs[i].Type == "table" {
			tables = append(tables, srcObjs[i].Name)
		}
	}
	sort.Strings(tables)

	srcHasSeq, srcSeqs, err := querySQLiteSequence(ctx, srcDB)
	if err != nil {
		return fmt.Errorf("source sqlite_sequence: %w", err)
	}
	dstHasSeq, dstSeqs, err := querySQLiteSequence(ctx, dstDB)
	if err != nil {
		return fmt.Errorf("target sqlite_sequence: %w", err)
	}
	if srcHasSeq != dstHasSeq || len(srcSeqs) != len(dstSeqs) {
		return fmt.Errorf("sqlite_sequence mismatch: source_present=%v(%d) target_present=%v(%d)",
			srcHasSeq, len(srcSeqs), dstHasSeq, len(dstSeqs))
	}
	for i := range srcSeqs {
		if srcSeqs[i] != dstSeqs[i] {
			return fmt.Errorf("sqlite_sequence entry mismatch at index %d (table %s)", i, srcSeqs[i][0])
		}
	}

	for _, tbl := range tables {
		srcCols, srcOrder, err := queryTableColumns(ctx, srcDB, tbl)
		if err != nil {
			return fmt.Errorf("source columns(%s): %w", tbl, err)
		}
		dstCols, _, err := queryTableColumns(ctx, dstDB, tbl)
		if err != nil {
			return fmt.Errorf("target columns(%s): %w", tbl, err)
		}
		if len(srcCols) != len(dstCols) {
			return fmt.Errorf("table %s column count mismatch: source=%d target=%d", tbl, len(srcCols), len(dstCols))
		}
		for i := range srcCols {
			if srcCols[i] != dstCols[i] {
				return fmt.Errorf("table %s column %d definition mismatch: source=%s(pk=%d) target=%s(pk=%d)",
					tbl, i, srcCols[i].Name, srcCols[i].PK, dstCols[i].Name, dstCols[i].PK)
			}
		}

		q := buildExactSelectQuery(tbl, srcCols, srcOrder)
		srcRows, err := srcDB.QueryContext(ctx, q)
		if err != nil {
			return fmt.Errorf("query source table %s: %w", tbl, err)
		}
		dstRows, err := dstDB.QueryContext(ctx, q)
		if err != nil {
			_ = srcRows.Close()
			return fmt.Errorf("query target table %s: %w", tbl, err)
		}

		var rowIdx int64
		for {
			sNext := srcRows.Next()
			dNext := dstRows.Next()
			if !sNext && !dNext {
				break
			}
			if sNext != dNext {
				_ = srcRows.Close()
				_ = dstRows.Close()
				return fmt.Errorf("table %s row count mismatch at row index %d (source_has_more=%v target_has_more=%v)", tbl, rowIdx, sNext, dNext)
			}
			sCells, err := scanExactRow(srcRows, len(srcCols))
			if err != nil {
				_ = srcRows.Close()
				_ = dstRows.Close()
				return fmt.Errorf("scan source table %s row %d: %w", tbl, rowIdx, err)
			}
			dCells, err := scanExactRow(dstRows, len(srcCols))
			if err != nil {
				_ = srcRows.Close()
				_ = dstRows.Close()
				return fmt.Errorf("scan target table %s row %d: %w", tbl, rowIdx, err)
			}
			for colIdx := range srcCols {
				if !cellsEqual(sCells[colIdx], dCells[colIdx]) {
					_ = srcRows.Close()
					_ = dstRows.Close()
					return fmt.Errorf("table %s mismatch at row_index=%d column=%s (source_type=%s target_type=%s)",
						tbl, rowIdx, srcCols[colIdx].Name, sCells[colIdx].Type, dCells[colIdx].Type)
				}
			}
			rowIdx++
		}
		sErr := srcRows.Err()
		dErr := dstRows.Err()
		_ = srcRows.Close()
		_ = dstRows.Close()
		if sErr != nil {
			return fmt.Errorf("iterate source table %s: %w", tbl, sErr)
		}
		if dErr != nil {
			return fmt.Errorf("iterate target table %s: %w", tbl, dErr)
		}
	}

	return nil
}
