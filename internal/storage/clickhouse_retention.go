package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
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

type affectedAgentRange struct {
	agentID string
	minHour time.Time
	maxHour time.Time
	minDay  time.Time
	maxDay  time.Time
}

const textMatchClause = `(positionCaseInsensitiveUTF8(message, ?) > 0 OR ` +
	`positionCaseInsensitiveUTF8(raw, ?) > 0 OR ` +
	`positionCaseInsensitiveUTF8(uri, ?) > 0 OR ` +
	`positionCaseInsensitiveUTF8(fields, ?) > 0 OR ` +
	`positionCaseInsensitiveUTF8(labels, ?) > 0)`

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
	return r.deleteAndRebuildSummaries(ctx, "project_id = ?", []any{projectID})
}

// CountByProjectText returns the number of logs in projectID containing text in any text column.
func (r *clickhouseLogRepo) CountByProjectText(ctx context.Context, projectID, text string) (int64, error) {
	if projectID == "" {
		return 0, fmt.Errorf("project_id is required")
	}
	if strings.TrimSpace(text) == "" {
		return 0, fmt.Errorf("search text is required")
	}
	var count int64
	err := r.db.QueryRowContext(ctx,
		"SELECT count() FROM logs WHERE project_id = ? AND "+textMatchClause,
		projectID, text, text, text, text, text,
	).Scan(&count)
	if err != nil {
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
	return r.deleteAndRebuildSummaries(ctx, "project_id = ? AND "+textMatchClause, []any{projectID, text, text, text, text, text})
}

// ErrIndexBuilding is returned for a deletion asked for while the search index
// is being built: it would queue behind the build and could time out, leaving
// the summary tables behind.
var ErrIndexBuilding = errors.New("the search index is still being built, try again later")

func (r *clickhouseLogRepo) deleteAndRebuildSummaries(ctx context.Context, where string, args []any) (int64, error) {
	var building uint64
	err := r.db.QueryRowContext(ctx, `SELECT count() FROM system.mutations
		WHERE database = currentDatabase() AND table = 'logs' AND NOT is_done
		AND command LIKE '%MATERIALIZE INDEX idx_message_lower%'`).Scan(&building)
	var exception *clickhouse.Exception
	if errors.As(err, &exception) && exception.Code == codeAccessDenied {
		log.Printf("warning: cannot see whether the search index is being built; "+
			"grant SELECT ON system.mutations to the ClickHouse user: %v", err)
	} else if err != nil {
		return 0, fmt.Errorf("read mutations: %w", err)
	}
	if building > 0 {
		return 0, ErrIndexBuilding
	}

	r.insertMu.Lock()
	defer r.insertMu.Unlock()

	if !r.settled {
		if err := r.awaitRunningInserts(ctx); err != nil {
			return 0, fmt.Errorf("wait for running inserts: %w", err)
		}
	}

	var count int64
	if err := r.db.QueryRowContext(ctx, "SELECT count() FROM logs WHERE "+where, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count logs to delete: %w", err)
	}
	if count == 0 {
		return 0, nil
	}

	// Capture affected (agent_id, hour/day) ranges before deleting from logs.
	ranges, err := r.affectedRanges(ctx, where, args)
	if err != nil {
		return 0, fmt.Errorf("find affected summary ranges: %w", err)
	}

	// Once deletion starts, detach from caller cancellation so a client disconnect
	// cannot leave summary tables out of sync with logs.
	mutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()

	// Synchronous mutation so rows are gone before the call returns.
	//nolint:gosec // G202: where is one of two constant conditions, values are arguments
	if _, err := r.db.ExecContext(mutCtx, "ALTER TABLE logs DELETE WHERE "+where+" SETTINGS mutations_sync = 1", args...); err != nil {
		return 0, fmt.Errorf("delete logs: %w", err)
	}

	if err := r.rebuildSummaryViews(mutCtx, ranges); err != nil {
		return count, fmt.Errorf("rebuild summary tables: %w", err)
	}

	return count, nil
}

func (r *clickhouseLogRepo) affectedRanges(ctx context.Context, where string, args []any) ([]affectedAgentRange, error) {
	//nolint:gosec // G202: where is one of two constant conditions, values are arguments
	rows, err := r.db.QueryContext(ctx,
		`SELECT agent_id,
		        min(toStartOfHour(timestamp)),
		        max(toStartOfHour(timestamp)),
		        min(toDate(timestamp)),
		        max(toDate(timestamp))
		 FROM logs WHERE `+where+` GROUP BY agent_id`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []affectedAgentRange
	for rows.Next() {
		var ar affectedAgentRange
		if err := rows.Scan(&ar.agentID, &ar.minHour, &ar.maxHour, &ar.minDay, &ar.maxDay); err != nil {
			return nil, err
		}
		out = append(out, ar)
	}
	return out, rows.Err()
}

func (r *clickhouseLogRepo) rebuildSummaryViews(ctx context.Context, ranges []affectedAgentRange) error {
	if len(ranges) == 0 {
		return nil
	}

	if _, quoted, err := innerTableName(ctx, r.db, "logs_hourly_errors_mv"); err != nil {
		return err
	} else if quoted != "" {
		for _, ar := range ranges {
			if _, err := r.db.ExecContext(ctx,
				fmt.Sprintf("ALTER TABLE %s DELETE WHERE agent_id = ? AND hour >= ? AND hour <= ? SETTINGS mutations_sync = 1", quoted),
				ar.agentID, ar.minHour, ar.maxHour,
			); err != nil {
				return fmt.Errorf("delete logs_hourly_errors_mv: %w", err)
			}
			if _, err := r.db.ExecContext(ctx,
				fmt.Sprintf(`INSERT INTO %s
					SELECT agent_id, type, level, toStartOfHour(timestamp) AS hour, count() AS count
					FROM logs
					WHERE agent_id = ? AND toStartOfHour(timestamp) >= ? AND toStartOfHour(timestamp) <= ?
					  AND level IN ('error', 'fatal', 'warning')
					GROUP BY agent_id, type, level, hour`, quoted),
				ar.agentID, ar.minHour, ar.maxHour,
			); err != nil {
				return fmt.Errorf("repopulate logs_hourly_errors_mv: %w", err)
			}
		}
	}

	if _, quoted, err := innerTableName(ctx, r.db, "logs_daily_volume_mv"); err != nil {
		return err
	} else if quoted != "" {
		for _, ar := range ranges {
			if _, err := r.db.ExecContext(ctx,
				fmt.Sprintf("ALTER TABLE %s DELETE WHERE agent_id = ? AND day >= ? AND day <= ? SETTINGS mutations_sync = 1", quoted),
				ar.agentID, ar.minDay, ar.maxDay,
			); err != nil {
				return fmt.Errorf("delete logs_daily_volume_mv: %w", err)
			}
			if _, err := r.db.ExecContext(ctx,
				fmt.Sprintf(`INSERT INTO %s
					SELECT agent_id, type, toDate(timestamp) AS day,
					       count() AS total_count,
					       countIf(level = 'error') AS error_count,
					       countIf(level = 'fatal') AS fatal_count,
					       countIf(level = 'warning') AS warning_count
					FROM logs
					WHERE agent_id = ? AND toDate(timestamp) >= ? AND toDate(timestamp) <= ?
					GROUP BY agent_id, type, day`, quoted),
				ar.agentID, ar.minDay, ar.maxDay,
			); err != nil {
				return fmt.Errorf("repopulate logs_daily_volume_mv: %w", err)
			}
		}
	}

	if _, quoted, err := innerTableName(ctx, r.db, "logs_http_stats_mv"); err != nil {
		return err
	} else if quoted != "" {
		for _, ar := range ranges {
			if _, err := r.db.ExecContext(ctx,
				fmt.Sprintf("ALTER TABLE %s DELETE WHERE agent_id = ? AND hour >= ? AND hour <= ? SETTINGS mutations_sync = 1", quoted),
				ar.agentID, ar.minHour, ar.maxHour,
			); err != nil {
				return fmt.Errorf("delete logs_http_stats_mv: %w", err)
			}
			if _, err := r.db.ExecContext(ctx,
				fmt.Sprintf(`INSERT INTO %s
					SELECT agent_id, toStartOfHour(timestamp) AS hour, http_status, count() AS count
					FROM logs
					WHERE agent_id = ? AND toStartOfHour(timestamp) >= ? AND toStartOfHour(timestamp) <= ?
					  AND http_status > 0
					GROUP BY agent_id, hour, http_status`, quoted),
				ar.agentID, ar.minHour, ar.maxHour,
			); err != nil {
				return fmt.Errorf("repopulate logs_http_stats_mv: %w", err)
			}
		}
	}

	return nil
}
