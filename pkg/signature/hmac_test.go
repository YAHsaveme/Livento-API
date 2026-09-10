package signature

import (
	"testing"
)

func TestSignature(t *testing.T) {
	secret := "my-secret-key"
	payload := []byte(`{"job_id": "vid_123", "status": "completed"}`)

	// 1. Generate signature
	sig := Generate(secret, payload)

	// 2. Verify with correct secret and payload
	if !Verify(secret, payload, sig) {
		t.Errorf("Expected signature to be verified successfully")
	}

	// 3. Verify with wrong secret
	if Verify("wrong-secret", payload, sig) {
		t.Errorf("Expected signature to fail verification with wrong secret")
	}

	// 4. Verify with tampered payload
	tamperedPayload := []byte(`{"job_id": "vid_123", "status": "failed"}`)
	if Verify(secret, tamperedPayload, sig) {
		t.Errorf("Expected signature to fail verification with tampered payload")
	}
}
