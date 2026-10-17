package main

import (
	"github.com/livento/livento/pkg/admincommand"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// supportCase contains metadata only. Conversation content stays in support_messages.
type supportCase struct {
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
type supportCommand struct {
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
type supportEvent struct {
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
func supportText(s string, max int, required bool) bool {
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
func validSupportStatus(s string) bool {
	return supportOneOf(s, "new", "open", "pending", "resolved", "closed")
}
func validSupportPriority(s string) bool { return supportOneOf(s, "low", "normal", "high", "urgent") }
func (in supportCommand) Validate() error {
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
	if !supportText(in.Title, 160, false) || !supportText(in.Summary, 1000, false) || !supportText(in.InternalContext, 1000, false) || !supportText(in.ResolutionSummary, 1000, false) {
		return bad
	}
	if in.Action == "create" {
		if !admincommand.ValidID(in.RequesterID) || !supportOneOf(in.Category, "product", "livestream", "ai_quality", "billing", "usability", "support", "other") || !validSupportPriority(in.Priority) || in.Title == "" || in.Summary == "" || in.ExpectedVersion != nil || in.Status != "" || in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
		return nil
	}
	if in.ExpectedVersion == nil || *in.ExpectedVersion < 0 || in.RequesterID != "" || in.TenantID != "" || in.Category != "" || in.Title != "" || in.Summary != "" || in.InternalContext != "" {
		return bad
	}
	switch in.Action {
	case "status":
		if !validSupportStatus(in.Status) || in.Priority != "" || in.Assignee != "" || origins != 0 {
			return bad
		}
		if in.Status == "resolved" {
			if !supportOneOf(in.ResolutionCode, "solved", "duplicate", "unable_to_reproduce", "customer_confirmed", "other") || in.ResolutionSummary == "" {
				return bad
			}
		} else if in.ResolutionCode != "" || in.ResolutionSummary != "" {
			return bad
		}
	case "priority":
		if !validSupportPriority(in.Priority) || in.Status != "" || in.Assignee != "" || origins != 0 || in.ResolutionCode != "" || in.ResolutionSummary != "" {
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

func supportOneOf(s string, allowed ...string) bool {
	for _, v := range allowed {
		if s == v {
			return true
		}
	}
	return false
}
