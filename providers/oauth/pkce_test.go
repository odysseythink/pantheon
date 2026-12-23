package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
)

// TestGeneratePKCE 校验 PKCE 三角形：verifier 43 字符（32 字节 base64url 无
// padding）、challenge == base64url(sha256(verifier))、两次调用不重复。
func TestGeneratePKCE(t *testing.T) {
	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE: %v", err)
	}
	if len(verifier) != 43 {
		t.Fatalf("verifier length = %d, want 43", len(verifier))
	}
	digest := sha256.Sum256([]byte(verifier))
	if want := base64.RawURLEncoding.EncodeToString(digest[:]); challenge != want {
		t.Fatalf("challenge mismatch: got %s want %s", challenge, want)
	}

	verifier2, _, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE (2nd): %v", err)
	}
	if verifier2 == verifier {
		t.Fatal("two calls returned the same verifier")
	}
}
