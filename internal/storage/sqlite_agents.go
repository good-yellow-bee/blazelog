package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

var (
	// ErrAgentNotFound means that no agent has the ID.
	ErrAgentNotFound = errors.New("agent not found")
	// ErrAgentExists means that another agent has the name or ID.
	ErrAgentExists = errors.New("an agent with this name or ID already exists")
	// ErrProjectNotFound means that an agent was given a project that does not exist.
	ErrProjectNotFound = errors.New("project not found")
)

type sqliteAgentRepo struct {
	db *sql.DB
}

func (r *sqliteAgentRepo) Create(ctx context.Context, agent *models.Agent) error {
	return r.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO agents (id, name, key_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?)",
			agent.ID, agent.Name, agent.KeyHash, agent.CreatedAt, agent.UpdatedAt,
		)
		var sqliteErr sqlite3.Error
		if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
			return ErrAgentExists
		}
		if err != nil {
			return fmt.Errorf("insert agent: %w", err)
		}
		return insertAgentProjects(ctx, tx, agent.ID, agent.ProjectIDs)
	})
}

// SetProjects replaces the projects of an agent.
func (r *sqliteAgentRepo) SetProjects(ctx context.Context, id string, projectIDs []string) error {
	return r.inTx(ctx, func(tx *sql.Tx) error {
		if err := changeAgent(ctx, tx, "UPDATE agents SET updated_at = ? WHERE id = ?", time.Now(), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM agent_projects WHERE agent_id = ?", id); err != nil {
			return fmt.Errorf("remove projects of agent: %w", err)
		}
		return insertAgentProjects(ctx, tx, id, projectIDs)
	})
}

func (r *sqliteAgentRepo) SetKeyHash(ctx context.Context, id, keyHash string) error {
	return changeAgent(ctx, r.db, "UPDATE agents SET key_hash = ?, updated_at = ? WHERE id = ?", keyHash, time.Now(), id)
}

func (r *sqliteAgentRepo) Delete(ctx context.Context, id string) error {
	return changeAgent(ctx, r.db, "DELETE FROM agents WHERE id = ?", id)
}

// GetByKeyHash returns the agent with the key, or nil.
func (r *sqliteAgentRepo) GetByKeyHash(ctx context.Context, keyHash string) (*models.Agent, error) {
	return r.getOne(ctx, "WHERE a.key_hash = ?", keyHash)
}

// GetByID returns the agent, or nil.
func (r *sqliteAgentRepo) GetByID(ctx context.Context, id string) (*models.Agent, error) {
	return r.getOne(ctx, "WHERE a.id = ?", id)
}

// GetByName returns the agent, or nil.
func (r *sqliteAgentRepo) GetByName(ctx context.Context, name string) (*models.Agent, error) {
	return r.getOne(ctx, "WHERE a.name = ?", name)
}

func (r *sqliteAgentRepo) List(ctx context.Context) ([]*models.Agent, error) {
	return r.query(ctx, "")
}

func (r *sqliteAgentRepo) getOne(ctx context.Context, where, arg string) (*models.Agent, error) {
	agents, err := r.query(ctx, where, arg)
	if err != nil || len(agents) == 0 {
		return nil, err
	}
	return agents[0], nil
}

func (r *sqliteAgentRepo) query(ctx context.Context, where string, args ...any) ([]*models.Agent, error) {
	const selectAgents = `SELECT a.id, a.name, a.key_hash, a.created_at, a.updated_at, ap.project_id
		FROM agents a LEFT JOIN agent_projects ap ON ap.agent_id = a.id `
	rows, err := r.db.QueryContext(ctx, selectAgents+where+" ORDER BY a.name, ap.project_id", args...) //nolint:gosec // G202: where is one of the constants above
	if err != nil {
		return nil, fmt.Errorf("query agents: %w", err)
	}
	defer rows.Close()

	var agents []*models.Agent
	for rows.Next() {
		agent := &models.Agent{}
		var projectID sql.NullString
		if err := rows.Scan(&agent.ID, &agent.Name, &agent.KeyHash, &agent.CreatedAt, &agent.UpdatedAt, &projectID); err != nil {
			return nil, fmt.Errorf("scan agent: %w", err)
		}
		if n := len(agents); n > 0 && agents[n-1].ID == agent.ID {
			agent = agents[n-1]
		} else {
			agents = append(agents, agent)
		}
		if projectID.Valid {
			agent.ProjectIDs = append(agent.ProjectIDs, projectID.String)
		}
	}
	return agents, rows.Err()
}

func (r *sqliteAgentRepo) inTx(ctx context.Context, change func(*sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // fails after the commit, as it should
	if err := change(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func insertAgentProjects(ctx context.Context, tx *sql.Tx, agentID string, projectIDs []string) error {
	for _, projectID := range projectIDs {
		_, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO agent_projects (agent_id, project_id) VALUES (?, ?)", agentID, projectID)
		var sqliteErr sqlite3.Error
		if errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintForeignKey {
			return fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
		}
		if err != nil {
			return fmt.Errorf("add project to agent: %w", err)
		}
	}
	return nil
}

// changeAgent runs a statement on one agent.
func changeAgent(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, query string, args ...any) error {
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("change agent: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("change agent: %w", err)
	}
	if rows == 0 {
		return ErrAgentNotFound
	}
	return nil
}
