package auth

import (
	"strings"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	password := "SuperSecret123!"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("expected PHC argon2id prefix, got: %s", hash)
	}

	ok, err := VerifyPassword(password, hash)
	if err != nil {
		t.Fatalf("VerifyPassword returned error: %v", err)
	}
	if !ok {
		t.Fatal("expected password to verify")
	}

	ok, err = VerifyPassword("WrongPassword", hash)
	if err != nil {
		t.Fatalf("VerifyPassword returned error for wrong password: %v", err)
	}
	if ok {
		t.Fatal("expected wrong password to fail verification")
	}
}

func TestValidateStrongPassword(t *testing.T) {
	valid := []string{
		"Abcdef1!",
		"Str0ng@Pass",
		"Finanzas#2026",
	}
	for _, p := range valid {
		if err := ValidateStrongPassword(p); err != nil {
			t.Errorf("expected %q to be valid, got error: %v", p, err)
		}
	}

	invalid := []string{
		"",
		"Ab1!xyz",        // too short (7 chars)
		"abcdefgh1!",     // missing uppercase
		"ABCDEFGH1!",     // missing lowercase
		"Abcdefgh!!",     // missing digit
		"Abcdefgh12",     // missing symbol
	}
	for _, p := range invalid {
		if err := ValidateStrongPassword(p); err == nil {
			t.Errorf("expected %q to be rejected by ValidateStrongPassword", p)
		}
	}
}

func TestGenerateTemporaryPassword(t *testing.T) {
	for i := 0; i < 20; i++ {
		pw, err := GenerateTemporaryPassword()
		if err != nil {
			t.Fatalf("GenerateTemporaryPassword failed: %v", err)
		}
		if len(pw) != tempPasswordLength {
			t.Fatalf("expected length %d, got %d (%q)", tempPasswordLength, len(pw), pw)
		}
		if err := ValidateStrongPassword(pw); err != nil {
			t.Fatalf("generated password %q failed policy: %v", pw, err)
		}
	}
}
