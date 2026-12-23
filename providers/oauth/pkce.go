package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

func base64urlRaw(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

// GeneratePKCE 生成 PKCE 码对：32 随机字节 verifier（43 字符 base64url）+
// S256 challenge。
func GeneratePKCE() (verifier, challenge string, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", "", err
	}
	verifier = base64urlRaw(raw)
	digest := sha256.Sum256([]byte(verifier))
	return verifier, base64urlRaw(digest[:]), nil
}
