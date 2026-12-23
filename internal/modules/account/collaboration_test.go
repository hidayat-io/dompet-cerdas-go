package account

import "testing"

func TestNormalizeInviteCode(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"  ab-cd 12 ", "ABCD12"},
		{"xyz", "XYZ"},
		{"", ""},
		{"!!!", ""},
	}
	for _, tt := range tests {
		if got := normalizeInviteCode(tt.in); got != tt.want {
			t.Errorf("normalizeInviteCode(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestMemberData(t *testing.T) {
	m := memberData("u1", "OWNER", "a@b.c", "Name", "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z")
	if m["userId"] != "u1" || m["role"] != "OWNER" || m["email"] != "a@b.c" || m["joinedAt"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("unexpected member: %+v", m)
	}
	if _, ok := m["id"]; ok {
		t.Error("an empty id field would hide the document id from the web app")
	}
}
