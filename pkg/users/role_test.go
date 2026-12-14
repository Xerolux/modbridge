// Copyright (c) 2026 Xerolux. All rights reserved.
// ModBridge — Modbus TCP Proxy Manager
// Created by Xerolux
// https://github.com/Xerolux/modbridge

package users

import "testing"

// Role aliases and mixed-case input must be stored in canonical form:
// permissions are looked up by the canonical role name.
func TestCreateAndUpdateUser_StoreCanonicalRole(t *testing.T) {
	m := newTestManager(t)

	for _, tc := range []struct{ in, want string }{
		{"operator", "techniker"},
		{"viewer", "benutzer"},
		{"ADMIN", "admin"},
	} {
		user, err := m.CreateUser(&CreateUserRequest{
			Username: "create-" + tc.want,
			FullName: "Create " + tc.want,
			Email:    "create-" + tc.want + "@example.com",
			Password: strongPassword,
			Role:     tc.in,
			Enabled:  true,
		}, "system")
		if err != nil {
			t.Fatalf("CreateUser(%q): %v", tc.in, err)
		}
		if user.Role != tc.want {
			t.Errorf("CreateUser(%q): role = %q, want %q", tc.in, user.Role, tc.want)
		}

		user, err = m.CreateUser(&CreateUserRequest{
			Username: "update-" + tc.want,
			FullName: "Update " + tc.want,
			Email:    "update-" + tc.want + "@example.com",
			Password: strongPassword,
			Role:     "benutzer",
			Enabled:  true,
		}, "system")
		if err != nil {
			t.Fatalf("CreateUser(update %q): %v", tc.in, err)
		}
		if err := m.UpdateUser(user.ID, &UpdateUserRequest{Role: &tc.in}); err != nil {
			t.Fatalf("UpdateUser(%q): %v", tc.in, err)
		}
		stored, err := m.db.GetUser(user.ID)
		if err != nil || stored == nil {
			t.Fatalf("GetUser(%q): %v", user.ID, err)
		}
		if stored.Role != tc.want {
			t.Errorf("UpdateUser(%q): role = %q, want %q", tc.in, stored.Role, tc.want)
		}
	}
}
