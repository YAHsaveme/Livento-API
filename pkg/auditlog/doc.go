// Package auditlog writes append-only, tamper-evident JSONL audit records.
//
// Each record is sanitized, sequence-numbered, linked to the previous record by
// hash, and signed with HMAC-SHA256. The writer opens files with O_APPEND and
// can fsync every write. Production deployments should store the file on a
// dedicated volume or ship it to immutable storage so host-level truncation can
// be detected through an externally anchored last hash.
package auditlog
