package usecase

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
)

func hashOTP(secret, email, otp string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(email))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(otp))
	return hex.EncodeToString(mac.Sum(nil))
}

func matchesOTP(storedHash, secret, email, otp string) bool {
	expectedHash := hashOTP(secret, email, otp)
	return subtle.ConstantTimeCompare([]byte(storedHash), []byte(expectedHash)) == 1
}
