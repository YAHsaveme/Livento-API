package repository_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	delivery "github.com/livento/livento/cmd/customer-service/internal/delivery/http"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
)

func TestCustomerContactFeedbackHTTPPostgres(t *testing.T) {
	f := inboxDB(t)
	cfg := config.JWTConfig{Secret: "feedback-test-only"}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": f.user, "token_type": "access", "tenant_ids": []string{f.tenant, f.other}, "tenant_roles": map[string]string{f.tenant: "owner", f.other: "owner"}, "exp": time.Now().Add(time.Hour).Unix()}).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	makeRouter := func() *chi.Mux {
		r := chi.NewRouter()
		delivery.NewHandler(usecase.NewCustomerUsecase(f.repo, nil, nil, nil, usecase.Config{}), cfg).RegisterRoutes(r)
		return r
	}
	r := makeRouter()
	call := func(method, path, body, key, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	t.Run("contact_read", func(t *testing.T) {
		if w := call("GET", "/api/v1/customer/profile/contact", "", "", token); w.Code != 200 {
			t.Fatalf("contact route %d %s", w.Code, w.Body)
		}
	})
	path := "/api/v1/workspaces/" + f.tenant + "/customer/feedback"
	in := `{"category":"product","message":"Góp ý 😊"}`
	if w := call("POST", path, in, "", ""); w.Code != 401 {
		t.Fatalf("auth %d %s", w.Code, w.Body)
	}
	if w := call("POST", path, in, "retry-http-1", token); w.Code != 201 || !strings.Contains(w.Body.String(), `"allow_follow_up":false`) {
		t.Fatalf("create %d %s", w.Code, w.Body)
	}
	if w := call("POST", path, in, "retry-http-1", token); w.Code != 200 {
		t.Fatalf("retry %d %s", w.Code, w.Body)
	}
	if w := call("POST", "/api/v1/workspaces/"+f.other+"/customer/feedback", in, "", token); w.Code != 403 {
		t.Fatalf("membership %d %s", w.Code, w.Body)
	}
	for _, body := range []string{`{"category":"other","message":"a"}`, `{"category":"other","message":"okay","rating":6}`, `{"category":"other","message":"okay","status":"closed"}`, `{"category":"other","message":"` + strings.Repeat("x", 66000) + `"}`} {
		r = makeRouter()
		if w := call("POST", path, body, "", token); w.Code != 400 {
			t.Fatalf("validation %d %s", w.Code, w.Body)
		}
	}
	r = makeRouter()
	for i := 0; i < 4; i++ {
		if w := call("POST", path, in, "", token); w.Code != 201 {
			t.Fatalf("quota %d %s", w.Code, w.Body)
		}
	}
	if w := call("POST", path, in, "", token); w.Code != 429 || !strings.Contains(w.Body.String(), "RATE_LIMITED") {
		t.Fatalf("limit %d %s", w.Code, w.Body)
	}
	profile := "/api/v1/customer/profile/contact"
	if w := call("GET", profile, "", "", token); w.Code != 200 || !strings.Contains(w.Body.String(), `"survey_email_consent":"unknown"`) {
		t.Fatalf("profile %d %s", w.Code, w.Body)
	}
	if w := call("PUT", profile, `{"phone_e164":null,"survey_email_consent":"opted_in","survey_phone_consent":"unknown"}`, "", token); w.Code != 200 {
		t.Fatalf("update %d %s", w.Code, w.Body)
	}
	if w := call("PUT", profile, `{"phone_e164":"0901234567","survey_email_consent":"opted_in","survey_phone_consent":"opted_in"}`, "", token); w.Code != 400 || !strings.Contains(w.Body.String(), "PHONE_VERIFICATION_REQUIRED") {
		t.Fatalf("verify %d %s", w.Code, w.Body)
	}
}
