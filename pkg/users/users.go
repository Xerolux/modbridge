// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package users

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"modbridge/pkg/auth"
	"modbridge/pkg/database"
	"modbridge/pkg/rbac"
)

type Manager struct {
	db *database.DB
}

func NewManager(db *database.DB) *Manager {
	return &Manager{db: db}
}

type CreateUserRequest struct {
	Username           string `json:"username"`
	FullName           string `json:"full_name"`
	Email              string `json:"email"`
	Password           string `json:"password"`
	Role               string `json:"role"`
	Enabled            bool   `json:"enabled"`
	AutoDeactivateDays int    `json:"auto_deactivate_days"`
	MustChangePassword bool   `json:"must_change_password"`
	Description        string `json:"description"`
}

type UpdateUserRequest struct {
	Username           *string `json:"username"`
	FullName           *string `json:"full_name"`
	Email              *string `json:"email"`
	Role               *string `json:"role"`
	Enabled            *bool   `json:"enabled"`
	AutoDeactivateDays *int    `json:"auto_deactivate_days"`
	ExpiresAt          *string `json:"expires_at"`
	Password           *string `json:"password,omitempty"`
	MustChangePassword *bool   `json:"must_change_password"`
	Description        *string `json:"description"`
}

func (m *Manager) CreateUser(req *CreateUserRequest, createdBy string) (*database.User, error) {
	req.Username = strings.TrimSpace(req.Username)
	req.FullName = strings.TrimSpace(req.FullName)
	req.Email = strings.TrimSpace(req.Email)
	req.Description = strings.TrimSpace(req.Description)

	if req.Username == "" {
		return nil, errors.New("username is required")
	}
	if req.FullName == "" {
		return nil, errors.New("full name is required")
	}
	if req.Email == "" {
		return nil, errors.New("email is required")
	}
	if req.Password == "" {
		return nil, errors.New("password is required")
	}

	existing, _ := m.db.GetUserByUsername(req.Username)
	if existing != nil {
		return nil, errors.New("username already exists")
	}

	// Store the canonical role: permissions are keyed by it, so aliases such as
	// "operator" or mixed-case input would otherwise leave the user without any.
	role, err := rbac.ParseRole(req.Role)
	if err != nil {
		return nil, err
	}

	passwordHash, err := auth.HashPassword(req.Password)
	if err != nil {
		return nil, err
	}

	id, _ := generateID()

	var expiresAt *time.Time
	if req.AutoDeactivateDays > 0 {
		t := time.Now().AddDate(0, 0, req.AutoDeactivateDays)
		expiresAt = &t
	}

	user := &database.User{
		ID:                 id,
		Username:           req.Username,
		FullName:           req.FullName,
		Email:              req.Email,
		PasswordHash:       passwordHash,
		Role:               string(role),
		Enabled:            req.Enabled,
		AutoDeactivateDays: req.AutoDeactivateDays,
		ExpiresAt:          expiresAt,
		MustChangePassword: req.MustChangePassword,
		CreatedBy:          createdBy,
		Description:        req.Description,
	}

	err = m.db.CreateUser(user)
	if err != nil {
		return nil, err
	}

	return user, nil
}

// dummyPasswordHash is a fixed bcrypt hash (cost 14, matching auth.HashPassword)
// compared against when no usable account exists. Running the comparison anyway
// keeps the cost of a failed login constant, so response timing does not reveal
// which usernames are registered.
const dummyPasswordHash = "$2a$14$giT/cogf1hqIOGMhZLRNuuVMHe.pZ170oCjwLIZMl4m.HqZ7MJLIK"

// errInvalidCredentials is the single error every failed authentication returns
// so callers cannot tell an unknown user from a disabled, expired, or
// wrong-password one.
var errInvalidCredentials = errors.New("invalid credentials")

// AuthenticateUser verifies a username/password pair and returns the user on
// success. Every failure returns errInvalidCredentials after a bcrypt
// comparison has been performed, regardless of the reason.
func (m *Manager) AuthenticateUser(username, password string) (*database.User, error) {
	user, err := m.db.GetUserByUsername(username)
	if err != nil {
		return nil, err
	}

	usable := user != nil && user.Enabled

	if user != nil && user.ExpiresAt != nil && time.Now().After(*user.ExpiresAt) {
		usable = false
		if user.Enabled {
			user.Enabled = false
			if err := m.db.UpdateUser(user); err != nil {
				return nil, fmt.Errorf("failed to disable expired user: %w", err)
			}
		}
	}

	hash := dummyPasswordHash
	if user != nil && user.PasswordHash != "" {
		hash = user.PasswordHash
	}
	passwordOK := auth.CheckPasswordHash(password, hash)

	if !usable || !passwordOK {
		return nil, errInvalidCredentials
	}

	if err := m.db.UpdateUserLastLogin(user.ID); err != nil {
		return nil, fmt.Errorf("failed to update last login: %w", err)
	}

	return user, nil
}

func (m *Manager) GetAllUsers() ([]*database.User, error) {
	return m.db.GetAllUsers()
}

func (m *Manager) GetUser(id string) (*database.User, error) {
	if id == "" {
		return nil, errors.New("user id is required")
	}
	return m.db.GetUser(id)
}

func (m *Manager) UpdateUser(id string, req *UpdateUserRequest) error {
	user, err := m.db.GetUser(id)
	if err != nil {
		return err
	}
	if user == nil {
		return errors.New("user not found")
	}

	// Capture admin state before applying updates so we can enforce that the
	// last enabled administrator cannot be removed or disabled (lockout guard).
	wasEnabledAdmin := user.Enabled && user.Role == string(rbac.RoleAdmin)

	if req.Username != nil {
		trimmedUsername := strings.TrimSpace(*req.Username)
		if trimmedUsername == "" {
			return errors.New("username is required")
		}
		if trimmedUsername != user.Username {
			existing, err := m.db.GetUserByUsername(trimmedUsername)
			if err != nil {
				return err
			}
			if existing != nil && existing.ID != id {
				return errors.New("username already exists")
			}
		}
		user.Username = trimmedUsername
	}

	if req.FullName != nil {
		trimmedFullName := strings.TrimSpace(*req.FullName)
		if trimmedFullName == "" {
			return errors.New("full name is required")
		}
		user.FullName = trimmedFullName
	}

	if req.Email != nil {
		trimmedEmail := strings.TrimSpace(*req.Email)
		if trimmedEmail == "" {
			return errors.New("email is required")
		}
		user.Email = trimmedEmail
	}

	if req.Role != nil {
		role, err := rbac.ParseRole(*req.Role)
		if err != nil {
			return err
		}
		user.Role = string(role)
	}

	if req.Enabled != nil {
		user.Enabled = *req.Enabled
	}

	if req.AutoDeactivateDays != nil {
		user.AutoDeactivateDays = *req.AutoDeactivateDays
	}

	if req.Description != nil {
		user.Description = strings.TrimSpace(*req.Description)
	}

	if req.ExpiresAt != nil {
		expiresAtValue := strings.TrimSpace(*req.ExpiresAt)
		if expiresAtValue != "" {
			t, err := time.Parse(time.RFC3339, expiresAtValue)
			if err != nil {
				return errors.New("invalid expires_at format, use RFC3339")
			}
			user.ExpiresAt = &t
		} else if req.AutoDeactivateDays != nil {
			if *req.AutoDeactivateDays > 0 {
				t := time.Now().AddDate(0, 0, *req.AutoDeactivateDays)
				user.ExpiresAt = &t
			} else {
				user.ExpiresAt = nil
			}
		}
	} else if req.AutoDeactivateDays != nil {
		if *req.AutoDeactivateDays > 0 {
			t := time.Now().AddDate(0, 0, *req.AutoDeactivateDays)
			user.ExpiresAt = &t
		} else {
			user.ExpiresAt = nil
		}
	}

	passwordChanged := false
	if req.Password != nil && strings.TrimSpace(*req.Password) != "" {
		hash, err := auth.HashPassword(*req.Password)
		if err != nil {
			return err
		}
		user.PasswordHash = hash
		// Administrator-issued credentials are temporary by definition.
		user.MustChangePassword = true
		passwordChanged = true
	}

	if req.MustChangePassword != nil && !passwordChanged {
		user.MustChangePassword = *req.MustChangePassword
	}

	// Lockout guard: never let the last enabled admin be demoted or disabled.
	willBeEnabledAdmin := user.Enabled && user.Role == string(rbac.RoleAdmin)
	if wasEnabledAdmin && !willBeEnabledAdmin {
		count, err := m.CountEnabledAdmins()
		if err != nil {
			return err
		}
		if count <= 1 {
			return errors.New("cannot remove or disable the last administrator")
		}
	}

	return m.db.UpdateUser(user)
}

func (m *Manager) DeleteUser(id string) error {
	user, err := m.db.GetUser(id)
	if err != nil {
		return err
	}
	if user == nil {
		return errors.New("user not found")
	}

	// Lockout guard: never delete the last enabled admin.
	if user.Enabled && user.Role == string(rbac.RoleAdmin) {
		count, err := m.CountEnabledAdmins()
		if err != nil {
			return err
		}
		if count <= 1 {
			return errors.New("cannot delete the last administrator")
		}
	}

	return m.db.DeleteUser(id)
}

func (m *Manager) SetUserEnabled(id string, enabled bool) error {
	user, err := m.db.GetUser(id)
	if err != nil {
		return err
	}
	if user == nil {
		return errors.New("user not found")
	}

	// Lockout guard: never disable the last enabled administrator.
	if !enabled && user.Enabled && user.Role == string(rbac.RoleAdmin) {
		count, err := m.CountEnabledAdmins()
		if err != nil {
			return err
		}
		if count <= 1 {
			return errors.New("cannot disable the last administrator")
		}
	}

	user.Enabled = enabled
	return m.db.UpdateUser(user)
}

func (m *Manager) ChangePassword(userID, oldPassword, newPassword string) error {
	user, err := m.db.GetUser(userID)
	if err != nil {
		return err
	}
	if user == nil {
		return errors.New("user not found")
	}

	if !auth.CheckPasswordHash(oldPassword, user.PasswordHash) {
		return errors.New("invalid old password")
	}

	newHash, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}

	return m.db.UpdateUserPassword(userID, newHash)
}

func (m *Manager) DeactivateExpiredUsers() (int, error) {
	return m.db.DeactivateExpiredUsers()
}

// CountEnabledAdmins returns the number of currently enabled administrators.
func (m *Manager) CountEnabledAdmins() (int, error) {
	return m.db.CountEnabledAdmins()
}

// AdminResetPassword sets a new password for a user. When mustChange is true,
// the user is forced to pick a new password on next login. This bypasses the
// old-password check (admin-only operation).
func (m *Manager) AdminResetPassword(userID, newPassword string, mustChange bool) error {
	user, err := m.db.GetUser(userID)
	if err != nil {
		return err
	}
	if user == nil {
		return errors.New("user not found")
	}
	hash, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}
	return m.db.AdminResetUserPassword(userID, hash, mustChange)
}

// CreateAccountRecovery enables one short-lived WebUI recovery for an admin.
func (m *Manager) CreateAccountRecovery(userID, token string, expiresAt time.Time) error {
	user, err := m.db.GetUser(userID)
	if err != nil {
		return err
	}
	if user == nil || user.Role != string(rbac.RoleAdmin) {
		return errors.New("administrator account not found")
	}
	return m.db.CreateAccountRecovery(userID, auth.HashRecoveryToken(token), expiresAt)
}

// AccountRecoveryAvailable reports whether the WebUI may accept a recovery code.
func (m *Manager) AccountRecoveryAvailable() (bool, error) {
	return m.db.AccountRecoveryAvailable()
}

// RecoverAdminAccount consumes a local recovery code and assigns a new login.
func (m *Manager) RecoverAdminAccount(token, username, password string) (string, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return "", errors.New("username is required")
	}
	if strings.TrimSpace(token) == "" {
		return "", errors.New("recovery code is required")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", err
	}
	return m.db.RecoverAdminAccount(auth.HashRecoveryToken(token), username, hash)
}

// EnsureDefaultAdmin creates the initial administrator account when the user
// store is empty (first run in multi-user mode). It returns the generated
// plaintext one-time password so the caller can log and display it; the account
// is marked must_change_password so the operator sets a personal password ASAP.
func (m *Manager) EnsureDefaultAdmin(username, password, createdBy string) (bool, error) {
	existing, err := m.db.GetAllUsers()
	if err != nil {
		return false, err
	}
	if len(existing) > 0 {
		return false, nil // already populated
	}

	username = strings.TrimSpace(username)
	if username == "" {
		username = "admin"
	}

	// Bootstrap secrets are generated by the caller with crypto/rand. They are
	// hashed without applying the user-facing password policy.
	hash, err := auth.HashPasswordUnchecked(password)
	if err != nil {
		return false, err
	}

	id, _ := generateID()
	admin := &database.User{
		ID:                 id,
		Username:           username,
		FullName:           "Administrator",
		Email:              "admin@modbridge.local",
		PasswordHash:       hash,
		Role:               string(rbac.RoleAdmin),
		Enabled:            true,
		MustChangePassword: true,
		CreatedBy:          createdBy,
		Description:        "Initial administrator account",
	}
	if err := m.db.CreateUser(admin); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureDefaultAdminFromHash seeds an initial admin account from an EXISTING
// bcrypt hash (used when migrating a single-user setup: the previous password
// stays valid). Idempotent: no-op if any user already exists. The migrated
// admin's MustChangePassword is false because the operator already knows the
// password. Returns created=true only when a user was actually inserted.
func (m *Manager) EnsureDefaultAdminFromHash(username, existingHash, createdBy string) (bool, error) {
	existing, err := m.db.GetAllUsers()
	if err != nil {
		return false, err
	}
	if len(existing) > 0 {
		return false, nil
	}

	username = strings.TrimSpace(username)
	if username == "" {
		username = "admin"
	}
	if strings.TrimSpace(existingHash) == "" {
		return false, errors.New("EnsureDefaultAdminFromHash: existing hash must not be empty")
	}

	id, _ := generateID()
	admin := &database.User{
		ID:                 id,
		Username:           username,
		FullName:           "Administrator",
		Email:              "admin@modbridge.local",
		PasswordHash:       existingHash,
		Role:               string(rbac.RoleAdmin),
		Enabled:            true,
		MustChangePassword: false,
		CreatedBy:          createdBy,
		Description:        "Migrated administrator account",
	}
	if err := m.db.CreateUser(admin); err != nil {
		return false, err
	}
	return true, nil
}

// SetMustChangePasswordByUsername sets the MustChangePassword flag for the user
// matching username. No-op (returns nil) if the user does not exist.
func (m *Manager) SetMustChangePasswordByUsername(username string, must bool) error {
	u, err := m.db.GetUserByUsername(username)
	if err != nil || u == nil {
		return err
	}
	u.MustChangePassword = must
	return m.db.UpdateUser(u)
}

func generateID() (string, error) {
	b := make([]byte, 16)
	_, err := rand.Read(b)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
