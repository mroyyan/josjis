package store

import (
	"testing"

	"josjis/internal/audit"
)

// The panel database and the agent file log must use the same hash so that a
// verifier written for one works on the other.
func TestAuditHashParityWithFileLog(t *testing.T) {
	if auditGenesis != audit.Genesis {
		t.Fatal("genesis values differ")
	}
	cases := [][8]string{
		{"p", "a", "b", "c", "d", "e", "f", "g"},
		{audit.Genesis, "owner", "login", "panel", "127.0.0.1", "ok", "", ""},
	}
	for _, c := range cases {
		a := AuditHash(c[0], 1700000000, c[1], c[2], c[3], c[4], c[5], c[6])
		b := audit.Hash(c[0], 1700000000, c[1], c[2], c[3], c[4], c[5], c[6])
		if a != b {
			t.Fatalf("hash mismatch for %v", c)
		}
	}
}
