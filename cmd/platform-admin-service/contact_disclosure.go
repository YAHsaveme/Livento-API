package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Contact privacy (Task 2). Directory responses carry only masked contact
// forms; a raw email or phone leaves the service solely through an explicit,
// separately scoped, per-channel reveal whose evidence is durable first.

const (
	routeContactsReveal = "contacts-reveal"
	scopeContactsReveal = "admin.contacts.reveal"
)

// Closed allow-lists. Marketing outreach is deliberately absent: survey/outreach
// consent is a separate, channel-specific grant and never an operational reveal.
var (
	revealFields   = map[string]bool{"email": true, "phone": true}
	revealPurposes = map[string]bool{"customer_support": true, "account_security": true, "billing_support": true, "compliance": true}
)

// contactDisclosureAudit is one append-only evidence row. It holds opaque ids
// and enum values only, never the revealed value or free request text.
type contactDisclosureAudit struct {
	RequestID, Subject, SessionJTI, CustomerID, Field, Purpose, CaseID, Outcome string
}

// contactDisclosureStore is implemented by pgRepository: disclosure evidence on
// the audit connection, which also makes the one narrow read through the reveal function.
type contactDisclosureStore interface {
	AuditContactDisclosure(ctx context.Context, d contactDisclosureAudit) error
	CustomerContact(ctx context.Context, disclosureID, customerID, field string) (value string, found bool, err error)
}

// contactRevealTarget matches customers/{id}/contacts/reveal. The id is
// validated later so a malformed id is an audited invalid request.
func contactRevealTarget(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, adminPrefix+"customers/")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, "/contacts/reveal")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// applyContact projects raw channel values into their masked forms. It is the
// only way a directory row receives contact data, so raw values never reach JSON.
func (u *AdminCustomer) applyContact(email string, phone *string) {
	u.EmailMasked, u.PhoneMasked = maskedContacts(&email, phone)
}

func maskedContacts(email, phone *string) (emailMasked, phoneMasked *string) {
	if email != nil {
		emailMasked = maskEmail(*email)
	}
	if phone != nil {
		phoneMasked = maskPhone(*phone)
	}
	return
}

// Default directory text is customer controlled too (names, feedback messages,
// workspace and plan labels). Scrub literal email and phone forms at the final
// JSON boundary, including nested fields, while retaining opaque ids, timestamps,
// numeric JSON values and the availability/consent contract. This is conservative
// contact minimization, not an attempt to decode arbitrary obfuscated text.
var (
	contactEmailText = regexp.MustCompile(`[^\s<>()\[\]{}"',:;@]+@[^\s<>()\[\]{}"',:;@]+`)
	contactPhoneText = regexp.MustCompile(`\+?[0-9][0-9 ().-]{5,}[0-9]`)
)

func redactContactText(s string) string {
	if safeSubject(s) {
		return s
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return s
	}
	s = contactEmailText.ReplaceAllStringFunc(s, func(value string) string { return *maskEmail(value) })
	return contactPhoneText.ReplaceAllStringFunc(s, func(value string) string {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, value)
		if len(digits) < 7 {
			return value
		}
		// Adjacent numbers can form one long match. Withhold the whole
		// run rather than returning raw contacts for exceeding E.164 length.
		if len(digits) > 15 {
			return "***"
		}
		return *maskPhone(digits)
	})
}

func privateDirectoryJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	var redact func(any) any
	redact = func(v any) any {
		switch v := v.(type) {
		case string:
			return redactContactText(v)
		case []any:
			for i := range v {
				v[i] = redact(v[i])
			}
		case map[string]any:
			for k, child := range v {
				v[k] = redact(child)
			}
		}
		return v
	}
	return json.Marshal(redact(tree))
}

// maskEmail keeps the first character of the local part and of the first
// domain label plus the top-level label, with a fixed-width mask so the
// length is not disclosed: alice@gmail.com -> a***@g***.com.
func maskEmail(raw string) *string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	masked := "***"
	if at := strings.LastIndex(raw, "@"); at > 0 && at < len(raw)-1 {
		labels := strings.Split(raw[at+1:], ".")
		masked = maskPart(raw[:at]) + "@" + maskPart(labels[0])
		if len(labels) > 1 && labels[len(labels)-1] != "" {
			masked += "." + labels[len(labels)-1]
		}
	}
	return &masked
}

func maskPart(s string) string {
	r := []rune(s)
	if len(r) < 2 {
		return "***"
	}
	return string(r[0]) + "***"
}

// maskPhone keeps the first two and last two digits of an E.164 number:
// +84901234567 -> +84***67. Short or malformed values are fully masked.
func maskPhone(raw string) *string {
	digits := strings.TrimPrefix(strings.TrimSpace(raw), "+")
	if digits == "" {
		return nil
	}
	masked := "***"
	if len(digits) >= 8 && strings.Trim(digits, "0123456789") == "" {
		masked = "+" + digits[:2] + "***" + digits[len(digits)-2:]
	}
	return &masked
}

type contactRevealRequest struct {
	Field   string  `json:"field"`
	Purpose string  `json:"purpose"`
	CaseID  *string `json:"case_id"`
}

// parseContactReveal accepts exactly {field, purpose, case_id?} in at most 1 KiB.
func parseContactReveal(w http.ResponseWriter, r *http.Request, id string) (contactRevealRequest, error) {
	var body contactRevealRequest
	if r.URL.RawQuery != "" || !safeSubject(id) {
		return body, errors.New("invalid target")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return body, err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return body, errors.New("trailing data")
	}
	// A case reference is an opaque UUID so it cannot carry an email or phone.
	if !revealFields[body.Field] || !revealPurposes[body.Purpose] || (body.CaseID != nil && !safeSubject(*body.CaseID)) {
		return body, errors.New("invalid reveal request")
	}
	return body, nil
}

type contactRevealResponse struct {
	DisclosureID string    `json:"disclosure_id"`
	CustomerID   string    `json:"customer_id"`
	Field        string    `json:"field"`
	Value        string    `json:"value"`
	DisclosedAt  time.Time `json:"disclosed_at"`
}

// serveContactReveal runs after authentication, rate limit, active session and
// the admin.contacts.reveal scope check. Order: validate (before any read),
// route audit, 'authorized' evidence, one narrow read, outcome evidence, value.
// Any evidence write failure ends the request without a contact value.
func (h *handler) serveContactReveal(w http.ResponseWriter, r *http.Request, subject string, session adminSession, now time.Time) {
	id, _ := contactRevealTarget(r.URL.Path)
	body, err := parseContactReveal(w, r, id)
	if err != nil {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: routeContactsReveal, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_REQUEST")
		return
	}
	store, ok := h.repo.(contactDisclosureStore)
	if !ok {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: routeContactsReveal, Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	evidence := contactDisclosureAudit{RequestID: uuid.NewString(), Subject: subject, SessionJTI: session.JTI, CustomerID: id, Field: body.Field, Purpose: body.Purpose}
	if body.CaseID != nil {
		evidence.CaseID = *body.CaseID
	}
	record := func(outcome string) error {
		evidence.Outcome = outcome
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		return store.AuditContactDisclosure(ctx, evidence)
	}
	if err := record("authorized"); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	value, found, err := store.CustomerContact(ctx, evidence.RequestID, id, body.Field)
	cancel()
	if err != nil {
		if err := record("unavailable"); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	if !found {
		if err := record("not_found"); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_CONTACT_UNAVAILABLE")
		return
	}
	if err := record("disclosed"); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, contactRevealResponse{DisclosureID: evidence.RequestID, CustomerID: id, Field: body.Field, Value: value, DisclosedAt: now})
}
