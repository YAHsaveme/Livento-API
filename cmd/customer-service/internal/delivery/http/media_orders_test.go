package httpdelivery

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
)

func TestMediaErrorsMapToDocumentedStatusAndCode(t *testing.T) {
	h := &Handler{}
	cases := map[error][2]any{
		domain.ErrCreditInsufficient:                       {409, "CREDIT_INSUFFICIENT"},
		domain.ErrIdempotencyConflict:                      {409, "IDEMPOTENCY_CONFLICT"},
		domain.ErrAlreadyClaimed:                           {409, "ORDER_ALREADY_CLAIMED"},
		domain.ErrStateConflict:                            {409, "ORDER_STATE_CONFLICT"},
		domain.ErrFixWindowClosed:                          {409, "FIX_WINDOW_CLOSED"},
		domain.ErrFixAlreadyRequested:                      {409, "FIX_ALREADY_REQUESTED"},
		domain.ErrFileInvalid:                              {422, "FILE_INVALID"},
		domain.ErrFileExpired:                              {410, "FILE_EXPIRED"},
		domain.ErrStorageUnavailable:                       {503, "STORAGE_UNAVAILABLE"},
		domain.ErrCreditUnavailable:                        {503, "CREDIT_UNAVAILABLE"},
		domain.ErrMediaDisabled:                            {404, "MEDIA_ORDERS_DISABLED"},
		domain.ErrNotFound:                                 {404, "NOT_FOUND"},
		&domain.FieldError{Field: "quantity", Reason: "x"}: {400, "VALIDATION_ERROR"},
		errors.New("boom"):                                 {500, "INTERNAL_ERROR"},
	}
	for err, want := range cases {
		rec := httptest.NewRecorder()
		h.mediaError(rec, httptest.NewRequest("GET", "/", nil), err)
		var body struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != want[0] || body.Error.Code != want[1] {
			t.Errorf("%v: got %d %s want %v", err, rec.Code, body.Error.Code, want)
		}
	}
}

func TestMediaRoutesAnswer404WhenTheFeatureIsOff(t *testing.T) {
	h := (&Handler{}).WithMediaOrders(usecase.NewMediaOrders(nil, nil, nil, usecase.MediaOrdersConfig{Enabled: false}, nil))
	r := chi.NewRouter()
	h.registerMediaOrders(r)
	// The team group is behind the internal secret, so only the gate is exercised here.
	rec := httptest.NewRecorder()
	h.mediaGate(func(http.ResponseWriter, *http.Request) { t.Fatal("handler must not run") })(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 404 {
		t.Fatalf("%d", rec.Code)
	}
	cfg := httptest.NewRecorder()
	h.mediaConfig(cfg, httptest.NewRequest("GET", "/", nil))
	if cfg.Code != 200 || cfg.Body.String() == "" {
		t.Fatalf("config must stay readable when off: %d", cfg.Code)
	}
}

func TestMediaQueryParsingRejectsUnknownAndOutOfRange(t *testing.T) {
	for raw, ok := range map[string]bool{"limit=10&offset=5": true, "": true, "limit=0": false, "limit=101": false, "offset=-1": false, "x=1": false, "limit=1&limit=2": false} {
		q := httptest.NewRequest("GET", "/?"+raw, nil).URL.Query()
		if _, _, got := mediaPaging(q); got != ok {
			t.Errorf("%q: got %v want %v", raw, got, ok)
		}
	}
	if _, ok := mediaStatusFilter("new,needs_info"); !ok {
		t.Error("valid statuses")
	}
	if _, ok := mediaStatusFilter("new,bogus"); ok {
		t.Error("unknown status")
	}
}
