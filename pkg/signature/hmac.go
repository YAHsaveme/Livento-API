package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Generate creates a SHA256 HMAC signature for the given payload and secret.
// It returns the signature in the format "sha256=HEX_ENCODED_SIGNATURE"
func Generate(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	signature := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("sha256=%s", signature)
}

// Verify checks if the provided signature matches the generated signature for the payload
func Verify(secret string, payload []byte, providedSignature string) bool {
	expectedSignature := Generate(secret, payload)

	// Use hmac.Equal for constant-time comparison to prevent timing attacks
	return hmac.Equal([]byte(expectedSignature), []byte(providedSignature))
}
