package httpdelivery

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

func TestMediaErrorsMapToDocumentedStatusAndCode(t *testing.T) {
	h := &Handler{}
	cases := map[error][2]any{
		domain.ErrUnitsInsufficient:                        {409, "PHOTO_UNITS_INSUFFICIENT"},
		&domain.InsufficientUnitsError{Kind: "video"}:      {409, "VIDEO_UNITS_INSUFFICIENT"},
		&domain.InsufficientUnitsError{Kind: "photo"}:      {409, "PHOTO_UNITS_INSUFFICIENT"},
		domain.ErrIdempotencyConflict:                      {409, "IDEMPOTENCY_CONFLICT"},
		domain.ErrAlreadyClaimed:                           {409, "ORDER_ALREADY_CLAIMED"},
		domain.ErrStateConflict:                            {409, "ORDER_STATE_CONFLICT"},
		domain.ErrFixWindowClosed:                          {409, "FIX_WINDOW_CLOSED"},
		domain.ErrFixAlreadyRequested:                      {409, "FIX_ALREADY_REQUESTED"},
		domain.ErrFileInvalid:                              {422, "FILE_INVALID"},
		domain.ErrFileExpired:                              {410, "FILE_EXPIRED"},
		domain.ErrStorageUnavailable:                       {503, "STORAGE_UNAVAILABLE"},
		domain.ErrUnitsUnavailable:                         {503, "UNITS_UNAVAILABLE"},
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

// Through the real router (auth + workspace middleware), with the feature off: every route but /config is a 404 with the
// documented code, config says disabled, and an unauthenticated caller still gets 401 first.
func TestMediaRoutesThroughTheRouterAre404WhenTheFeatureIsOff(t *testing.T) {
	const secret = "0123456789abcdef0123456789abcdef"
	tenant := "11111111-1111-4111-8111-111111111111"
	now := time.Now()
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: "u", IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute))},
		TokenType: "access", UserID: "u", TenantIDs: []string{tenant}, TenantRoles: map[string]string{tenant: "owner"}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, config.JWTConfig{Secret: secret}).WithMediaOrders(usecase.NewMediaOrders(nil, nil, nil, usecase.MediaOrdersConfig{Enabled: false}, nil))
	router := chi.NewRouter()
	h.RegisterRoutes(router)
	base := "/api/v1/workspaces/" + tenant + "/media-orders"
	call := func(method, path string, authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		if authed {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	for _, c := range []struct{ method, path string }{
		{"POST", base + "/uploads"}, {"POST", base}, {"GET", base}, {"GET", base + "/" + tenant},
		{"GET", base + "/" + tenant + "/files/" + tenant + "/download"}, {"POST", base + "/" + tenant + "/cancel"},
		{"POST", base + "/" + tenant + "/reply"}, {"POST", base + "/" + tenant + "/fix-request"},
	} {
		rec := call(c.method, c.path, true)
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), "MEDIA_ORDERS_DISABLED") {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	if rec := call("GET", base+"/config", true); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Errorf("config: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call("GET", base, false); rec.Code != 401 {
		t.Errorf("unauthenticated: %d", rec.Code)
	}
}

// A short balance answers with the kind that was short, in the customer's words, and never says credit.
func TestShortUnitBalanceNamesTheKind(t *testing.T) {
	h := &Handler{}
	for kind, want := range map[string]string{"photo": "lượt tạo ảnh", "video": "lượt tạo video"} {
		rec := httptest.NewRecorder()
		h.mediaError(rec, httptest.NewRequest("POST", "/", nil), &domain.InsufficientUnitsError{Kind: kind})
		body := rec.Body.String()
		if rec.Code != 409 || !strings.Contains(body, want) || !strings.Contains(body, strings.ToUpper(kind)+"_UNITS_INSUFFICIENT") || strings.Contains(strings.ToLower(body), "credit") {
			t.Errorf("%s: %d %s", kind, rec.Code, body)
		}
	}
}
