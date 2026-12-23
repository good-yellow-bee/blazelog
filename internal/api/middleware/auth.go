package middleware

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/api/auth"
	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
	"github.com/good-yellow-bee/blazelog/internal/web/session"
)

// Context keys for storing user information.
type contextKey string

const (
	userIDKey       contextKey = "user_id"
	usernameKey     contextKey = "username"
	roleKey         contextKey = "role"
	claimsKey       contextKey = "claims"
	tokenVersionKey contextKey = "token_version"
)

// jsonUnauthorized writes an unauthorized error response.
func jsonUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    "UNAUTHORIZED",
			"message": "invalid or expired token",
		},
	}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// jsonInternalError writes an internal server error response.
func jsonInternalError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    "INTERNAL_ERROR",
			"message": "internal server error",
		},
	}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// jsonForbidden writes a forbidden error response.
func jsonForbidden(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    "FORBIDDEN",
			"message": "access denied",
		},
	}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// resolveJWTContext verifies the account in storage (when provided) and returns
// a request context populated with current user info. Returns (ctx, true) on
// success; on failure it writes the HTTP error response and returns (nil, false).
func resolveJWTContext(w http.ResponseWriter, r *http.Request, claims *auth.Claims, store storage.Storage) (context.Context, bool) {
	ctx := r.Context()
	username := claims.Username
	role := claims.Role
	if store != nil && store.Users() != nil {
		user, err := store.Users().GetByID(ctx, claims.UserID)
		if err != nil {
			log.Printf("JWT auth user lookup failed for %s: %v", claims.UserID, err)
			jsonInternalError(w)
			return nil, false
		}
		if user == nil || (user.TokenVersion > 0 && claims.TokenVersion != user.TokenVersion) {
			jsonUnauthorized(w)
			return nil, false
		}
		username = user.Username
		role = user.Role
	}
	ctx = context.WithValue(ctx, userIDKey, claims.UserID)
	ctx = context.WithValue(ctx, usernameKey, username)
	ctx = context.WithValue(ctx, roleKey, role)
	ctx = context.WithValue(ctx, claimsKey, claims)
	ctx = context.WithValue(ctx, tokenVersionKey, claims.TokenVersion)
	return ctx, true
}

// JWTAuth returns middleware that validates JWT tokens against current account state.
func JWTAuth(jwtService *auth.JWTService, store storage.Storage) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" {
				jsonUnauthorized(w)
				return
			}

			parts := strings.SplitN(authHeader, " ", 2)
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
				jsonUnauthorized(w)
				return
			}

			claims, err := jwtService.ValidateToken(parts[1])
			if err != nil {
				log.Printf("JWT auth failed for %s: %v", r.RemoteAddr, err)
				jsonUnauthorized(w)
				return
			}

			ctx, ok := resolveJWTContext(w, r, claims, store)
			if !ok {
				return
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// JWTOrSessionAuth returns middleware that validates JWT tokens or session cookies.
// This allows both API clients (using JWT) and web UI (using session) to access API endpoints.
func JWTOrSessionAuth(jwtService *auth.JWTService, sessions *session.Store, store storage.Storage) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Try JWT first
			authHeader := r.Header.Get("Authorization")
			if authHeader != "" {
				parts := strings.SplitN(authHeader, " ", 2)
				if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
					claims, err := jwtService.ValidateToken(parts[1])
					if err == nil {
						ctx, ok := resolveJWTContext(w, r, claims, store)
						if !ok {
							return
						}
						next.ServeHTTP(w, r.WithContext(ctx))
						return
					}
					log.Printf("JWT validation failed for %s: %v", r.RemoteAddr, err)
				}
			}

			// Try session cookie as fallback
			if sessions != nil {
				cookie, err := r.Cookie("session_id")
				if err == nil && cookie.Value != "" {
					sess, ok := sessions.Get(cookie.Value)
					if ok {
						ctx := r.Context()
						username := sess.Username
						role := models.Role(sess.Role)
						if store != nil && store.Users() != nil {
							user, lookupErr := store.Users().GetByID(ctx, sess.UserID)
							if lookupErr != nil {
								log.Printf("Session auth user lookup failed for %s: %v", sess.UserID, lookupErr)
								jsonInternalError(w)
								return
							}
							if user == nil || user.Role != role || (user.TokenVersion > 0 && sess.TokenVersion != user.TokenVersion) {
								sessions.Delete(cookie.Value)
								jsonUnauthorized(w)
								return
							}
							username = user.Username
							role = user.Role
						}
						ctx = context.WithValue(ctx, userIDKey, sess.UserID)
						ctx = context.WithValue(ctx, usernameKey, username)
						ctx = context.WithValue(ctx, roleKey, role)
						ctx = context.WithValue(ctx, tokenVersionKey, sess.TokenVersion)
						next.ServeHTTP(w, r.WithContext(ctx))
						return
					}
					cookiePreview := cookie.Value
					if len(cookiePreview) > 8 {
						cookiePreview = cookiePreview[:8] + "..."
					}
					log.Printf("Session not found or expired for %s: %s", r.RemoteAddr, cookiePreview)
				}
			}

			jsonUnauthorized(w)
		})
	}
}

// GetUserID returns the user ID from context.
func GetUserID(ctx context.Context) string {
	if v := ctx.Value(userIDKey); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// GetUsername returns the username from context.
func GetUsername(ctx context.Context) string {
	if v := ctx.Value(usernameKey); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// GetRole returns the user role from context.
func GetRole(ctx context.Context) models.Role {
	if v := ctx.Value(roleKey); v != nil {
		if r, ok := v.(models.Role); ok {
			return r
		}
	}
	return ""
}

// GetClaims returns the JWT claims from context.
func GetClaims(ctx context.Context) *auth.Claims {
	if v := ctx.Value(claimsKey); v != nil {
		if c, ok := v.(*auth.Claims); ok {
			return c
		}
	}
	return nil
}

// GetTokenVersion returns the account token version bound to the authenticated JWT or session.
func GetTokenVersion(ctx context.Context) int {
	if v := ctx.Value(tokenVersionKey); v != nil {
		if ver, ok := v.(int); ok {
			return ver
		}
	}
	return 0
}

// WithUserContext adds user info to context (for testing).
func WithUserContext(ctx context.Context, userID, username string, role models.Role) context.Context {
	ctx = context.WithValue(ctx, userIDKey, userID)
	ctx = context.WithValue(ctx, usernameKey, username)
	ctx = context.WithValue(ctx, roleKey, role)
	return ctx
}
