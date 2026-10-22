package domain

import (
	"github.com/livento/livento/pkg/admincommand"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SupportCase contains metadata only. Conversation content stays in support_messages.
type SupportCase struct {
	ID                string     `json:"id"`
	RequesterID       string     `json:"requester_id"`
	TenantID          string     `json:"tenant_id,omitempty"`
	InquiryID         string     `json:"inquiry_id,omitempty"`
	ConversationID    string     `json:"conversation_id,omitempty"`
	FeedbackID        string     `json:"feedback_id,omitempty"`
	Category          string     `json:"category"`
	Priority          string     `json:"priority"`
	Status            string     `json:"status"`
	Assignee          string     `json:"assignee,omitempty"`
	Title             string     `json:"title"`
	Summary           string     `json:"summary"`
	InternalContext   string     `json:"internal_context"`
	Version           int64      `json:"version"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ResolvedAt        *time.Time `json:"resolved_at"`
	ResolutionCode    string     `json:"resolution_code"`
	ResolutionSummary string     `json:"resolution_summary"`
}
type SupportCommand struct {
	Action            string `json:"action"`
	RequesterID       string `json:"requester_id,omitempty"`
	TenantID          string `json:"tenant_id,omitempty"`
	InquiryID         string `json:"inquiry_id,omitempty"`
	ConversationID    string `json:"conversation_id,omitempty"`
	FeedbackID        string `json:"feedback_id,omitempty"`
	Category          string `json:"category,omitempty"`
	Priority          string `json:"priority,omitempty"`
	Status            string `json:"status,omitempty"`
	Assignee          string `json:"assignee,omitempty"`
	Title             string `json:"title,omitempty"`
	Summary           string `json:"summary,omitempty"`
	InternalContext   string `json:"internal_context,omitempty"`
	ExpectedVersion   *int64 `json:"expected_version,omitempty"`
	ResolutionCode    string `json:"resolution_code,omitempty"`
	ResolutionSummary string `json:"resolution_summary,omitempty"`
	Purpose           string `json:"purpose"`
}

// History stores enum/opaque metadata, never message/note/resolution text.
type SupportEvent struct {
	CaseID          string    `json:"case_id"`
	Version         int64     `json:"version"`
	Kind            string    `json:"kind"`
	OperatorSubject string    `json:"operator_subject"`
	SessionJTI      string    `json:"-"`
	Status          string    `json:"status"`
	Priority        string    `json:"priority"`
	Assignee        string    `json:"assignee,omitempty"`
	ResolutionCode  string    `json:"resolution_code"`
	CreatedAt       time.Time `json:"created_at"`
}

var supportPrivateText = regexp.MustCompile(`(?i)(@|\+?[0-9][0-9 ().-]{6,}[0-9]|bearer\s|password|api[_ -]?key|access[_ -]?token|refresh[_ -]?token|://[^ ]+:[^ ]+@|-----BEGIN)`)

// Metadata is plain, single-line UTF-8 text, with no markup, controls, literal
// contacts or common credential forms. Source messages are never copied here.
func SupportText(s string, max int, required bool) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max || s != strings.TrimSpace(s) || (required && s == "") || strings.ContainsAny(s, "<>") || supportPrivateText.MatchString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}
func ValidSupportStatus(s string) bool {
	return oneOf(s, "new", "open", "pending", "resolved", "closed")
}
func ValidSupportPriority(s string) bool { return oneOf(s, "low", "normal", "high", "urgent") }
func (in SupportCommand) Validate() error {
	bad := admincommand.ErrInvalid
	if in.Purpose != "support_request" {
		return bad
	}
	for _, s := range []string{in.RequesterID, in.TenantID, in.InquiryID, in.ConversationID, in.FeedbackID, in.Assignee} {
		if s != "" && !admincommand.ValidID(s) {
			return bad
		}
	}
	origins := 0
	for _, s := range []string{in.InquiryID, in.ConversationID, in.FeedbackID} {
		if s != "" {
			origins++
		}
	}
	if origins > 1 {
		return bad
	}
	if !SupportText(in.Title, 160, false) || !SupportText(in.Summary, 1000, false) || !SupportText(in.InternalContext, 1000, false) || !SupportText(in.ResolutionSummary, 1000, false) {
		return bad
	}
	if in.Action == "create" {
		if !admincommand.ValidID(in.RequesterID) || !oneOf(in.Category, "product", "livestream", "ai_quality", "billing", "usability", "support", "other") || !ValidSupportPriority(in.Priority) || in.Title == "" || in.Summary == "" || in.ExpectedVersion != nil || in.Status != "" || in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
		return nil
	}
	if in.ExpectedVersion == nil || *in.ExpectedVersion < 0 || in.RequesterID != "" || in.TenantID != "" || in.Category != "" || in.Title != "" || in.Summary != "" || in.InternalContext != "" {
		return bad
	}
	switch in.Action {
	case "status":
		if !ValidSupportStatus(in.Status) || in.Priority != "" || in.Assignee != "" || origins != 0 {
			return bad
		}
		if in.Status == "resolved" {
			if !oneOf(in.ResolutionCode, "solved", "duplicate", "unable_to_reproduce", "customer_confirmed", "other") || in.ResolutionSummary == "" {
				return bad
			}
		} else if in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
	case "priority":
		if !ValidSupportPriority(in.Priority) || in.Status != "" || in.Assignee != "" || origins != 0 || in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
	case "assign":
		if in.Priority != "" || in.Status != "" || origins != 0 || in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
	case "link":
		if origins != 1 || in.Priority != "" || in.Status != "" || in.Assignee != "" || in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
	default:
		return bad
	}
	return nil
}
func NewSupportCase(id string, in SupportCommand, now time.Time) (SupportCase, error) {
	if !admincommand.ValidID(id) || in.Action != "create" || in.Validate() != nil || now.IsZero() {
		return SupportCase{}, admincommand.ErrInvalid
	}
	now = now.UTC()
	return SupportCase{ID: id, RequesterID: in.RequesterID, TenantID: in.TenantID, InquiryID: in.InquiryID, ConversationID: in.ConversationID, FeedbackID: in.FeedbackID, Category: in.Category, Priority: in.Priority, Status: "new", Assignee: in.Assignee, Title: in.Title, Summary: in.Summary, InternalContext: in.InternalContext, Version: 1, CreatedAt: now, UpdatedAt: now}, nil
}
func (c SupportCase) Apply(in SupportCommand, now time.Time) (SupportCase, error) {
	if in.Action == "create" || in.Validate() != nil {
		return c, admincommand.ErrInvalid
	}
	if *in.ExpectedVersion != c.Version {
		return c, admincommand.ErrConflict
	}
	if c.Status == "closed" {
		return c, admincommand.ErrConflict
	}
	switch in.Action {
	case "status":
		next := map[string]string{"new": "open", "open": "pending", "pending": "resolved", "resolved": "closed"}
		if next[c.Status] != in.Status {
			return c, admincommand.ErrConflict
		}
		c.Status = in.Status
		if in.Status == "resolved" {
			ts := now.UTC()
			c.ResolvedAt = &ts
			c.ResolutionCode = in.ResolutionCode
			c.ResolutionSummary = in.ResolutionSummary
		}
	case "priority":
		if c.Priority == in.Priority {
			return c, admincommand.ErrConflict
		}
		c.Priority = in.Priority
	case "assign":
		if c.Assignee == in.Assignee {
			return c, admincommand.ErrConflict
		}
		c.Assignee = in.Assignee
	case "link":
		if c.InquiryID != "" || c.ConversationID != "" || c.FeedbackID != "" {
			return c, admincommand.ErrConflict
		}
		c.InquiryID = in.InquiryID
		c.ConversationID = in.ConversationID
		c.FeedbackID = in.FeedbackID
	}
	c.Version++
	c.UpdatedAt = now.UTC()
	return c, nil
}
