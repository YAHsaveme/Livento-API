package auditlog

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	defaultDirPerm          os.FileMode = 0o700
	defaultFilePerm         os.FileMode = 0o600
	defaultMaxMetadataBytes             = 32 * 1024
	defaultMaxStringLength              = 2048
	defaultMaxDepth                     = 8
)

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time {
	return time.Now().UTC()
}

type Options struct {
	Path             string
	HMACSecret       string
	Sync             bool
	MaxMetadataBytes int
	FilePerm         os.FileMode
	DirPerm          os.FileMode
	Clock            Clock
}

type FileWriter struct {
	mu               sync.Mutex
	file             *os.File
	path             string
	secret           []byte
	syncWrites       bool
	maxMetadataBytes int
	clock            Clock
	sequence         uint64
	previousHash     string
}

func NewFileWriter(opts Options) (*FileWriter, error) {
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		return nil, wrapInvalid("audit log path is required")
	}
	secret := strings.TrimSpace(opts.HMACSecret)
	if secret == "" {
		return nil, wrapInvalid("audit log hmac secret is required")
	}
	if opts.FilePerm == 0 {
		opts.FilePerm = defaultFilePerm
	}
	if opts.DirPerm == 0 {
		opts.DirPerm = defaultDirPerm
	}
	if opts.MaxMetadataBytes <= 0 {
		opts.MaxMetadataBytes = defaultMaxMetadataBytes
	}
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if err := os.MkdirAll(filepath.Dir(path), opts.DirPerm); err != nil {
		return nil, fmt.Errorf("create audit log directory: %w", err)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, opts.FilePerm)
	if err != nil {
		return nil, fmt.Errorf("open audit log append-only file: %w", err)
	}

	sequence, previousHash, err := scanLastState(path, []byte(secret))
	if err != nil {
		_ = file.Close()
		return nil, err
	}

	return &FileWriter{
		file:             file,
		path:             path,
		secret:           []byte(secret),
		syncWrites:       opts.Sync,
		maxMetadataBytes: opts.MaxMetadataBytes,
		clock:            opts.Clock,
		sequence:         sequence,
		previousHash:     previousHash,
	}, nil
}

func (w *FileWriter) Append(event Event) (*Record, error) {
	if w == nil || w.file == nil {
		return nil, wrapInvalid("audit log writer is not initialized")
	}

	now := w.clock.Now().UTC()
	event = normalizeEvent(event, now)
	if err := event.validate(); err != nil {
		return nil, err
	}
	metadata := sanitizeMetadata(event.Metadata, w.maxMetadataBytes)
	if event.ID == "" {
		event.ID = uuid.NewString()
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	record := &Record{
		Version:       Version,
		ID:            event.ID,
		Sequence:      w.sequence + 1,
		TenantID:      event.TenantID,
		ActorID:       event.ActorID,
		ActorType:     event.ActorType,
		Action:        event.Action,
		ResourceType:  event.ResourceType,
		ResourceID:    event.ResourceID,
		Outcome:       event.Outcome,
		Severity:      event.Severity,
		RequestID:     event.RequestID,
		CorrelationID: event.CorrelationID,
		SessionID:     event.SessionID,
		SourceIP:      event.SourceIP,
		UserAgent:     event.UserAgent,
		Reason:        event.Reason,
		Metadata:      metadata,
		OccurredAt:    event.OccurredAt,
		WrittenAt:     now,
		PreviousHash:  w.previousHash,
	}
	if err := signRecord(record, w.secret); err != nil {
		return nil, err
	}

	body, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("marshal audit record: %w", err)
	}
	body = append(body, '\n')
	if _, err := w.file.Write(body); err != nil {
		return nil, fmt.Errorf("append audit record: %w", err)
	}
	if w.syncWrites {
		if err := w.file.Sync(); err != nil {
			return nil, fmt.Errorf("sync audit record: %w", err)
		}
	}

	w.sequence = record.Sequence
	w.previousHash = record.EntryHash
	return record, nil
}

func (w *FileWriter) Close() error {
	if w == nil || w.file == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	err := w.file.Close()
	w.file = nil
	return err
}

func (w *FileWriter) Path() string {
	if w == nil {
		return ""
	}
	return w.path
}

func scanLastState(path string, secret []byte) (uint64, string, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, "", nil
		}
		return 0, "", fmt.Errorf("read existing audit log: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var sequence uint64
	var previousHash string
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record Record
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return 0, "", fmt.Errorf("%w: line %d is not valid JSON: %v", ErrInvalidChain, lineNumber, err)
		}
		if err := verifyRecord(record, previousHash, secret); err != nil {
			return 0, "", fmt.Errorf("audit log line %d: %w", lineNumber, err)
		}
		if record.Sequence != sequence+1 {
			return 0, "", fmt.Errorf("%w: line %d sequence jump from %d to %d", ErrInvalidChain, lineNumber, sequence, record.Sequence)
		}
		sequence = record.Sequence
		previousHash = record.EntryHash
	}
	if err := scanner.Err(); err != nil {
		return 0, "", fmt.Errorf("scan audit log: %w", err)
	}
	return sequence, previousHash, nil
}

func signRecord(record *Record, secret []byte) error {
	payload, err := json.Marshal(payloadFromRecord(*record))
	if err != nil {
		return fmt.Errorf("marshal audit record payload: %w", err)
	}
	sum := sha256.Sum256(payload)
	record.EntryHash = hex.EncodeToString(sum[:])
	record.Signature = signHash(record.EntryHash, secret)
	return nil
}

func signHash(entryHash string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(entryHash))
	return "hmac-sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func payloadFromRecord(record Record) recordPayload {
	return recordPayload{
		Version:       record.Version,
		ID:            record.ID,
		Sequence:      record.Sequence,
		TenantID:      record.TenantID,
		ActorID:       record.ActorID,
		ActorType:     record.ActorType,
		Action:        record.Action,
		ResourceType:  record.ResourceType,
		ResourceID:    record.ResourceID,
		Outcome:       record.Outcome,
		Severity:      record.Severity,
		RequestID:     record.RequestID,
		CorrelationID: record.CorrelationID,
		SessionID:     record.SessionID,
		SourceIP:      record.SourceIP,
		UserAgent:     record.UserAgent,
		Reason:        record.Reason,
		Metadata:      record.Metadata,
		OccurredAt:    record.OccurredAt,
		WrittenAt:     record.WrittenAt,
		PreviousHash:  record.PreviousHash,
	}
}
