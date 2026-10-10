package usecase

import (
	"context"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/livento/livento/pkg/safeerr"
	"github.com/twitchtv/twirp"
)

// providerFailure is the diagnosable, secret-free description of a LiveKit / peer call failure.
// Only stable machine values are ever logged or persisted from it; provider error text is not
// (it can echo the RTMPS destination, i.e. the stream key).
type providerFailure struct {
	Class      string // quota_exceeded | unauthorized | not_found | timeout | unavailable | rejected | unknown
	Code       string // twirp code name (e.g. resource_exhausted) when the error is a twirp error, else ""
	HTTPStatus int    // HTTP status implied by the twirp code, else 0
}

// classifyProviderError maps err to a providerFailure. Authoritative structured signals (twirp
// code, upstreamError status) win; free text is used only as a fallback and only to detect an
// explicit exhaustion phrase for generic codes. The text itself is dropped.
func classifyProviderError(err error) providerFailure {
	var te twirp.Error
	var ue *upstreamError
	var ne net.Error
	switch {
	case err == nil:
		return providerFailure{}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return providerFailure{Class: "timeout"}
	case errors.As(err, &ue):
		f := providerFailure{Class: classOfHTTPStatus(ue.Status), HTTPStatus: ue.Status}
		if code := safeerr.Code(ue.Code); code != "invalid" && code != "" {
			f.Code = code
		}
		return f
	case errors.As(err, &te):
		f := providerFailure{Code: string(te.Code()), HTTPStatus: twirp.ServerHTTPStatusFromErrorCode(te.Code())}
		switch te.Code() {
		case twirp.ResourceExhausted:
			f.Class = "quota_exceeded"
		case twirp.Unauthenticated, twirp.PermissionDenied:
			f.Class = "unauthorized"
		case twirp.NotFound:
			f.Class = "not_found"
		case twirp.DeadlineExceeded:
			f.Class = "timeout"
		case twirp.Unavailable, twirp.Internal, twirp.Aborted:
			f.Class = "unavailable"
		case twirp.InvalidArgument, twirp.Malformed, twirp.FailedPrecondition, twirp.AlreadyExists,
			twirp.OutOfRange, twirp.Unimplemented:
			f.Class = "rejected"
		default:
			f.Class = "unknown"
		}
		// LiveKit Cloud can report quota exhaustion with a generic code only.
		switch te.Code() {
		case twirp.Unknown, twirp.Internal, twirp.Unavailable:
			if textHasQuota(te.Msg()) {
				f.Class = "quota_exceeded"
			}
		}
		return f
	case errors.As(err, &ne):
		if ne.Timeout() {
			return providerFailure{Class: "timeout"}
		}
		return providerFailure{Class: "unavailable"}
	}
	t := strings.ToLower(err.Error())
	switch {
	case textHasQuota(t):
		return providerFailure{Class: "quota_exceeded", HTTPStatus: http.StatusTooManyRequests}
	case strings.Contains(t, "unauthorized"), strings.Contains(t, "unauthenticated"), strings.Contains(t, "forbidden"):
		return providerFailure{Class: "unauthorized"}
	case strings.Contains(t, "not found"), strings.Contains(t, "not_found"):
		return providerFailure{Class: "not_found"}
	case strings.Contains(t, "timeout"), strings.Contains(t, "timed out"), strings.Contains(t, "deadline"):
		return providerFailure{Class: "timeout"}
	case strings.Contains(t, "unavailable"), strings.Contains(t, "refused"), strings.Contains(t, "connection"), strings.Contains(t, "eof"):
		return providerFailure{Class: "unavailable"}
	}
	return providerFailure{Class: "unknown"}
}

func classOfHTTPStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return "unauthorized"
	case status == http.StatusNotFound:
		return "not_found"
	case status == http.StatusRequestTimeout, status == http.StatusGatewayTimeout:
		return "timeout"
	case status == http.StatusTooManyRequests:
		return "quota_exceeded"
	case status >= 500 && status <= 599:
		return "unavailable"
	case status >= 400 && status <= 499:
		return "rejected"
	}
	return "unknown"
}

// http429 matches 429 only in an HTTP-status context, never as digits inside another token.
var http429 = regexp.MustCompile(`(?:\b(?:status|http|error|code)[ :=]+429\b|\b429[ :]+too many requests)`)

// textHasQuota matches explicit exhaustion phrases only.
func textHasQuota(s string) bool {
	t := strings.ToLower(s)
	if http429.MatchString(t) {
		return true
	}
	for _, w := range []string{"quota", "limit exceeded", "exceeded free tier", "exceeded your", "too many requests", "resource exhausted", "resource_exhausted", "rate limit", "usage limit"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}
