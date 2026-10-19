package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// USD->VND reference rate from a Frankfurter v2 compatible provider
// (GET /v2/rate/{base}/{quote} -> {date, base, quote, rate}). The value is a
// reference for display only: it never feeds stored revenue, billing or any
// other computed metric. There is no built-in rate and no silent fallback; a
// missing, invalid or expired observation is reported as unknown.
const (
	fxBase, fxQuote     = "USD", "VND"
	fxProviderName      = "frankfurter"
	fxPurpose           = "reference_display_only"
	fxRounding          = "half_up_to_integer_vnd"
	fxRefreshAfter      = time.Hour
	fxFailureBackoff    = time.Minute
	fxAvailableFor      = 6 * time.Hour
	fxStaleFor          = 7 * 24 * time.Hour
	fxMaxProviderLag    = 5 * 24 * time.Hour // weekends and bank holidays publish no new rate
	fxMaxBody           = 64 << 10
	fxMaxAmounts        = 20
	fxDefaultTimeout    = 3 * time.Second
	fxReasonNotConfig   = "fx_provider_not_configured"
	fxReasonUnavailable = "fx_provider_unavailable"
	fxReasonInvalid     = "fx_provider_invalid_response"
	fxReasonStale       = "fx_observation_stale"
	fxReasonExpired     = "fx_observation_expired"
)

var (
	fxRatePattern   = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]{1,2})?$`)
	fxAmountPattern = regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,6})?$`)
	errFXInvalid    = errors.New(fxReasonInvalid)
	errFXProvider   = errors.New(fxReasonUnavailable)
)

func normalizeFXProviderURL(raw string, production bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("FX provider URL must be an origin without credentials, query, fragment or path")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && !production && isLoopbackHost(u.Hostname()):
		// Local stub providers only; real providers are always reached over TLS.
	default:
		return "", errors.New("FX provider URL must use https (loopback http is allowed outside production)")
	}
	u.Path, u.RawPath = "", ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type fxObservation struct {
	rate         *big.Rat
	rateText     string
	providerDate time.Time
	observedAt   time.Time
}

type fxSource struct {
	sourceURL string // empty = not configured
	client    *http.Client

	fetchMu sync.Mutex // single flight: one provider call at a time

	mu       sync.Mutex
	good     *fxObservation
	failedAt time.Time
	failure  string
}

func withFXTimeout(d time.Duration) handlerOption {
	return func(h *handler) { h.fxTimeout = d }
}

func newFXSource(rawURL string, production bool, timeout time.Duration) *fxSource {
	s := &fxSource{}
	if rawURL == "" {
		return s
	}
	base, err := normalizeFXProviderURL(rawURL, production)
	if err != nil {
		return s // startup validation rejects this; never call an unvalidated URL
	}
	if timeout <= 0 || timeout > 10*time.Second {
		timeout = fxDefaultTimeout
	}
	s.sourceURL = base + "/v2/rate/" + fxBase + "/" + fxQuote
	s.client = &http.Client{
		Timeout: timeout,
		// A redirect is not the configured provider: report it unavailable.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return s
}

func (s *fxSource) needsRefresh(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.good != nil && now.Sub(s.good.observedAt) < fxRefreshAfter {
		return false
	}
	return s.failedAt.IsZero() || now.Sub(s.failedAt) >= fxFailureBackoff
}

// current refreshes at most once per interval (with failure backoff) and
// returns the last good observation plus the last refresh failure, if any.
func (s *fxSource) current(ctx context.Context, now time.Time) (*fxObservation, string) {
	if s.sourceURL == "" {
		return nil, fxReasonNotConfig
	}
	if s.needsRefresh(now) {
		s.fetchMu.Lock()
		// Re-check: a concurrent caller may have refreshed or failed meanwhile.
		if s.needsRefresh(now) {
			obs, err := s.fetch(ctx, now)
			s.mu.Lock()
			if err != nil {
				// A failed or malformed refresh never replaces a good observation.
				s.failedAt, s.failure = now, err.Error()
			} else {
				s.good, s.failedAt, s.failure = obs, time.Time{}, ""
			}
			s.mu.Unlock()
		}
		s.fetchMu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.good == nil {
		reason := s.failure
		if reason == "" {
			reason = fxReasonUnavailable
		}
		return nil, reason
	}
	obs := *s.good
	return &obs, ""
}

func (s *fxSource) fetch(ctx context.Context, now time.Time) (*fxObservation, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.sourceURL, nil)
	if err != nil {
		return nil, errFXProvider
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errFXProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, fxMaxBody))
		return nil, errFXProvider
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, fxMaxBody+1))
	if err != nil {
		return nil, errFXProvider
	}
	if len(body) > fxMaxBody {
		return nil, errFXInvalid
	}
	return parseFXBody(body, now)
}

func parseFXBody(body []byte, now time.Time) (*fxObservation, error) {
	var payload struct {
		Date  *string         `json:"date"`
		Base  *string         `json:"base"`
		Quote *string         `json:"quote"`
		Rate  json.RawMessage `json:"rate"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil, errFXInvalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errFXInvalid // trailing JSON values
	}
	if payload.Date == nil || payload.Base == nil || payload.Quote == nil || *payload.Base != fxBase || *payload.Quote != fxQuote {
		return nil, errFXInvalid
	}
	date, err := time.Parse(time.DateOnly, *payload.Date)
	// No provider publishes for a date that has not begun anywhere on Earth.
	latest, _ := time.Parse(time.DateOnly, now.UTC().Add(14*time.Hour).Format(time.DateOnly))
	if err != nil || date.Format(time.DateOnly) != *payload.Date || date.After(latest) {
		return nil, errFXInvalid
	}
	text := string(payload.Rate)
	if len(text) > 32 || !fxRatePattern.MatchString(text) {
		return nil, errFXInvalid
	}
	rate, ok := new(big.Rat).SetString(text)
	if !ok || rate.Sign() <= 0 {
		return nil, errFXInvalid
	}
	if strings.ContainsAny(text, "eE") {
		text = exactDecimal(rate)
	}
	return &fxObservation{rate: rate, rateText: text, providerDate: date, observedAt: now.UTC().Truncate(time.Second)}, nil
}

// exactDecimal renders a terminating decimal rational without rounding.
func exactDecimal(r *big.Rat) string {
	ten := big.NewRat(10, 1)
	x := new(big.Rat).Set(r)
	places := 0
	for !x.IsInt() && places < 200 {
		x.Mul(x, ten)
		places++
	}
	out := r.FloatString(places)
	if places > 0 {
		out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
	}
	return out
}

// roundHalfUp rounds a nonnegative rational to the nearest integer, halves up.
func roundHalfUp(x *big.Rat) string {
	num := new(big.Int).Mul(x.Num(), big.NewInt(2))
	num.Add(num, x.Denom())
	den := new(big.Int).Mul(x.Denom(), big.NewInt(2))
	return num.Quo(num, den).String()
}

type fxConversion struct {
	AmountUSD string  `json:"amount_usd"`
	AmountVND *string `json:"amount_vnd"`
	Rounding  string  `json:"rounding"`
}

type fxResponse struct {
	Base         string         `json:"base"`
	Quote        string         `json:"quote"`
	Rate         *string        `json:"rate"`
	Provider     string         `json:"provider"`
	SourceURL    string         `json:"source_url"`
	ProviderDate *string        `json:"provider_date"`
	ObservedAt   *string        `json:"observed_at"`
	AgeSeconds   *int64         `json:"age_seconds"`
	State        string         `json:"state"`
	Reason       *string        `json:"reason"`
	Purpose      string         `json:"purpose"`
	Conversions  []fxConversion `json:"conversions"`
}

func parseFXAmounts(raw string) ([]string, error) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, err
	}
	for k := range values {
		if k != "amount_usd" {
			return nil, errors.New("unsupported parameter")
		}
	}
	amounts := values["amount_usd"]
	if len(amounts) > fxMaxAmounts {
		return nil, errors.New("too many amounts")
	}
	for _, a := range amounts {
		if !fxAmountPattern.MatchString(a) {
			return nil, errors.New("invalid amount")
		}
	}
	return amounts, nil
}

func (h *handler) serveFX(w http.ResponseWriter, r *http.Request, subject string, now time.Time) {
	amounts, err := parseFXAmounts(r.URL.RawQuery)
	if err != nil {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "fx", Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	// The read is durable before any outbound provider call.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "fx", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	src := h.fx
	if src == nil {
		src = &fxSource{}
	}
	out := fxResponse{Base: fxBase, Quote: fxQuote, Provider: fxProviderName, SourceURL: src.sourceURL, State: "unknown", Purpose: fxPurpose,
		Conversions: make([]fxConversion, 0, len(amounts))}
	// The shared refresh must not be cut short by one caller disconnecting.
	obs, reason := src.current(context.WithoutCancel(r.Context()), now)
	if obs != nil {
		age := now.Sub(obs.observedAt)
		switch {
		case age > fxStaleFor:
			obs, reason = nil, fxReasonExpired
		case age > fxAvailableFor || now.UTC().Truncate(24*time.Hour).Sub(obs.providerDate) > fxMaxProviderLag:
			out.State, reason = "stale", fxReasonStale
		default:
			out.State, reason = "available", ""
		}
	}
	if obs != nil {
		rate, date, observed, ageSeconds := obs.rateText, obs.providerDate.Format(time.DateOnly), obs.observedAt.Format(time.RFC3339), int64(now.Sub(obs.observedAt)/time.Second)
		out.Rate, out.ProviderDate, out.ObservedAt, out.AgeSeconds = &rate, &date, &observed, &ageSeconds
	}
	if reason != "" {
		out.Reason = &reason
	}
	for _, a := range amounts {
		c := fxConversion{AmountUSD: a, Rounding: fxRounding}
		if obs != nil {
			amount, _ := new(big.Rat).SetString(a)
			vnd := roundHalfUp(amount.Mul(amount, obs.rate))
			c.AmountVND = &vnd
		}
		out.Conversions = append(out.Conversions, c)
	}
	writeJSON(w, 200, out)
}
