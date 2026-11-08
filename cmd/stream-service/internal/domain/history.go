package domain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// History window and page limits. The window is bounded so a request can never scan a tenant's whole history.
const (
	HistoryDefaultWindow = 90 * 24 * time.Hour
	HistoryMaxWindow     = 366 * 24 * time.Hour
	HistoryDefaultLimit  = 20
	HistoryMaxLimit      = 100
)

// EndReason is a stable, closed set that the Web translates; EndReasonLabel is the Vietnamese phrase for people.
type EndReason string

const (
	EndReasonNormal          EndReason = "normal_end"
	EndReasonMerchantStop    EndReason = "merchant_emergency_end"
	EndReasonCreditExhausted EndReason = "entitlement_exhausted"
	EndReasonCanceledBefore  EndReason = "pre_live_cancel"
	EndReasonSystemError     EndReason = "system_error"
	EndReasonPlatformError   EndReason = "platform_error"
	EndReasonMediaError      EndReason = "media_error"
	EndReasonControlLost     EndReason = "control_lost"
	EndReasonSafety          EndReason = "safety_stop"
	EndReasonCleanup         EndReason = "cleanup_error"
	EndReasonUnknown         EndReason = "unknown"
	EndReasonNotEnded        EndReason = "not_ended"
)

type endReasonText struct{ label, nextStep string }

var endReasonTexts = map[EndReason]endReasonText{
	EndReasonNormal:          {"Kết thúc bình thường", ""},
	EndReasonMerchantStop:    {"Bạn đã dừng khẩn cấp", ""},
	EndReasonCreditExhausted: {"Hết phút live", "Mua thêm phút live rồi tạo phiên mới."},
	EndReasonCanceledBefore:  {"Đã huỷ trước khi phát", ""},
	EndReasonSystemError:     {"Lỗi hệ thống trong lúc phát", "Hãy tạo phiên mới. Nếu lặp lại, liên hệ hỗ trợ."},
	EndReasonPlatformError:   {"Facebook ngắt hoặc từ chối luồng phát", "Kiểm tra kết nối Page rồi tạo phiên mới."},
	EndReasonMediaError:      {"Lỗi luồng hình hoặc tiếng", "Hãy tạo phiên mới. Nếu lặp lại, liên hệ hỗ trợ."},
	EndReasonControlLost:     {"Mất kết nối điều khiển phiên", "Hãy tạo phiên mới."},
	EndReasonSafety:          {"Dừng để đảm bảo an toàn nội dung", "Xem lại kịch bản và sản phẩm rồi tạo phiên mới."},
	EndReasonCleanup:         {"Lỗi khi dọn dẹp sau phiên", "Phiên đã kết thúc. Nếu Page còn hiện live, liên hệ hỗ trợ."},
	EndReasonUnknown:         {"Không rõ lý do", "Nếu cần, liên hệ hỗ trợ kèm thời gian của phiên."},
	EndReasonNotEnded:        {"Chưa kết thúc", ""},
}

func (r EndReason) Label() string    { return endReasonTexts[r].label }
func (r EndReason) NextStep() string { return endReasonTexts[r].nextStep }

// ClassifyEndReason maps the terminal record (when there is one) and the session status to the closed set.
// Anything it does not recognize is EndReasonUnknown, never an invented reason.
func ClassifyEndReason(status StreamStatus, terminalReason, failureClass string) EndReason {
	switch strings.TrimSpace(terminalReason) {
	case "normal_end":
		return EndReasonNormal
	case "merchant_emergency_end":
		return EndReasonMerchantStop
	case "entitlement_exhausted":
		return EndReasonCreditExhausted
	case "pre_live_cancel":
		return EndReasonCanceledBefore
	case "execution_failed":
		switch failureClass {
		case "runtime_lost", "runtime_error":
			return EndReasonSystemError
		case "platform_failed":
			return EndReasonPlatformError
		case "media_failed":
			return EndReasonMediaError
		case "control_lost":
			return EndReasonControlLost
		case "safety_failed":
			return EndReasonSafety
		case "cleanup_failed":
			return EndReasonCleanup
		}
		return EndReasonUnknown
	case "":
		// no terminal record: only the status can say whether the session is over
		switch status {
		case StatusEnded, StatusCanceled, StatusFailed:
			return EndReasonUnknown
		}
		return EndReasonNotEnded
	}
	return EndReasonUnknown
}

// HistoryItem is one session of the merchant's history. Pointer fields are nil when the source has no value:
// the Web shows "chưa có dữ liệu" for nil, never 0.
type HistoryItem struct {
	ID                 string       `json:"id"`
	Title              string       `json:"title"`
	Status             StreamStatus `json:"status"`
	PlatformConnection string       `json:"platform_connection_id,omitempty"`
	PageName           *string      `json:"page_name"`
	StartedAt          *time.Time   `json:"started_at"`
	EndedAt            *time.Time   `json:"ended_at"`
	ScheduledStartAt   time.Time    `json:"scheduled_start_at"`
	DurationMS         *int64       `json:"duration_ms"`
	WentLive           bool         `json:"went_live"`
	EndReason          EndReason    `json:"end_reason"`
	EndReasonLabel     string       `json:"end_reason_label"`
	NextStep           string       `json:"next_step,omitempty"`
	CreditUsedMS       *int64       `json:"credit_used_ms"`
	SortAt             time.Time    `json:"-"` // stable keyset/filter clock, never shown
	DisplayAt          time.Time    `json:"display_at"`
	TimeKind           string       `json:"time_kind"`
}

// HistorySummary covers the same window and filter as the list (not just the current page). The *Unknown counts
// say how many sessions lacked the measure, so a total is never presented as complete when it is not.
type HistorySummary struct {
	Sessions          int64    `json:"sessions"`
	FinishedSessions  int64    `json:"finished_sessions"`
	NormalEndSessions int64    `json:"normal_end_sessions"`
	NormalEndRate     *float64 `json:"normal_end_rate"`
	LiveDurationMS    *int64   `json:"live_duration_ms"`
	DurationUnknown   int64    `json:"duration_unknown_sessions"`
	CreditUsedMS      *int64   `json:"credit_used_ms"`
	CreditUnknown     int64    `json:"credit_unknown_sessions"`
	// NotMeasured lists what no source measures yet, so the Web states it instead of showing zeros.
	NotMeasured []string `json:"not_measured"`
}

type HistoryFilter struct {
	TenantID string
	From, To time.Time
	Status   StreamStatus // "" = all
	Limit    int
	Cursor   *HistoryCursor
}

type HistoryResult struct {
	Items      []*HistoryItem  `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
	Summary    *HistorySummary `json:"summary"`
	From       time.Time       `json:"from"`
	To         time.Time       `json:"to"`
}

type HistoryRepository interface {
	ListHistory(ctx context.Context, filter HistoryFilter) (*HistoryResult, error)
}

// HistoryCursor is the keyset position (sort time, id) of the last item of the previous page.
type HistoryCursor struct {
	SortAt time.Time
	ID     string
}

var ErrInvalidHistoryQuery = errors.New("invalid history query")

// ErrStaleHistoryCursor marks a cursor from before the current sort-clock definition (no "v2" prefix).
var ErrStaleHistoryCursor = errors.New("stale history cursor")

const historyCursorVersion = "v2"

func (c HistoryCursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(historyCursorVersion + "|" + c.SortAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID))
}

func DecodeHistoryCursor(raw string) (*HistoryCursor, error) {
	if raw == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: cursor", ErrInvalidHistoryQuery)
	}
	parts := strings.SplitN(string(b), "|", 3)
	if len(parts) != 3 || parts[0] != historyCursorVersion {
		// Old cursors were "time|id" under a different sort clock; applying them would silently drop rows.
		return nil, ErrStaleHistoryCursor
	}
	parts = parts[1:]
	if _, err := uuid.Parse(parts[1]); err != nil || len(parts[1]) != 36 {
		return nil, fmt.Errorf("%w: cursor", ErrInvalidHistoryQuery)
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: cursor", ErrInvalidHistoryQuery)
	}
	return &HistoryCursor{SortAt: at.UTC(), ID: parts[1]}, nil
}

// NormalizeHistoryFilter applies defaults and bounds. The window defaults to the last 90 days and never exceeds 366.
func NormalizeHistoryFilter(f HistoryFilter, now time.Time) (HistoryFilter, error) {
	if f.To.IsZero() {
		f.To = now
	}
	if f.From.IsZero() {
		f.From = f.To.Add(-HistoryDefaultWindow)
	}
	if !f.From.Before(f.To) || f.To.Sub(f.From) > HistoryMaxWindow {
		return f, fmt.Errorf("%w: window must be positive and at most 366 days", ErrInvalidHistoryQuery)
	}
	if f.Limit <= 0 {
		f.Limit = HistoryDefaultLimit
	}
	if f.Limit > HistoryMaxLimit {
		f.Limit = HistoryMaxLimit
	}
	switch f.Status {
	case "", StatusEnded, StatusFailed, StatusCanceled, StatusLive:
	default:
		return f, fmt.Errorf("%w: status", ErrInvalidHistoryQuery)
	}
	return f, nil
}
