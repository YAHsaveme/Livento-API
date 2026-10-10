package usecase

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"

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

// classifyProviderError maps err to a providerFailure. Matching on free text is used only to
// choose a class (the text itself is dropped).
func classifyProviderError(err error) providerFailure {
	var te twirp.Error
	var ne net.Error
	switch {
	case err == nil:
		return providerFailure{}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return providerFailure{Class: "timeout"}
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
		// LiveKit Cloud can report quota/limit exhaustion with a generic code.
		if f.Class != "quota_exceeded" && textHasQuota(te.Msg()) {
			f.Class = "quota_exceeded"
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

func textHasQuota(s string) bool {
	t := strings.ToLower(s)
	for _, w := range []string{"quota", "resource exhausted", "resource_exhausted", "limit exceeded", "too many requests", "rate limit", "usage limit", "concurrent"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}
