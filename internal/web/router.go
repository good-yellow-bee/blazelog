package web

import (
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/features"
	"github.com/good-yellow-bee/blazelog/internal/web/handlers"
	"github.com/good-yellow-bee/blazelog/internal/web/middleware"
	"github.com/gorilla/csrf"
)

// Routes returns the web UI routes; stream wraps the live log stream.
func (s *Server) Routes(stream ...func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()

	// Redirect trailing slashes (preserving query string)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.EscapedPath() // "%2F" at the end is no slash to drop
			if path != "/" && strings.HasSuffix(path, "/") {
				// One leading slash and escaped: "//host" or "/\host" would leave this server.
				newURL := "/" + strings.Trim(path, "/")
				if r.URL.RawQuery != "" {
					newURL += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, newURL, http.StatusMovedPermanently)
				return
			}
			next.ServeHTTP(w, r)
		})
	})

	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil && strings.ToLower(r.Header.Get("X-Forwarded-Proto")) != "https" {
				r = csrf.PlaintextHTTPRequest(r)
			}
			next.ServeHTTP(w, r)
		})
	})

	// Before the CSRF check, which reads the whole form.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, auth.MaxLoginBody)
			next.ServeHTTP(w, r)
		})
	})

	// CSRF protection options
	// Note: TrustedOrigins removed due to vulnerability GO-2025-3884
	csrfMiddleware := csrf.Protect(
		s.csrfKey,
		csrf.Secure(s.useSecureCookies),
		csrf.Path("/"),
		csrf.FieldName("csrf_token"), // Match the form field name
		csrf.ErrorHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Printf("form rejected: %v", csrf.FailureReason(r))
			handlers.RenderMessage(w, r, http.StatusForbidden, "The form has expired",
				"Go back, reload the page and try again.")
		})),
	)
	r.Use(csrfMiddleware)

	// Static files (no CSRF)
	r.Handle("/static/*", http.StripPrefix("/static/", s.StaticFS()))
	r.Get("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/favicon.ico", http.StatusMovedPermanently)
	})

	// Public routes
	r.Get("/login", s.handler.ShowLogin)
	r.Post("/login", s.handler.HandleLogin)
	// Outside RequireSession: logging out must not depend on the user lookup.
	r.Post("/logout", s.handler.HandleLogout)

	// Protected routes
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(s.sessions, s.storage))

		r.Get("/", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/dashboard", http.StatusFound)
		})
		r.Get("/dashboard", s.handler.ShowDashboard)
		r.Get("/dashboard/stats", s.handler.GetDashboardStats)
		// Log viewer routes
		r.Get("/logs", s.handler.ShowLogs)
		r.Get("/logs/data", s.handler.GetLogsData)
		r.Get("/logs/projects", s.handler.GetProjects)
		r.Get("/logs/export", s.handler.ExportLogs)
		r.With(stream...).Get("/logs/stream", s.handler.StreamLogs)
		r.Get("/logs/{id}/context", s.handler.Context)

		// Settings routes
		if features.Alerts {
			r.Get("/settings/alerts", s.handler.ShowAlerts)
		} else {
			r.Get("/settings/alerts", notAvailable("Alerts"))
		}

		// Admin-only settings
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireRole(s.sessions, "admin"))
			r.Get("/settings/projects", s.handler.ShowProjects)
			if features.SSHConnections {
				r.Get("/settings/connections", s.handler.ShowConnections)
			} else {
				r.Get("/settings/connections", notAvailable("SSH connections"))
			}
			r.Get("/settings/users", s.handler.ShowUsers)
		})
	})

	return r
}

// notAvailable answers that the page's function is not available.
func notAvailable(function string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handlers.RenderMessage(w, r, http.StatusNotFound, "Not available",
			function+" are not available in this version.")
	}
}
