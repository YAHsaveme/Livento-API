package auditlog

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type VerifyReport struct {
	Valid        bool   `json:"valid"`
	Lines        int    `json:"lines"`
	LastHash     string `json:"last_hash,omitempty"`
	LastSequence uint64 `json:"last_sequence,omitempty"`
	ErrorLine    int    `json:"error_line,omitempty"`
	Error        string `json:"error,omitempty"`
}

func VerifyFile(path, hmacSecret string) VerifyReport {
	secret := []byte(strings.TrimSpace(hmacSecret))
	if strings.TrimSpace(path) == "" {
		return VerifyReport{Valid: false, Error: "audit log path is required"}
	}
	if len(secret) == 0 {
		return VerifyReport{Valid: false, Error: "audit log hmac secret is required"}
	}

	file, err := os.Open(path)
	if err != nil {
		return VerifyReport{Valid: false, Error: err.Error()}
	}
	defer file.Close()

	report := VerifyReport{Valid: true}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	previousHash := ""
	previousSequence := uint64(0)
	for scanner.Scan() {
		report.Lines++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record Record
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return invalidReport(report, err)
		}
		if err := verifyRecord(record, previousHash, secret); err != nil {
			return invalidReport(report, err)
		}
		if record.Sequence != previousSequence+1 {
			return invalidReport(report, fmt.Errorf("%w: sequence jump from %d to %d", ErrInvalidChain, previousSequence, record.Sequence))
		}
		report.LastSequence = record.Sequence
		report.LastHash = record.EntryHash
		previousHash = record.EntryHash
		previousSequence = record.Sequence
	}
	if err := scanner.Err(); err != nil {
		return invalidReport(report, err)
	}
	return report
}

func invalidReport(report VerifyReport, err error) VerifyReport {
	report.Valid = false
	report.ErrorLine = report.Lines
	report.Error = err.Error()
	return report
}

func verifyRecord(record Record, previousHash string, secret []byte) error {
	if record.Version != Version {
		return fmt.Errorf("%w: unsupported version %q", ErrInvalidChain, record.Version)
	}
	if record.Sequence == 0 {
		return fmt.Errorf("%w: missing sequence", ErrInvalidChain)
	}
	if record.PreviousHash != previousHash {
		return fmt.Errorf("%w: previous_hash mismatch", ErrInvalidChain)
	}
	if strings.TrimSpace(record.EntryHash) == "" {
		return fmt.Errorf("%w: missing entry_hash", ErrInvalidChain)
	}
	payload, err := json.Marshal(payloadFromRecord(record))
	if err != nil {
		return fmt.Errorf("marshal audit payload: %w", err)
	}
	sum := sha256.Sum256(payload)
	expectedHash := hex.EncodeToString(sum[:])
	if !hmac.Equal([]byte(expectedHash), []byte(record.EntryHash)) {
		return fmt.Errorf("%w: entry_hash mismatch", ErrInvalidChain)
	}
	expectedSignature := signHash(record.EntryHash, secret)
	if !hmac.Equal([]byte(expectedSignature), []byte(record.Signature)) {
		return fmt.Errorf("%w: signature mismatch", ErrInvalidHMAC)
	}
	return nil
}
