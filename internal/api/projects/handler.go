package projects

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// Response helpers (same pattern as alerts)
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
	errCodeForbidden        = "FORBIDDEN"
	errCodeInternalError    = "INTERNAL_ERROR"
	errCodeTimeout          = "TIMEOUT"
)

// countTimeout keeps a storage that stopped answering from holding the delete window.
const countTimeout = 30 * time.Second

// Error codes of LogCount when log storage is missing or down.
const (
	ErrCodeLogStorageNotConfigured = "LOG_STORAGE_NOT_CONFIGURED"
	ErrCodeLogStorageUnavailable   = "LOG_STORAGE_UNAVAILABLE"
)

func jsonError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(errorResponse{Error: errorBody{Code: code, Message: message}}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func jsonOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(dataResponse{Data: data}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func jsonCreated(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(dataResponse{Data: data}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func jsonNoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// Response types
type ProjectResponse struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type ProjectUserResponse struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Role     string `json:"role"`
}

type Handler struct {
	storage    storage.Storage
	logStorage storage.LogStorage
}

func NewHandler(store storage.Storage) *Handler {
	return &Handler{storage: store}
}

func NewHandlerWithLogStorage(store storage.Storage, logStore storage.LogStorage) *Handler {
	return &Handler{storage: store, logStorage: logStore}
}

// Request types
type CreateRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type UpdateRequest struct {
	Name        string  `json:"name,omitempty"`
	Description *string `json:"description,omitempty"` // nil keeps it, "" empties it
}

type AddUserRequest struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

// List returns all projects.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	role := middleware.GetRole(ctx)
	userID := middleware.GetUserID(ctx)

	var projects []*models.Project
	var err error

	if role == models.RoleAdmin {
		projects, err = h.storage.Projects().List(ctx)
	} else {
		projects, err = h.storage.Projects().GetProjectsForUser(ctx, userID)
	}

	if err != nil {
		log.Printf("list projects error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	resp := make([]*ProjectResponse, len(projects))
	for i, p := range projects {
		resp[i] = projectToResponse(p)
	}
	jsonOK(w, resp)
}

// Create creates a new project (admin only).
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid request body")
		return
	}

	if err := ValidateName(req.Name); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeValidationFailed, err.Error())
		return
	}

	ctx := r.Context()

	// Check name uniqueness
	existing, err := h.storage.Projects().GetByName(ctx, req.Name)
	if err != nil {
		log.Printf("create project error: check name: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if existing != nil {
		jsonError(w, http.StatusConflict, errCodeConflict, "project name already exists")
		return
	}

	now := time.Now()
	project := &models.Project{
		ID:          uuid.New().String(),
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(req.Description),
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := h.storage.Projects().Create(ctx, project); err != nil {
		log.Printf("create project error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	log.Printf("project created: %s (%s)", project.Name, project.ID)
	jsonCreated(w, projectToResponse(project))
}

// GetByID returns a project by ID.
func (h *Handler) GetByID(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	ctx := r.Context()
	userID := middleware.GetUserID(ctx)
	role := middleware.GetRole(ctx)

	access, err := middleware.GetProjectAccess(ctx, userID, role, h.storage)
	if err != nil {
		log.Printf("get project error: get access: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if !access.CanAccessProject(id) {
		jsonError(w, http.StatusForbidden, errCodeForbidden, "no access to project")
		return
	}

	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("get project error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	jsonOK(w, projectToResponse(project))
}

// Update updates a project (admin only).
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	var req UpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("update project error: get: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	var name string
	var description *string
	if req.Name != "" {
		if err := ValidateName(req.Name); err != nil {
			jsonError(w, http.StatusBadRequest, errCodeValidationFailed, err.Error())
			return
		}
		// Check uniqueness
		existing, err := h.storage.Projects().GetByName(ctx, req.Name)
		if err != nil {
			log.Printf("update project error: check name: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		if existing != nil && existing.ID != id {
			jsonError(w, http.StatusConflict, errCodeConflict, "project name already exists")
			return
		}
		name = strings.TrimSpace(req.Name)
	}
	if req.Description != nil {
		trimmed := strings.TrimSpace(*req.Description)
		description = &trimmed
	}

	if err := h.storage.Projects().UpdateFields(ctx, id, name, description, time.Now()); err != nil {
		log.Printf("update project error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	// Answer with what is stored: another request may have changed the other field.
	project, err = h.storage.Projects().GetByID(ctx, id)
	if err != nil || project == nil {
		log.Printf("update project error: read back: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	log.Printf("project updated: %s (%s)", project.Name, project.ID)
	jsonOK(w, projectToResponse(project))
}

// Delete deletes a project (admin only).
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	ctx := r.Context()
	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("delete project error: get: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	if h.logStorage != nil {
		deleted, err := h.logStorage.Logs().DeleteByProject(ctx, id)
		if err != nil {
			log.Printf("delete logs of project %s error: %v", id, err)
			deleteLogsError(w, err)
			return
		}
		log.Printf("deleted %d logs for project %s (%s)", deleted, project.Name, project.ID)
	}

	// The logs are gone: the record follows even if the client has stopped waiting.
	if err := h.storage.Projects().Delete(context.WithoutCancel(ctx), id); err != nil {
		log.Printf("delete project error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	log.Printf("project deleted: %s (%s)", project.Name, project.ID)
	jsonNoContent(w)
}

// deleteLogsError answers a failed deletion of a project's logs.
func deleteLogsError(w http.ResponseWriter, err error) {
	// Refused before it started: nothing is deleted.
	for _, refused := range []error{storage.ErrIndexBuilding, storage.ErrLogsChanging, storage.ErrLogsStuck, storage.ErrMutationsUnreadable} {
		if errors.Is(err, refused) {
			jsonError(w, http.StatusServiceUnavailable, ErrCodeLogStorageUnavailable, refused.Error())
			return
		}
	}
	jsonError(w, http.StatusInternalServerError, errCodeInternalError, deleteLogsFailure)
}

const deleteLogsFailure = "failed to delete project logs, some may be deleted already and summary counts may be too low; repeat the request to finish; see the server log"

// LogCountResponse reports how many logs belong to a project.
type LogCountResponse struct {
	ProjectID string `json:"project_id"`
	Count     int64  `json:"count"`
}

// EraseLogsRequest requests counting or deleting logs matching text within a project.
type EraseLogsRequest struct {
	Text    string `json:"text"`
	Confirm bool   `json:"confirm"`
}

// EraseLogsResponse reports the preview or result of erasing matching logs.
type EraseLogsResponse struct {
	ProjectID string `json:"project_id"`
	Text      string `json:"text"`
	Matching  int64  `json:"matching"`
	Deleted   int64  `json:"deleted"`
	Confirmed bool   `json:"confirmed"`
}

// LogCount returns the number of logs stored for a project (admin only).
func (h *Handler) LogCount(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	ctx := r.Context()
	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("project log count error: get: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	if h.logStorage == nil {
		jsonError(w, http.StatusServiceUnavailable, ErrCodeLogStorageNotConfigured, "log storage is not configured")
		return
	}
	countCtx, cancel := context.WithTimeout(ctx, countTimeout)
	defer cancel()
	count, err := h.logStorage.Logs().CountByProject(countCtx, id)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		log.Printf("project log count error: %v", err)
		if !storage.Reachable(ctx, h.logStorage) {
			jsonError(w, http.StatusServiceUnavailable, ErrCodeLogStorageUnavailable, "log storage cannot be reached, try again later")
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			jsonError(w, http.StatusGatewayTimeout, errCodeTimeout, "counting the log entries took too long, try again later")
			return
		}
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	jsonOK(w, &LogCountResponse{ProjectID: id, Count: count})
}

// EraseLogs previews or deletes logs matching a searched text within a project (admin only).
func (h *Handler) EraseLogs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	var req EraseLogsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid request body")
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		jsonError(w, http.StatusBadRequest, errCodeValidationFailed, "text is required")
		return
	}

	ctx := r.Context()
	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("erase project logs error: get: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if h.logStorage == nil {
		jsonError(w, http.StatusServiceUnavailable, errCodeInternalError, "log storage is not configured")
		return
	}
	// Logs kept after their project's record was deleted can still be erased.
	if project == nil {
		kept, err := h.logStorage.Logs().CountByProject(ctx, id)
		if err != nil {
			log.Printf("erase project logs error: count: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		if kept == 0 {
			jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
			return
		}
	}

	if !req.Confirm {
		count, err := h.logStorage.Logs().CountByProjectText(ctx, id, req.Text)
		if err != nil {
			log.Printf("erase project logs preview error: %v", err)
			jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
			return
		}
		jsonOK(w, &EraseLogsResponse{
			ProjectID: id,
			Text:      req.Text,
			Matching:  count,
			Confirmed: false,
		})
		return
	}

	deleted, err := h.logStorage.Logs().DeleteByProjectText(ctx, id, req.Text)
	if err != nil {
		log.Printf("erase logs of project %s error: %v", id, err)
		deleteLogsError(w, err)
		return
	}
	log.Printf("erased %d matching logs in project %s", deleted, id)
	jsonOK(w, &EraseLogsResponse{
		ProjectID: id,
		Text:      req.Text,
		Matching:  deleted,
		Deleted:   deleted,
		Confirmed: true,
	})
}

// GetUsers returns users in a project.
func (h *Handler) GetUsers(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	ctx := r.Context()
	userID := middleware.GetUserID(ctx)
	role := middleware.GetRole(ctx)

	access, err := middleware.GetProjectAccess(ctx, userID, role, h.storage)
	if err != nil {
		log.Printf("get project users error: get access: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if !access.CanAccessProject(id) {
		jsonError(w, http.StatusForbidden, errCodeForbidden, "no access to project")
		return
	}

	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("get project users error: get project: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	members, err := h.storage.Projects().GetProjectMembers(ctx, id)
	if err != nil {
		log.Printf("get project users error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	resp := make([]*ProjectUserResponse, len(members))
	for i, m := range members {
		resp[i] = &ProjectUserResponse{
			UserID:   m.UserID,
			Username: m.Username,
			Email:    m.Email,
			Role:     string(m.Role),
		}
	}
	jsonOK(w, resp)
}

// AddUser adds a user to a project (admin only).
func (h *Handler) AddUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id required")
		return
	}

	var req AddUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "invalid request body")
		return
	}
	if req.UserID == "" {
		jsonError(w, http.StatusBadRequest, errCodeValidationFailed, "user_id is required")
		return
	}

	role := models.RoleViewer
	if req.Role != "" {
		switch req.Role {
		case "admin", "operator", "viewer":
			role = models.Role(req.Role)
		default:
			jsonError(w, http.StatusBadRequest, errCodeValidationFailed, "role must be admin, operator, or viewer")
			return
		}
	}

	ctx := r.Context()

	// Verify project exists
	project, err := h.storage.Projects().GetByID(ctx, id)
	if err != nil {
		log.Printf("add user to project error: get project: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	// Verify user exists
	user, err := h.storage.Users().GetByID(ctx, req.UserID)
	if err != nil {
		log.Printf("add user to project error: get user: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if user == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "user not found")
		return
	}

	if err := h.storage.Projects().AddUser(ctx, id, req.UserID, role); err != nil {
		log.Printf("add user to project error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	log.Printf("user %s added to project %s with role %s", req.UserID, id, role)
	jsonNoContent(w)
}

// RemoveUser removes a user from a project (admin only).
func (h *Handler) RemoveUser(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	userID := chi.URLParam(r, "userId")
	if projectID == "" || userID == "" {
		jsonError(w, http.StatusBadRequest, errCodeBadRequest, "project id and user id required")
		return
	}

	ctx := r.Context()

	// Verify project exists
	project, err := h.storage.Projects().GetByID(ctx, projectID)
	if err != nil {
		log.Printf("remove user from project error: get project: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}
	if project == nil {
		jsonError(w, http.StatusNotFound, errCodeNotFound, "project not found")
		return
	}

	if err := h.storage.Projects().RemoveUser(ctx, projectID, userID); err != nil {
		log.Printf("remove user from project error: %v", err)
		jsonError(w, http.StatusInternalServerError, errCodeInternalError, "internal server error")
		return
	}

	log.Printf("user %s removed from project %s", userID, projectID)
	jsonNoContent(w)
}

func projectToResponse(p *models.Project) *ProjectResponse {
	return &ProjectResponse{
		ID:          p.ID,
		Name:        p.Name,
		Description: p.Description,
		CreatedAt:   p.CreatedAt.Format(time.RFC3339),
		UpdatedAt:   p.UpdatedAt.Format(time.RFC3339),
	}
}
