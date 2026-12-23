// Package agents provides the API for registering log agents.
package agents

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// Response helpers (same pattern as projects)
type errorResponse struct {
	Error errorBody `json:"error"`
}
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type dataResponse struct {
	Data any `json:"data"`
}

const (
	errCodeBadRequest       = "BAD_REQUEST"
	errCodeValidationFailed = "VALIDATION_FAILED"
	errCodeNotFound         = "NOT_FOUND"
	errCodeConflict         = "CONFLICT"
	errCodeInternalError    = "INTERNAL_ERROR"
)

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func jsonError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorResponse{Error: errorBody{Code: code, Message: message}})
}

// storageError answers with what a storage error means for the caller.
func storageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrAgentNotFound):
		jsonError(w, http.StatusNotFound, errCodeNotFound, err.Error())
	case errors.Is(err, storage.ErrAgentExists):
		jsonError(w, http.StatusConflict, errCodeConflict, err.Error())
	case errors.Is(err, storage.ErrProjectNotFound):
		jsonError(w, http.StatusBadRequest, errCodeValidationFailed, err.Error())
	default:
		log.Printf("agents error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
	}
}

// AgentResponse is an agent as the API shows it, without its key.
type AgentResponse struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	ProjectIDs []string `json:"project_ids"`
	CreatedAt  string   `json:"created_at"`
	UpdatedAt  string   `json:"updated_at"`
}

// CreateResponse is a new agent with its key, which is shown only here.
type CreateResponse struct {
	AgentResponse
	Key string `json:"key"`
}

// KeyResponse is a renewed key, which is shown only here.
type KeyResponse struct {
	Key string `json:"key"`
}

// CreateRequest describes a new agent.
type CreateRequest struct {
	ID         string   `json:"id"` // optional, to keep the ID of an agent that already sends logs
	Name       string   `json:"name"`
	ProjectIDs []string `json:"project_ids"`
}

// ProjectsRequest replaces the projects of an agent.
type ProjectsRequest struct {
	ProjectIDs []string `json:"project_ids"`
}

// Handler serves the agent routes.
type Handler struct {
	agents storage.AgentRepository
}

// NewHandler creates a handler.
func NewHandler(agents storage.AgentRepository) *Handler {
	return &Handler{agents: agents}
}

// List returns all agents.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	agents, err := h.agents.List(r.Context())
	if err != nil {
		storageError(w, err)
		return
	}
	resp := make([]AgentResponse, len(agents))
	for i, a := range agents {
		resp[i] = toResponse(a)
	}
	writeJSON(w, http.StatusOK, dataResponse{Data: resp})
}

// Create registers an agent and returns its key.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid request body")
		return
	}
	agent, key, err := models.NewAgent(req.ID, req.Name, req.ProjectIDs)
	if err != nil {
		jsonError(w, http.StatusBadRequest, errCodeValidationFailed, err.Error())
		return
	}
	if err := h.agents.Create(r.Context(), agent); err != nil {
		storageError(w, err)
		return
	}
	log.Printf("agent created: %s (%s)", agent.Name, agent.ID)
	writeJSON(w, http.StatusCreated, dataResponse{Data: CreateResponse{AgentResponse: toResponse(agent), Key: key}})
}

// SetProjects replaces the projects of an agent.
func (h *Handler) SetProjects(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req ProjectsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid request body")
		return
	}
	if len(req.ProjectIDs) == 0 {
		jsonError(w, http.StatusBadRequest, errCodeValidationFailed, "at least one project is required")
		return
	}
	if err := h.agents.SetProjects(r.Context(), id, req.ProjectIDs); err != nil {
		storageError(w, err)
		return
	}
	log.Printf("agent projects changed: %s", id)
	w.WriteHeader(http.StatusNoContent)
}

// RenewKey gives an agent a new key; the old one no longer works.
func (h *Handler) RenewKey(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	key := models.NewAgentKey()
	if err := h.agents.SetKeyHash(r.Context(), id, models.HashAgentKey(key)); err != nil {
		storageError(w, err)
		return
	}
	log.Printf("agent key renewed: %s", id)
	writeJSON(w, http.StatusOK, dataResponse{Data: KeyResponse{Key: key}})
}

// Delete removes an agent. The entries it stored stay.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.agents.Delete(r.Context(), id); err != nil {
		storageError(w, err)
		return
	}
	log.Printf("agent removed: %s", id)
	w.WriteHeader(http.StatusNoContent)
}

func toResponse(a *models.Agent) AgentResponse {
	return AgentResponse{
		ID:         a.ID,
		Name:       a.Name,
		ProjectIDs: append([]string{}, a.ProjectIDs...),
		CreatedAt:  a.CreatedAt.Format(time.RFC3339),
		UpdatedAt:  a.UpdatedAt.Format(time.RFC3339),
	}
}
