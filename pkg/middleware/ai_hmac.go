package middleware

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	AIHMACSignatureHeader = "X-AI-Signature"
	AIHMACTimestampHeader = "X-AI-Timestamp"
	AIHMACEventIDHeader   = "X-AI-Event-Id"

	defaultAIHMACTolerance = 5 * time.Minute
	defaultAIHMACMaxBody   = int64(1 << 20)
)

const AIHMACVerificationKey contextKey = "ai_hmac_verification"

var errAIHMACSecretMissing = errors.New("AI webhook secret is not configured")

type AIHMACSignatureOptions struct {
	Secret             string
	RequireSignature   bool
	TimestampTolerance time.Duration
	MaxBodyBytes       int64
	Clock              func() time.Time
}

type AIHMACVerification struct {
	Verified        bool
	AllowedUnsigned bool
	EventID         string
	Timestamp       time.Time
	TimestampHeader string
	SignatureHeader string
	PayloadSHA256   string
}

func AIHMACSignature(opts AIHMACSignatureOptions) func(http.Handler) http.Handler {
	opts = normalizeAIHMACOptions(opts)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := readLimitedBody(r.Body, opts.MaxBodyBytes)
			if r.Body != nil {
				r.Body.Close()
			}
			if err != nil {
				writeAIHMACError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", err.Error())
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))

			verification, err := verifyAIHMACRequest(r, body, opts)
			if err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, errAIHMACSecretMissing) {
					status = http.StatusServiceUnavailable
				}
				writeAIHMACError(w, status, "INVALID_AI_SIGNATURE", err.Error())
				return
			}

			ctx := context.WithValue(r.Context(), AIHMACVerificationKey, verification)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func GetAIHMACVerification(ctx context.Context) (AIHMACVerification, bool) {
	verification, ok := ctx.Value(AIHMACVerificationKey).(AIHMACVerification)
	return verification, ok
}

func IsAIHMACVerified(ctx context.Context) bool {
	verification, ok := GetAIHMACVerification(ctx)
	return ok && verification.Verified
}

func normalizeAIHMACOptions(opts AIHMACSignatureOptions) AIHMACSignatureOptions {
	opts.Secret = strings.TrimSpace(opts.Secret)
	if opts.TimestampTolerance <= 0 {
		opts.TimestampTolerance = defaultAIHMACTolerance
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = defaultAIHMACMaxBody
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	return opts
}

func readLimitedBody(body io.Reader, maxBytes int64) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	limited := io.LimitReader(body, maxBytes+1)
	payload, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if int64(len(payload)) > maxBytes {
		return nil, fmt.Errorf("request body exceeds %d bytes", maxBytes)
	}
	return payload, nil
}

func verifyAIHMACRequest(r *http.Request, body []byte, opts AIHMACSignatureOptions) (AIHMACVerification, error) {
	hash := sha256.Sum256(body)
	verification := AIHMACVerification{
		EventID:         strings.TrimSpace(r.Header.Get(AIHMACEventIDHeader)),
		TimestampHeader: strings.TrimSpace(r.Header.Get(AIHMACTimestampHeader)),
		SignatureHeader: strings.TrimSpace(r.Header.Get(AIHMACSignatureHeader)),
		PayloadSHA256:   hex.EncodeToString(hash[:]),
	}

	if opts.Secret == "" {
		if opts.RequireSignature {
			return verification, errAIHMACSecretMissing
		}
		verification.AllowedUnsigned = true
		return verification, nil
	}

	signedAt, err := parseAIHMACTimestamp(verification.TimestampHeader)
	if err != nil {
		return verification, fmt.Errorf("invalid %s: %w", AIHMACTimestampHeader, err)
	}
	now := opts.Clock().UTC()
	if signedAt.Before(now.Add(-opts.TimestampTolerance)) || signedAt.After(now.Add(opts.TimestampTolerance)) {
		return verification, fmt.Errorf("%s outside allowed tolerance", AIHMACTimestampHeader)
	}

	signature := normalizeAIHMACSignature(verification.SignatureHeader)
	if signature == "" {
		return verification, fmt.Errorf("missing %s", AIHMACSignatureHeader)
	}

	mac := hmac.New(sha256.New, []byte(opts.Secret))
	mac.Write([]byte(verification.TimestampHeader))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return verification, fmt.Errorf("%s mismatch", AIHMACSignatureHeader)
	}

	verification.Verified = true
	verification.Timestamp = signedAt
	return verification, nil
}

func parseAIHMACTimestamp(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, fmt.Errorf("missing timestamp")
	}
	if unixSeconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(unixSeconds, 0).UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

func normalizeAIHMACSignature(raw string) string {
	signature := strings.TrimSpace(raw)
	signature = strings.TrimPrefix(signature, "sha256=")
	signature = strings.TrimPrefix(signature, "hmac_sha256=")
	return strings.ToLower(strings.TrimSpace(signature))
}

func writeAIHMACError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Success bool `json:"success"`
		Error   struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		Success: false,
		Error: struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}{
			Code:    code,
			Message: message,
		},
	})
}
