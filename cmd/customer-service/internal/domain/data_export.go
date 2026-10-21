package domain

import "encoding/json"

// ExportPage has an explicit scope and cursor; no silent truncation of a workspace.
type ExportPage struct {
	Resource   string            `json:"resource"`
	Records    []json.RawMessage `json:"records"`
	NextCursor string            `json:"next_cursor"`
}
