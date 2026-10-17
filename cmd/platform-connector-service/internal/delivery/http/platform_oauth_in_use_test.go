package httpdelivery

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestDisconnectOfAPageInUseIsAConflictWithAClearCode(t *testing.T) {
	rec := httptest.NewRecorder()
	(&PlatformOAuthHandler{}).writeError(rec, httptest.NewRequest(http.MethodDelete, "/x", nil), domain.ErrConnectionInUse)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "PAGE_IN_USE") {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}
