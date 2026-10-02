package usecase

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/livento/livento/pkg/safeerr"
	"github.com/twitchtv/twirp"
)

// Provider errors (LiveKit, internal HTTP peers) may echo the failed request, and a failed egress
// start echoes its RTMPS destination, i.e. the stream key. Nothing below the usecase boundary is
// persisted, logged or returned raw: it is mapped to a stable class plus a bounded redacted detail.

// egressErrClass maps err to provider_unavailable, provider_rejected, timeout, not_found or unknown.
func egressErrClass(err error) string {
	var te twirp.Error
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	case errors.As(err, &te):
		switch te.Code() {
		case twirp.NotFound:
			return "not_found"
		case twirp.DeadlineExceeded:
			return "timeout"
		case twirp.InvalidArgument, twirp.PermissionDenied, twirp.Unauthenticated, twirp.FailedPrecondition,
			twirp.AlreadyExists, twirp.ResourceExhausted, twirp.Unimplemented, twirp.OutOfRange, twirp.Malformed:
			return "provider_rejected"
		case twirp.Unavailable, twirp.Internal, twirp.Aborted:
			return "provider_unavailable"
		}
		return "unknown"
	case errors.As(err, &ne):
		if ne.Timeout() {
			return "timeout"
		}
		return "provider_unavailable"
	case strings.Contains(strings.ToLower(err.Error()), "not found"):
		return "not_found"
	case strings.Contains(strings.ToLower(err.Error()), "unavailable"):
		return "provider_unavailable"
	}
	return "unknown"
}

// egressErrText is what may be stored in a ledger column, logged at info level or above, or returned:
// the stable class ONLY. No free provider text crosses a durable or public boundary.
func egressErrText(err error) string {
	return egressErrClass(err)
}

// debugDetail is the redacted provider detail for debug-level logs only.
func debugDetail(err error) string { return safeerr.Detail(err) }
