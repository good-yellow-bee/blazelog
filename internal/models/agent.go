package models

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// maxAgentTextLen is the most bytes an agent's ID or name may have.
const maxAgentTextLen = 128

// Agent is a log collector that may store entries in its projects. It proves who
// it is with a key, of which only the hash is kept.
type Agent struct {
	ID         string
	Name       string
	KeyHash    string
	ProjectIDs []string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// NewAgent creates an agent and returns it with its key. An empty id gets a new one.
func NewAgent(id, name string, projectIDs []string) (*Agent, string, error) {
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	if name == "" {
		return nil, "", errors.New("name is required")
	}
	if len(name) > maxAgentTextLen || len(id) > maxAgentTextLen {
		return nil, "", fmt.Errorf("name and id must be %d characters or less", maxAgentTextLen)
	}
	if len(projectIDs) == 0 {
		return nil, "", errors.New("at least one project is required")
	}
	if id == "" {
		id = uuid.NewString()
	}
	key := NewAgentKey()
	now := time.Now()
	return &Agent{
		ID:         id,
		Name:       name,
		KeyHash:    HashAgentKey(key),
		ProjectIDs: projectIDs,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, key, nil
}

// NewAgentKey returns a new random key.
func NewAgentKey() string {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	return "blza_" + hex.EncodeToString(key)
}

// HashAgentKey returns the hash a key is stored and found by. The key is random
// and long, so it needs no salt and no slow hash.
func HashAgentKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// ResolveProject returns the project that entries sent for the requested one are
// stored in. An agent with one project need not name it.
func (a *Agent) ResolveProject(requested string) (string, error) {
	if requested != "" {
		if slices.Contains(a.ProjectIDs, requested) {
			return requested, nil
		}
		return "", fmt.Errorf("project %q is not one of the projects of agent %q", requested, a.Name)
	}
	switch len(a.ProjectIDs) {
	case 0:
		return "", fmt.Errorf("agent %q has no project", a.Name)
	case 1:
		return a.ProjectIDs[0], nil
	default:
		return "", fmt.Errorf("agent %q has %d projects: project_id is required for each source", a.Name, len(a.ProjectIDs))
	}
}
