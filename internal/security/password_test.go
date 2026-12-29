package security

import (
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "scrypt$") {
		t.Fatalf("expected scrypt$ prefix, got %q", hash)
	}
	if !VerifyPassword("correct-horse-battery", hash) {
		t.Fatalf("expected valid password to verify")
	}
	if VerifyPassword("wrong-password", hash) {
		t.Fatalf("expected wrong password to fail verification")
	}

	// Unique random salt per call.
	hash2, err := HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("second HashPassword: %v", err)
	}
	if hash == hash2 {
		t.Fatalf("expected distinct salted hashes")
	}
}

func TestHashPasswordMinLengthAndMalformedVerify(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatalf("expected error for password shorter than 8 characters")
	}
	for _, bad := range []string{"", "plain", "scrypt$onlytwo", "scrypt$zz$aa", "bcrypt$aa$bb"} {
		if VerifyPassword("anything123", bad) {
			t.Fatalf("expected malformed hash %q to fail verification", bad)
		}
	}
}
