package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/pkg/admincommand"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type supportQuery struct {
	Limit       int    `json:"limit"`
	Offset      int    `json:"offset"`
	Status      string `json:"status,omitempty"`
	Priority    string `json:"priority,omitempty"`
	Assignee    string `json:"assignee,omitempty"`
	RequesterID string `json:"requester_id,omitempty"`
	TenantID    string `json:"tenant_id,omitempty"`
}
type supportQueueItem struct {
	ID          string     `json:"id"`
	RequesterID string     `json:"requester_id"`
	TenantID    *string    `json:"tenant_id"`
	Category    string     `json:"category"`
	Status      string     `json:"status"`
	Priority    string     `json:"priority"`
	Assignee    *string    `json:"assignee"`
	Version     int64      `json:"version"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ResolvedAt  *time.Time `json:"resolved_at"`
}
type supportPage struct {
	Availability string             `json:"availability"`
	Items        []supportQueueItem `json:"items"`
	Limit        int                `json:"limit"`
	Offset       int                `json:"offset"`
}
type supportHistory struct {
	Availability string         `json:"availability"`
	Items        []supportEvent `json:"items"`
	Limit        int            `json:"limit"`
	Offset       int            `json:"offset"`
}
type supportSummary struct {
	Availability string `json:"availability"`
	Total        int64  `json:"total"`
	New          int64  `json:"new"`
	Open         int64  `json:"open"`
	Pending      int64  `json:"pending"`
	Resolved     int64  `json:"resolved"`
	Closed       int64  `json:"closed"`
}
type supportCommandResult struct {
	ID        string    `json:"id"`
	Version   int64     `json:"version"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}
type supportReader interface {
	SupportQueue(context.Context, supportQuery) (supportPage, error)
	SupportDetail(context.Context, string) (supportCase, error)
	SupportHistory(context.Context, string, supportQuery) (supportHistory, error)
	SupportSummary(context.Context, supportQuery) (supportSummary, error)
}

func supportTarget(path string) (id, route string, ok bool) {
	rest := strings.TrimPrefix(path, adminPrefix+"support-cases")
	if rest == path {
		return "", "", false
	}
	if rest == "" {
		return "", "support-list", true
	}
	if rest == "/summary" {
		return "", "support-summary", true
	}
	parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	if !strings.HasPrefix(rest, "/") || len(parts) > 2 || parts[0] == "" {
		return "", "", false
	}
	if len(parts) == 1 {
		return parts[0], "support-detail", true
	}
	switch parts[1] {
	case "history":
		return parts[0], "support-history", true
	case "commands":
		return parts[0], "support-command", true
	}
	return "", "", false
}
func parseSupportQuery(raw string, route string) (supportQuery, error) {
	q := supportQuery{Limit: 25}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return q, admincommand.ErrInvalid
	}
	for k, values := range v {
		if len(values) != 1 || values[0] == "" {
			return q, admincommand.ErrInvalid
		}
		s := values[0]
		switch k {
		case "limit":
			q.Limit, err = strconv.Atoi(s)
			if q.Limit < 1 || q.Limit > 100 {
				err = admincommand.ErrInvalid
			}
		case "offset":
			q.Offset, err = strconv.Atoi(s)
			if q.Offset < 0 || q.Offset > 10000 {
				err = admincommand.ErrInvalid
			}
		case "status":
			q.Status = s
			if !validSupportStatus(s) {
				err = admincommand.ErrInvalid
			}
		case "priority":
			q.Priority = s
			if !validSupportPriority(s) {
				err = admincommand.ErrInvalid
			}
		case "assignee", "requester_id", "tenant_id":
			if !safeSubject(s) {
				err = admincommand.ErrInvalid
			}
			switch k {
			case "assignee":
				q.Assignee = s
			case "requester_id":
				q.RequesterID = s
			case "tenant_id":
				q.TenantID = s
			}
		default:
			err = admincommand.ErrInvalid
		}
		if err != nil {
			return q, admincommand.ErrInvalid
		}
		if route == "support-detail" || (route == "support-history" && k != "limit" && k != "offset") || (route == "support-summary" && (k == "limit" || k == "offset")) {
			return q, admincommand.ErrInvalid
		}
	}
	return q, nil
}
func (h *handler) serveSupport(w http.ResponseWriter, r *http.Request, subject, route string) {
	id, _, _ := supportTarget(r.URL.Path)
	if route == "support-command" {
		h.serveSupportCommand(w, r, subject, id)
		return
	}
	q, err := parseSupportQuery(r.URL.RawQuery, route)
	if (id != "" && !safeSubject(id)) || err != nil {
		h.customerFailure(w, r, subject, route, 400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	if err = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	repo, ok := h.repo.(supportReader)
	if !ok {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var out any
	switch route {
	case "support-list":
		out, err = repo.SupportQueue(ctx, q)
	case "support-detail":
		out, err = repo.SupportDetail(ctx, id)
	case "support-history":
		out, err = repo.SupportHistory(ctx, id, q)
	case "support-summary":
		out, err = repo.SupportSummary(ctx, q)
	}
	if err != nil {
		status := 503
		if errors.Is(err, admincommand.ErrNotFound) {
			status = 404
		}
		h.customerFailure(w, r, subject, route, status, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	// Defense in depth: incidental contact forms in manually entered metadata
	// remain masked even if an older producer bypassed the owner input policy.
	raw, err := privateDirectoryJSON(out)
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}
func (h *handler) serveSupportCommand(w http.ResponseWriter, r *http.Request, subject, id string) {
	const route = "support-command"
	var in supportCommand
	key := r.Header.Get("Idempotency-Key")
	valid := safeSubject(id) && safeSubject(key) && admincommand.Decode(w, r, &in) == nil && in.Validate() == nil
	if in.Assignee != "" && (!h.cfg.Subjects[in.Assignee] || !h.cfg.SupportManageSubjects[in.Assignee]) {
		valid = false
	}
	outcome := "allowed"
	if !valid {
		outcome = "invalid_request"
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: outcome}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if !valid {
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_REQUEST")
		return
	}
	origin, err := normalizeOwnerBaseURL(h.cfg.CustomerBaseURL, route, h.cfg.Production)
	if err != nil || len(h.cfg.InternalServiceSecret) < 32 {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	payload, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", origin+"/internal/v1/admin/support-cases/"+id+"/commands", bytes.NewReader(payload))
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", h.cfg.InternalServiceSecret)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		status := resp.StatusCode
		switch status {
		case 400, 401, 403, 404, 409:
		default:
			status = 503
		}
		h.customerFailure(w, r, subject, route, status, map[int]string{400: "PLATFORM_ADMIN_INVALID_REQUEST", 401: "PLATFORM_ADMIN_FORBIDDEN", 403: "PLATFORM_ADMIN_FORBIDDEN", 404: "PLATFORM_ADMIN_CASE_UNAVAILABLE", 409: "PLATFORM_ADMIN_COMMAND_CONFLICT", 503: "PLATFORM_ADMIN_OWNER_UNAVAILABLE"}[status])
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	var out supportCommandResult
	if err != nil || len(raw) > 1024 || strictCommandResult(raw, &out) != nil || out.ID != id || out.Version < 1 || !validSupportStatus(out.Status) || out.UpdatedAt.IsZero() {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	out.UpdatedAt = out.UpdatedAt.UTC()
	writeJSON(w, 200, out)
}

const supportView = "public.platform_admin_support_cases_v1"
const supportReadColumns = `id,requester_id,tenant_id,inquiry_id,conversation_id,feedback_id,category,priority,status,assignee,title,summary,internal_context,version,created_at,updated_at,resolved_at,resolution_code,resolution_summary`
const supportFilter = ` WHERE ($1='' OR status=$1) AND ($2='' OR priority=$2) AND ($3='' OR assignee=nullif($3,'')::uuid) AND ($4='' OR requester_id=nullif($4,'')::uuid) AND ($5='' OR tenant_id=nullif($5,'')::uuid)`

func supportArgs(q supportQuery) []any {
	return []any{q.Status, q.Priority, q.Assignee, q.RequesterID, q.TenantID}
}
func (r *pgRepository) SupportQueue(ctx context.Context, q supportQuery) (supportPage, error) {
	out := supportPage{Availability: "available", Items: []supportQueueItem{}, Limit: q.Limit, Offset: q.Offset}
	args := append(supportArgs(q), q.Limit, q.Offset)
	rows, err := r.read.Query(ctx, `SELECT id::text,requester_id::text,tenant_id::text,category,status,priority,assignee::text,version,created_at,updated_at,resolved_at FROM `+supportView+supportFilter+` ORDER BY updated_at DESC,id LIMIT $6 OFFSET $7`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var c supportQueueItem
		if err = rows.Scan(&c.ID, &c.RequesterID, &c.TenantID, &c.Category, &c.Status, &c.Priority, &c.Assignee, &c.Version, &c.CreatedAt, &c.UpdatedAt, &c.ResolvedAt); err != nil {
			return out, err
		}
		c.CreatedAt = c.CreatedAt.UTC()
		c.UpdatedAt = c.UpdatedAt.UTC()
		if c.ResolvedAt != nil {
			ts := c.ResolvedAt.UTC()
			c.ResolvedAt = &ts
		}
		out.Items = append(out.Items, c)
	}
	return out, rows.Err()
}
func (r *pgRepository) SupportDetail(ctx context.Context, id string) (supportCase, error) {
	var out supportCase
	var raw []byte
	err := r.read.QueryRow(ctx, `SELECT row_to_json(s) FROM (SELECT `+supportReadColumns+` FROM `+supportView+` WHERE id=$1::uuid) s`, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, admincommand.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	if out.ResolvedAt != nil {
		ts := out.ResolvedAt.UTC()
		out.ResolvedAt = &ts
	}
	return out, err
}
func (r *pgRepository) SupportHistory(ctx context.Context, id string, q supportQuery) (supportHistory, error) {
	out := supportHistory{Availability: "available", Items: []supportEvent{}, Limit: q.Limit, Offset: q.Offset}
	var exists bool
	if err := r.read.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+supportView+` WHERE id=$1::uuid)`, id).Scan(&exists); err != nil {
		return out, err
	}
	if !exists {
		return out, admincommand.ErrNotFound
	}
	rows, err := r.read.Query(ctx, `SELECT case_id::text,version,kind,operator_subject::text,status,priority,coalesce(assignee::text,''),resolution_code,created_at FROM public.platform_admin_support_events_v1 WHERE case_id=$1::uuid ORDER BY version ASC LIMIT $2 OFFSET $3`, id, q.Limit, q.Offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var e supportEvent
		if err = rows.Scan(&e.CaseID, &e.Version, &e.Kind, &e.OperatorSubject, &e.Status, &e.Priority, &e.Assignee, &e.ResolutionCode, &e.CreatedAt); err != nil {
			return out, err
		}
		e.CreatedAt = e.CreatedAt.UTC()
		out.Items = append(out.Items, e)
	}
	return out, rows.Err()
}
func (r *pgRepository) SupportSummary(ctx context.Context, q supportQuery) (supportSummary, error) {
	out := supportSummary{Availability: "available"}
	err := r.read.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE status='new'),count(*) FILTER(WHERE status='open'),count(*) FILTER(WHERE status='pending'),count(*) FILTER(WHERE status='resolved'),count(*) FILTER(WHERE status='closed') FROM `+supportView+supportFilter, supportArgs(q)...).Scan(&out.Total, &out.New, &out.Open, &out.Pending, &out.Resolved, &out.Closed)
	return out, err
}
