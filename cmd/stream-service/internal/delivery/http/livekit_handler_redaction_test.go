package httpdelivery

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// F1: an error that echoes an RTMPS destination is never returned in an API response.
func TestLiveKitErrorResponsesNeverEchoTheStreamDestination(t *testing.T) {
	key := strings.Repeat("kq9z", 8) // built at run time: no key-shaped literal in the source
	echo := "rtmps://live-api-s.facebook.com:443/rtmp/" + key + "?s_bl=1&a=" + key
	for _, err := range []error{
		fmt.Errorf("%w: egress EG_1: %s", domain.ErrEgressStopFailed, echo),
		fmt.Errorf("%w: %s", domain.ErrBroadcastDestinationUnavailable, echo),
		fmt.Errorf("livekit: start failed: %s", echo),
	} {
		rec := httptest.NewRecorder()
		(&LiveKitRuntimeHandler{}).handleLiveKitError(rec, httptest.NewRequest(http.MethodPost, "/", nil), err)
		body := rec.Body.String()
		if strings.Contains(body, key) || strings.Contains(body, "rtmps://") || rec.Code < 400 {
			t.Errorf("status %d body %q", rec.Code, body)
		}
	}
}
