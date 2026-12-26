package users

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

// hookedStorage runs hook once, right after the handler has read a user.
type hookedStorage struct {
	storage.Storage
	hook func()
}

func (s *hookedStorage) Users() storage.UserRepository {
	return &hookedUsers{UserRepository: s.Storage.Users(), s: s}
}

type hookedUsers struct {
	storage.UserRepository
	s *hookedStorage
}

func (r *hookedUsers) GetByID(ctx context.Context, id string) (*models.User, error) {
	user, err := r.UserRepository.GetByID(ctx, id)
	if hook := r.s.hook; hook != nil {
		r.s.hook = nil
		hook()
	}
	return user, err
}

func TestUsers_ConcurrentChanges(t *testing.T) {
	const otherPassword = "OtherPassword123!"

	setRole := func(role models.Role) func(*testing.T, *usersTestEnv, *models.User) {
		return func(t *testing.T, env *usersTestEnv, u *models.User) {
			u.Role = role
			if _, err := env.store.Users().Update(context.Background(), u); err != nil {
				t.Fatal(err)
			}
		}
	}
	setPassword := func(t *testing.T, env *usersTestEnv, u *models.User) {
		hash, err := bcrypt.GenerateFromPassword([]byte(otherPassword), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.store.Users().UpdatePassword(context.Background(), u.ID, string(hash)); err != nil {
			t.Fatal(err)
		}
	}
	setEmail := func(t *testing.T, env *usersTestEnv, u *models.User) {
		u.Email = "moved@test.com"
		if _, err := env.store.Users().Update(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name         string
		targetRole   models.Role
		other        func(*testing.T, *usersTestEnv, *models.User)
		path         string
		asTarget     bool
		body         string
		wantStatus   int
		wantRole     models.Role
		wantEmail    string
		wantPassword string
	}{
		{
			name: "email change keeps a revoked role", targetRole: models.RoleAdmin,
			other: setRole(models.RoleViewer), path: "/users/u-target", body: `{"email":"new@test.com"}`,
			wantStatus: http.StatusOK, wantRole: models.RoleViewer, wantEmail: "new@test.com", wantPassword: "OldPassword123!",
		},
		{
			name: "role change keeps a new email", targetRole: models.RoleViewer,
			other: setEmail, path: "/users/u-target", body: `{"role":"operator"}`,
			wantStatus: http.StatusOK, wantRole: models.RoleOperator, wantEmail: "moved@test.com", wantPassword: "OldPassword123!",
		},
		{
			name: "password change loses to a reset", targetRole: models.RoleViewer,
			other: setPassword, path: "/users/me/password", asTarget: true,
			body:       `{"current_password":"OldPassword123!","new_password":"NewPassword123!"}`,
			wantStatus: http.StatusBadRequest, wantRole: models.RoleViewer, wantEmail: "target@test.com", wantPassword: otherPassword,
		},
		{
			name: "reset refused after a promotion", targetRole: models.RoleViewer,
			other: setRole(models.RoleAdmin), path: "/users/u-target/password", body: `{"password":"NewPassword123!"}`,
			wantStatus: http.StatusForbidden, wantRole: models.RoleAdmin, wantEmail: "target@test.com", wantPassword: "OldPassword123!",
		},
		{
			name: "reset wins over a password change", targetRole: models.RoleViewer,
			other: setPassword, path: "/users/u-target/password", body: `{"password":"NewPassword123!"}`,
			wantStatus: http.StatusNoContent, wantRole: models.RoleViewer, wantEmail: "target@test.com", wantPassword: "NewPassword123!",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newUsersTestEnv(t)
			admin := env.seedUser(t, "u-admin", "admin", "admin@test.com", "OldPassword123!", models.RoleAdmin)
			target := env.seedUser(t, "u-target", "target", "target@test.com", "OldPassword123!", tt.targetRole)

			other := *target
			env.handler.storage = &hookedStorage{Storage: env.store, hook: func() { tt.other(t, env, &other) }}

			caller := admin
			if tt.asTarget {
				caller = target
			}
			rec := env.do(http.MethodPut, tt.path, caller.ID, caller.Username, caller.Role, tt.body)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}

			got, err := env.store.Users().GetByID(context.Background(), target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Code == http.StatusOK && (!strings.Contains(rec.Body.String(), `"role":"`+string(tt.wantRole)+`"`) ||
				!strings.Contains(rec.Body.String(), `"email":"`+tt.wantEmail+`"`)) {
				t.Errorf("answer = %s, want %s and %s", rec.Body.String(), tt.wantRole, tt.wantEmail)
			}
			if got.Role != tt.wantRole || got.Email != tt.wantEmail {
				t.Errorf("role, email = %s, %s; want %s, %s", got.Role, got.Email, tt.wantRole, tt.wantEmail)
			}
			if bcrypt.CompareHashAndPassword([]byte(got.PasswordHash), []byte(tt.wantPassword)) != nil {
				t.Errorf("password is not %q", tt.wantPassword)
			}
		})
	}
}

func TestUpdate_UserDeletedMeanwhileIsNotFound(t *testing.T) {
	env := newUsersTestEnv(t)
	admin := env.seedUser(t, "u-admin", "admin", "admin@test.com", "OldPassword123!", models.RoleAdmin)
	target := env.seedUser(t, "u-target", "target", "target@test.com", "OldPassword123!", models.RoleViewer)
	env.handler.storage = &hookedStorage{Storage: env.store, hook: func() {
		if err := env.store.Users().Delete(context.Background(), target.ID); err != nil {
			t.Fatal(err)
		}
	}}
	rec := env.do(http.MethodPut, "/users/u-target", admin.ID, admin.Username, admin.Role, `{"email":"new@test.com"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404; body: %s", rec.Code, rec.Body.String())
	}
}
