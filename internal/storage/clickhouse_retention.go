package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/google/uuid"
)

var reTTLIntervalDays = regexp.MustCompile(`(?i)TTL\s+[^\n]*?(?:INTERVAL\s+(\d+)\s+DAY|toIntervalDay\((\d+)\))`)

// parseTTLDays extracts the TTL interval in days from a ClickHouse CREATE TABLE query.
// Returns 0 if no TTL interval in days is present.
func parseTTLDays(createQuery string) int {
	m := reTTLIntervalDays.FindStringSubmatch(createQuery)
	if len(m) < 3 {
		return 0
	}
	numStr := m[1]
	if numStr == "" {
		numStr = m[2]
	}
	days, err := strconv.Atoi(numStr)
	if err != nil {
		return 0
	}
	return days
}

// applyRetentionTTL ensures the logs table and its summary materialized views
// have the configured retention TTL. Any change is logged.
func (s *ClickHouseStorage) applyRetentionTTL(ctx context.Context) error {
	days := s.config.RetentionDays
	if days < 1 {
		days = 30
	}

	oldDays, err := tableTTLDays(ctx, s.db, "logs")
	if err != nil {
		return fmt.Errorf("read logs TTL: %w", err)
	}
	if oldDays != days {
		query := fmt.Sprintf("ALTER TABLE logs MODIFY TTL _date + INTERVAL %d DAY DELETE", days)
		if _, err := s.db.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("modify logs TTL to %d days: %w", days, err)
		}
		switch {
		case oldDays > days:
			log.Printf("clickhouse: lowered logs retention TTL from %d to %d days (logs older than %d days will be deleted)", oldDays, days, days)
		case oldDays > 0:
			log.Printf("clickhouse: changed logs retention TTL from %d to %d days", oldDays, days)
		default:
			log.Printf("clickhouse: applied logs retention TTL of %d days", days)
		}
	}

	mvSpecs := []struct {
		name string
		expr string
	}{
		{"logs_hourly_errors_mv", "toDate(hour)"},
		{"logs_daily_volume_mv", "day"},
		{"logs_http_stats_mv", "toDate(hour)"},
	}
	for _, mv := range mvSpecs {
		innerRaw, innerQuoted, err := innerTableName(ctx, s.db, mv.name)
		if err != nil {
			return fmt.Errorf("resolve summary view %s: %w", mv.name, err)
		}
		if innerRaw == "" {
			continue
		}
		mvOld, err := tableTTLDays(ctx, s.db, innerRaw)
		if err != nil {
			return fmt.Errorf("read %s TTL: %w", mv.name, err)
		}
		if mvOld != days {
			q := fmt.Sprintf("ALTER TABLE %s MODIFY TTL %s + INTERVAL %d DAY DELETE", innerQuoted, mv.expr, days)
			if _, err := s.db.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("modify %s TTL to %d days: %w", mv.name, days, err)
			}
			log.Printf("clickhouse: updated %s retention TTL from %d to %d days", mv.name, mvOld, days)
		}
	}

	return nil
}

func tableTTLDays(ctx context.Context, db *sql.DB, tableName string) (int, error) {
	var createQuery string
	err := db.QueryRowContext(ctx,
		"SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = ?",
		tableName,
	).Scan(&createQuery)
	if err != nil {
		return 0, err
	}
	return parseTTLDays(createQuery), nil
}

// innerTableName resolves the hidden backing storage table of an implicit ClickHouse MaterializedView.
// Returns (rawName, backtickQuotedName, err). Returns ("", "", nil) if the view does not exist.
func innerTableName(ctx context.Context, db *sql.DB, mvName string) (string, string, error) {
	var engine, id string
	err := db.QueryRowContext(ctx,
		"SELECT engine, toString(uuid) FROM system.tables WHERE database = currentDatabase() AND name = ?",
		mvName,
	).Scan(&engine, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if engine != "MaterializedView" {
		return "", "", nil
	}
	// Validate UUID before interpolating into an identifier.
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", "", fmt.Errorf("unexpected view uuid %q for %s: %w", id, mvName, err)
	}
	raw := ".inner_id." + parsed.String()
	return raw, "`" + raw + "`", nil
}

// The searched text of an erasure is personal data, and ClickHouse keeps the text of queries
// and mutations in its logs and system tables. So it is sent as the data of the external table
// needle, and mutations select the entries by the ids collected in erasure_ids.
// Structured fields and labels are stored as JSON (or the literal "null" when absent), so both
// the raw text and its JSON-encoded form are matched while ignoring missing-map "null" values.
const textMatchFrom = `FROM logs CROSS JOIN needle WHERE project_id = ? AND (` +
	`positionCaseInsensitiveUTF8(message, needle.s) > 0 OR ` +
	`positionCaseInsensitiveUTF8(raw, needle.s) > 0 OR ` +
	`positionCaseInsensitiveUTF8(uri, needle.s) > 0 OR ` +
	`(fields != 'null' AND (positionCaseInsensitiveUTF8(fields, needle.s) > 0 OR positionCaseInsensitiveUTF8(fields, needle.j) > 0)) OR ` +
	`(labels != 'null' AND (positionCaseInsensitiveUTF8(labels, needle.s) > 0 OR positionCaseInsensitiveUTF8(labels, needle.j) > 0)))`

func withNeedle(ctx context.Context, text string) (context.Context, error) {
	encoded, err := json.Marshal(text)
	if err != nil {
		return nil, err
	}
	jsonText := string(encoded[1 : len(encoded)-1])
	needle, err := ext.NewTable("needle", ext.Column("s", "String"), ext.Column("j", "String"))
	if err != nil {
		return nil, err
	}
	if err := needle.Append(text, jsonText); err != nil {
		return nil, err
	}
	return clickhouse.Context(ctx, clickhouse.WithExternalTable(needle)), nil
}

// CountByProject returns the number of logs belonging to projectID.
func (r *clickhouseLogRepo) CountByProject(ctx context.Context, projectID string) (int64, error) {
	if projectID == "" {
		return 0, fmt.Errorf("project_id is required")
	}
	var count int64
	if err := r.db.QueryRowContext(ctx, "SELECT count() FROM logs WHERE project_id = ?", projectID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count project logs: %w", err)
	}
	return count, nil
}

// DeleteByProject removes all logs belonging to projectID and rebuilds affected summary table ranges.
func (r *clickhouseLogRepo) DeleteByProject(ctx context.Context, projectID string) (int64, error) {
	if projectID == "" {
		return 0, fmt.Errorf("project_id is required")
	}
	return r.deleteAndRebuildSummaries(ctx, "project_id = ?", []any{projectID}, nil, nil)
}

func (r *clickhouseLogRepo) DeleteProject(ctx context.Context, projectID string, deleteRecord func() error) (int64, error) {
	if projectID == "" || deleteRecord == nil {
		return 0, fmt.Errorf("project_id and record deletion are required")
	}
	return r.deleteAndRebuildSummaries(ctx, "project_id = ?", []any{projectID}, nil, func() error {
		if err := deleteRecord(); err != nil {
			return err
		}
		if r.deletedProjects == nil {
			r.deletedProjects = make(map[string]bool)
		}
		r.deletedProjects[projectID] = true
		return nil
	})
}

// CountByProjectText returns the number of logs in projectID containing text in any text column.
func (r *clickhouseLogRepo) CountByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	if projectID == "" {
		return 0, fmt.Errorf("project_id is required")
	}
	if strings.TrimSpace(text) == "" {
		return 0, fmt.Errorf("search text is required")
	}
	ctx, err := withNeedle(ctx, text)
	if err != nil {
		return 0, fmt.Errorf("prepare search text: %w", err)
	}
	var count int64
	if err := r.db.QueryRowContext(ctx, "SELECT count() "+textMatchFrom, projectID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count matching logs: %w", err)
	}
	return count, nil
}

// DeleteByProjectText removes logs in projectID containing text and rebuilds affected summary table ranges.
func (r *clickhouseLogRepo) DeleteByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	if projectID == "" {
		return 0, fmt.Errorf("project_id is required")
	}
	if strings.TrimSpace(text) == "" {
		return 0, fmt.Errorf("search text is required")
	}
	return r.deleteAndRebuildSummaries(ctx, "project_id = ? AND id IN (SELECT id FROM erasure_ids)", []any{projectID},
		func(ctx context.Context) error { return r.collectErasureIDs(ctx, projectID, text) }, nil)
}

func (r *clickhouseLogRepo) collectErasureIDs(ctx context.Context, projectID, text string) error {
	// An insert left behind by a client that went away could add its ids to the next erasure.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mutationTimeout)
	defer cancel()
	ctx, done := r.interruptible(ctx)
	defer done()

	for _, query := range []string{
		"CREATE TABLE IF NOT EXISTS erasure_ids (id UUID) ENGINE = MergeTree ORDER BY id",
		"TRUNCATE TABLE erasure_ids",
	} {
		if _, err := r.db.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	ctx, err := withNeedle(ctx, text)
	if err != nil {
		return err
	}
	return r.insertSelect(ctx, "INSERT INTO erasure_ids SELECT id "+textMatchFrom, projectID)
}

// ErrIndexBuilding is returned for a deletion asked for while the search index
// is being built: it would queue behind the build and could time out, leaving
// the summary tables behind.
var ErrIndexBuilding = errors.New("the search index is still being built, try again later")

// ErrLogsChanging is returned for a deletion asked for while an earlier change of the table runs.
var ErrLogsChanging = errors.New("an earlier change of the logs table is still running, try again later")

// ErrLogsStuck is ErrLogsChanging for a change that fails and may never end by itself.
var ErrLogsStuck = errors.New("an earlier change of the logs table is failing and stops deletions, see the server log")

// ErrMutationsUnreadable is returned for a deletion when running table changes cannot be inspected.
var ErrMutationsUnreadable = errors.New("cannot check whether changes to the logs table are running; grant SELECT ON system.mutations to the ClickHouse user")

// refuseWhileChanging returns busy while a change of the logs or a summary table with a command like only
// is unfinished, and ErrLogsStuck if any change has failed: then the operator has to act.
func (r *clickhouseLogRepo) refuseWhileChanging(ctx context.Context, only string, busy error) error {
	var database, table, id, command, reason string
	// The tables behind the summary views are named .inner_id.<uuid>.
	err := r.db.QueryRowContext(ctx, `SELECT database, table, mutation_id, command, latest_fail_reason FROM system.mutations
		WHERE database = currentDatabase() AND (table = 'logs' OR startsWith(table, '.inner_id.'))
			AND NOT is_done AND (command LIKE ? OR latest_fail_reason != '')
		ORDER BY latest_fail_reason = '', create_time LIMIT 1`, only).Scan(&database, &table, &id, &command, &reason)
	var exception *clickhouse.Exception
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case errors.As(err, &exception) && exception.Code == codeAccessDenied:
		log.Printf("cannot see whether a change of the logs table is running; "+
			"grant SELECT ON system.mutations to the ClickHouse user: %v", err)
		return ErrMutationsUnreadable
	case err != nil:
		return fmt.Errorf("read mutations: %w", err)
	case reason == "":
		return busy
	}
	log.Print(stuckMutationMessage(database, table, id, command, reason))
	return ErrLogsStuck
}

func stuckMutationMessage(database, table, id, command, reason string) string {
	extra := "A stopped change is not run again by itself: repeat a stopped erasure too"
	if strings.Contains(command, "MATERIALIZE INDEX idx_message_lower") {
		extra = "A stopped index build is not run again on restart: resume it with " +
			"ALTER TABLE logs MATERIALIZE INDEX idx_message_lower; repeat a stopped erasure too"
	}
	return fmt.Sprintf("a change of the table %s has failed and stops every deletion until it ends. Change: %s. Failure: %s. "+
		"Remove the cause of the failure, or stop the change in ClickHouse with "+
		"KILL MUTATION WHERE database = '%s' AND table = '%s' AND mutation_id = '%s'; then repeat the request. "+
		"%s",
		table, command, reason, database, table, id, extra)
}

// deleteAndRebuildSummaries deletes the entries matching where and reports how many. The summaries
// are recounted without them first, so after a recount error the entries are still there to find, and
// repeating the call corrects both.
func (r *clickhouseLogRepo) deleteAndRebuildSummaries(ctx context.Context, where string, args []any, prepare func(context.Context) error, finish func() error) (deleted int64, err error) {
	ctx, done := r.interruptible(ctx)
	defer done()
	defer func() {
		if errors.Is(err, context.Canceled) && r.stopping.Err() != nil {
			err = fmt.Errorf("the server's stop interrupted the deletion, repeat the request to finish it: %w", err)
		}
	}()

	if err := r.refuseWhileChanging(ctx, "%MATERIALIZE INDEX idx_message_lower%", ErrIndexBuilding); err != nil {
		return 0, err
	}

	r.insertMu.Lock()
	defer r.insertMu.Unlock()

	if !r.settled {
		if err := r.awaitRunningInserts(ctx); err != nil {
			return 0, fmt.Errorf("wait for running inserts: %w", err)
		}
	}

	// A deletion that outlived its request still selects from erasure_ids and changes the logs.
	if err := r.refuseWhileChanging(ctx, "%", ErrLogsChanging); err != nil {
		return 0, err
	}

	if prepare != nil {
		if err := prepare(ctx); err != nil {
			return 0, fmt.Errorf("find logs to delete: %w", err)
		}
	}

	deleted, err = r.deleteMatchingLogs(ctx, where, args)
	if err == nil && finish != nil {
		err = finish()
	}
	return deleted, err
}

func (r *clickhouseLogRepo) deleteMatchingLogs(ctx context.Context, where string, args []any) (int64, error) {
	var count int64
	if err := r.db.QueryRowContext(ctx, "SELECT count() FROM logs WHERE "+where, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count logs to delete: %w", err)
	}
	if count == 0 {
		return 0, nil
	}

	// Once the summaries are changed, detach from caller cancellation so a client disconnect
	// cannot leave summary tables out of sync with logs. Each statement has its own time limit:
	// with one for all of them, a large deletion would stop at the same place every time.
	mutCtx := context.WithoutCancel(ctx)

	if err := r.rebuildSummaryViews(mutCtx, where, args); err != nil {
		return 0, fmt.Errorf("rebuild summary tables: %w", err)
	}

	// Synchronous mutation so rows are gone before the call returns.
	//nolint:gosec // G202: where is one of two constant conditions, values are arguments
	if err := r.mutate(mutCtx, "ALTER TABLE logs DELETE WHERE "+where+" SETTINGS mutations_sync = 1", args...); err != nil {
		return 0, fmt.Errorf("delete logs: %w", err)
	}

	return count, nil
}

const mutationTimeout = 5 * time.Minute

func (r *clickhouseLogRepo) mutate(ctx context.Context, query string, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, mutationTimeout)
	defer cancel()
	// Again here: the statements of a deletion do not end with its request.
	ctx, done := r.interruptible(ctx)
	defer done()
	_, err := r.db.ExecContext(ctx, query, args...)
	return err
}

// interruptible returns ctx ending at InterruptDeletions too.
func (r *clickhouseLogRepo) interruptible(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	// AfterFunc cancels in its own goroutine, too late for a statement sent right away.
	if r.stopping.Err() != nil {
		cancel()
	}
	unregister := context.AfterFunc(r.stopping, cancel)
	return ctx, func() {
		unregister()
		cancel()
	}
}

// insertSelect is mutate for an insert: after an error the next call waits until it has ended.
func (r *clickhouseLogRepo) insertSelect(ctx context.Context, query string, args ...any) error {
	r.settled = false
	ctx = clickhouse.Context(ctx, clickhouse.WithQueryID(insertQueryPrefix+uuid.NewString()))
	if err := r.mutate(ctx, query, args...); err != nil {
		return err
	}
	r.settled = true
	return nil
}

// rebuildSummaryViews recounts the affected buckets of each summary view in one
// delete and one insert per view across all affected agents, leaving out entries matching where.
func (r *clickhouseLogRepo) rebuildSummaryViews(ctx context.Context, where string, args []any) error {
	// Recounts only refill existing monthly buckets, which can span the full retention period.
	insertCtx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_partitions_per_insert_block": 0}))
	without := " AND NOT (" + where + ")"
	doubleArgs := make([]any, 0, len(args)*2)
	doubleArgs = append(doubleArgs, args...)
	doubleArgs = append(doubleArgs, args...)

	if _, quoted, err := innerTableName(ctx, r.db, "logs_hourly_errors_mv"); err != nil {
		return err
	} else if quoted != "" {
		if err := r.mutate(ctx,
			fmt.Sprintf(`ALTER TABLE %s DELETE
				WHERE (agent_id, hour) IN (SELECT DISTINCT agent_id, toStartOfHour(timestamp) FROM logs WHERE %s)
				SETTINGS mutations_sync = 1`, quoted, where),
			args...,
		); err != nil {
			return fmt.Errorf("delete logs_hourly_errors_mv: %w", err)
		}
		if err := r.insertSelect(insertCtx,
			fmt.Sprintf(`INSERT INTO %s
				SELECT agent_id, type, level, toStartOfHour(timestamp) AS hour, count() AS count
				FROM logs
				WHERE (agent_id, toStartOfHour(timestamp)) IN (SELECT DISTINCT agent_id, toStartOfHour(timestamp) FROM logs WHERE %s)
				  AND level IN ('error', 'fatal', 'warning')%s
				GROUP BY agent_id, type, level, hour`, quoted, where, without),
			doubleArgs...,
		); err != nil {
			return fmt.Errorf("repopulate logs_hourly_errors_mv: %w", err)
		}
	}

	if _, quoted, err := innerTableName(ctx, r.db, "logs_daily_volume_mv"); err != nil {
		return err
	} else if quoted != "" {
		if err := r.mutate(ctx,
			fmt.Sprintf(`ALTER TABLE %s DELETE
				WHERE (agent_id, day) IN (SELECT DISTINCT agent_id, toDate(timestamp) FROM logs WHERE %s)
				SETTINGS mutations_sync = 1`, quoted, where),
			args...,
		); err != nil {
			return fmt.Errorf("delete logs_daily_volume_mv: %w", err)
		}
		if err := r.insertSelect(insertCtx,
			fmt.Sprintf(`INSERT INTO %s
				SELECT agent_id, type, toDate(timestamp) AS day,
				       count() AS total_count,
				       countIf(level = 'error') AS error_count,
				       countIf(level = 'fatal') AS fatal_count,
				       countIf(level = 'warning') AS warning_count
				FROM logs
				WHERE (agent_id, toDate(timestamp)) IN (SELECT DISTINCT agent_id, toDate(timestamp) FROM logs WHERE %s)%s
				GROUP BY agent_id, type, day`, quoted, where, without),
			doubleArgs...,
		); err != nil {
			return fmt.Errorf("repopulate logs_daily_volume_mv: %w", err)
		}
	}

	if _, quoted, err := innerTableName(ctx, r.db, "logs_http_stats_mv"); err != nil {
		return err
	} else if quoted != "" {
		if err := r.mutate(ctx,
			fmt.Sprintf(`ALTER TABLE %s DELETE
				WHERE (agent_id, hour) IN (SELECT DISTINCT agent_id, toStartOfHour(timestamp) FROM logs WHERE %s)
				SETTINGS mutations_sync = 1`, quoted, where),
			args...,
		); err != nil {
			return fmt.Errorf("delete logs_http_stats_mv: %w", err)
		}
		if err := r.insertSelect(insertCtx,
			fmt.Sprintf(`INSERT INTO %s
				SELECT agent_id, toStartOfHour(timestamp) AS hour, http_status, count() AS count
				FROM logs
				WHERE (agent_id, toStartOfHour(timestamp)) IN (SELECT DISTINCT agent_id, toStartOfHour(timestamp) FROM logs WHERE %s)
				  AND http_status > 0%s
				GROUP BY agent_id, hour, http_status`, quoted, where, without),
			doubleArgs...,
		); err != nil {
			return fmt.Errorf("repopulate logs_http_stats_mv: %w", err)
		}
	}

	return nil
}
