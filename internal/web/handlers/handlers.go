package handlers

import (
	"net/http"
	"time"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/api/middleware"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
	"github.com/good-yellow-bee/blazelog/internal/web/templates/pages"
	"github.com/gorilla/csrf"
	"golang.org/x/time/rate"
)

type Handler struct {
	storage        storage.Storage
	logStorage     storage.LogStorage
	sessions       *session.Store
	csrfKey        string
	lockoutTracker *auth.LockoutTracker
	exportLimiter  *rate.Limiter
	secureCookies  bool

	logFlushInterval time.Duration
}

// HandlerConfig contains configuration for the web handler.
type HandlerConfig struct {
	Storage          storage.Storage
	LogStorage       storage.LogStorage
	Sessions         *session.Store
	CSRFKey          string
	LockoutThreshold int
	LockoutDuration  time.Duration
	SecureCookies    bool
	LogFlushInterval time.Duration
}

func NewHandler(storage storage.Storage, logStorage storage.LogStorage, sessions *session.Store, csrfKey string) *Handler {
	return NewHandlerWithConfig(HandlerConfig{
		Storage:    storage,
		LogStorage: logStorage,
		Sessions:   sessions,
		CSRFKey:    csrfKey,
	})
}

// NewHandlerWithConfig creates a handler with full configuration.
func NewHandlerWithConfig(cfg HandlerConfig) *Handler {
	if cfg.Sessions == nil {
		cfg.Sessions = session.NewStore(24 * time.Hour)
	}
	if cfg.LockoutThreshold == 0 {
		cfg.LockoutThreshold = 5
	}
	if cfg.LockoutDuration == 0 {
		cfg.LockoutDuration = 30 * time.Minute
	}
	return &Handler{
		storage:        cfg.Storage,
		logStorage:     cfg.LogStorage,
		sessions:       cfg.Sessions,
		csrfKey:        cfg.CSRFKey,
		lockoutTracker: auth.NewLockoutTracker(cfg.LockoutThreshold, cfg.LockoutDuration),
		exportLimiter:  rate.NewLimiter(rate.Every(6*time.Second), 10),
		secureCookies:  cfg.SecureCookies,

		logFlushInterval: cfg.LogFlushInterval,
	}
}

// Helper to get session from context
type contextKey string

const SessionContextKey contextKey = "session"

// RenderMessage answers with a page that says only title and text.
func RenderMessage(w http.ResponseWriter, r *http.Request, status int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	pages.Message(GetSession(r), title, text, csrf.Token(r), middleware.GetCSPNonce(r.Context())).Render(r.Context(), w)
}

func GetSession(r *http.Request) *session.Session {
	if s, ok := r.Context().Value(SessionContextKey).(*session.Session); ok {
		return s
	}
	return nil
}
