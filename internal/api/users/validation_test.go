package users

import (
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

func TestValidateUsername(t *testing.T) {
	tests := []struct {
		name     string
		username string
		wantErr  bool
	}{
		{"valid simple", "alice", false},
		{"valid with numbers and symbols", "user_01-test", false},
		{"valid min length 3", "abc", false},
		{"valid max length 32", "a" + strings.Repeat("b", 31), false},
		{"empty", "", true},
		{"whitespace only", "   ", true},
		{"too short", "ab", true},
		{"too long", "a" + strings.Repeat("b", 32), true},
		{"starts with number", "1alice", true},
		{"invalid char", "alice@home", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateUsername(tt.username)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateUsername(%q) err = %v, wantErr %v", tt.username, err, tt.wantErr)
			}
			if err != nil && err.Error() == "" {
				t.Error("expected non-empty error message")
			}
		})
	}
}

func TestValidateEmail(t *testing.T) {
	tests := []struct {
		name    string
		email   string
		wantErr bool
	}{
		{"valid", "alice@example.com", false},
		{"valid with plus and subdomain", "alice+tag@sub.example.co", false},
		{"empty", "", true},
		{"whitespace only", "   ", true},
		{"missing at", "alice.example.com", true},
		{"missing tld", "alice@localhost", true},
		{"too long", strings.Repeat("a", 250) + "@b.com", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEmail(tt.email)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateEmail(%q) err = %v, wantErr %v", tt.email, err, tt.wantErr)
			}
		})
	}
}

func TestValidateRole(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    models.Role
		wantErr bool
	}{
		{"admin", "admin", models.RoleAdmin, false},
		{"operator uppercase", " OPERATOR ", models.RoleOperator, false},
		{"viewer", "viewer", models.RoleViewer, false},
		{"invalid", "superuser", "", true},
		{"empty", "", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateRole(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateRole(%q) err = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("ValidateRole(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
