package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	analyticsInternalPrefix = "/internal/v1/platform-admin/analytics"
	analyticsSecretHeader   = "X-Livento-Platform-Admin-Secret"
	analyticsMaxBodyBytes   = 1 << 20
)

var errAnalyticsUnavailable = errors.New("platform analytics unavailable")

// errAnalyticsNotEnabled: the producer answered 404 because the capability is switched off.
var errAnalyticsNotEnabled = errors.New("platform analytics not enabled")

type analyticsReader interface {
	Surface(context.Context, string, time.Time, time.Time, string) (AnalyticsSurfaceReport, error)
	Realtime(context.Context) (AnalyticsRealtimeReport, error)
	Geography(context.Context, time.Time, time.Time, string) (AnalyticsGeographyReport, error)
	DataQuality(context.Context, time.Time, time.Time, string) (AnalyticsDataQualityReport, error)
	UserActivity(context.Context, []string, time.Time, time.Time) (AnalyticsUserActivityReport, error)
}

type analyticsClient struct {
	base   string
	secret string
	http   *http.Client
}

func normalizeAnalyticsBaseURL(raw string, production bool) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("analytics base URL must be an origin without credentials, query, fragment or path")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("analytics base URL must use http or https")
	}
	if production && u.Scheme != "https" {
		// The service-name endpoint is the one explicitly approved cleartext hop for
		// private container/service discovery. Public or arbitrary HTTP is rejected.
		if u.Hostname() != "analytics-service" || u.Port() != "8009" {
			return "", errors.New("production analytics endpoint must use https or the approved analytics-service internal endpoint")
		}
	}
	u.Path, u.RawPath = "", ""
	return strings.TrimRight(u.String(), "/"), nil
}

func newAnalyticsClient(baseURL, secret string, timeout time.Duration) (*analyticsClient, error) {
	base, err := normalizeAnalyticsBaseURL(baseURL, false)
	if err != nil {
		return nil, err
	}
	if len(secret) < 32 || strings.TrimSpace(secret) != secret {
		return nil, errors.New("analytics internal secret is invalid")
	}
	if timeout <= 0 || timeout > 5*time.Second {
		timeout = 3 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Internal service credentials must never be forwarded to an ambient HTTP(S)
	// proxy configured on the host. The endpoint is operator-configured directly.
	transport.Proxy = nil
	return &analyticsClient{
		base: base, secret: secret,
		http: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

type analyticsEnvelope[T any] struct {
	Success bool `json:"success"`
	Data    T    `json:"data"`
}

func (c *analyticsClient) request(ctx context.Context, method, path string, query url.Values, input, output any) error {
	return c.requestWith(ctx, method, path, query, input, output, false)
}

// requestWith: bareNotFoundIsOff=true reads a bare 404 as "no producer yet" (geography only); every other caller keeps bare 404 = outage.
func (c *analyticsClient) requestWith(ctx context.Context, method, path string, query url.Values, input, output any, bareNotFoundIsOff bool) error {
	if c == nil || c.http == nil || c.base == "" || len(c.secret) < 32 {
		return errAnalyticsUnavailable
	}
	u := c.base + path
	if encoded := query.Encode(); encoded != "" {
		u += "?" + encoded
	}
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return errAnalyticsUnavailable
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return errAnalyticsUnavailable
	}
	req.Header.Set(analyticsSecretHeader, c.secret)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errAnalyticsUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Only the producer's explicit switch-off answer counts; a bare 404 (missing route, proxy) stays an outage.
		var off struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&off) == nil && off.Error.Code == "PRODUCT_USAGE_DISABLED" {
			return errAnalyticsNotEnabled
		}
		if bareNotFoundIsOff {
			return errAnalyticsNotEnabled
		}
		return errAnalyticsUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return errAnalyticsUnavailable
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errAnalyticsUnavailable
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, analyticsMaxBodyBytes+1))
	if err != nil || len(payload) > analyticsMaxBodyBytes {
		return errAnalyticsUnavailable
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return errAnalyticsUnavailable
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errAnalyticsUnavailable
	}
	return nil
}

func validAnalyticsBucket(bucket string) bool {
	switch bucket {
	case "day", "week", "month", "year":
		return true
	default:
		return false
	}
}

func validAnalyticsWindow(from, to time.Time) bool {
	return !from.IsZero() && from.Before(to) && to.Sub(from) <= 366*24*time.Hour
}

func validAvailability(value string) bool {
	switch value {
	case "available", "unknown", "unavailable", "unsupported":
		return true
	default:
		return false
	}
}

func validateMetric(m AnalyticsMetric) error {
	if err := validateConsentCoverage(m.ConsentCoverage); err != nil {
		return err
	}
	if !validAvailability(m.Availability) {
		return errAnalyticsUnavailable
	}
	if m.Availability == "available" && m.Value == nil {
		return errAnalyticsUnavailable
	}
	if m.Availability != "available" && m.Value != nil {
		return errAnalyticsUnavailable
	}
	if m.Value != nil && (math.IsNaN(*m.Value) || math.IsInf(*m.Value, 0) || *m.Value < 0) {
		return errAnalyticsUnavailable
	}
	return nil
}

func validateRanking(r AnalyticsRanking, limit int) error {
	if err := validateConsentCoverage(r.ConsentCoverage); err != nil {
		return err
	}
	if !validAvailability(r.Availability) || len(r.Items) > limit || (r.Availability != "available" && len(r.Items) > 0) {
		return errAnalyticsUnavailable
	}
	for _, item := range r.Items {
		if item.Key == "" || len(item.Key) > 256 {
			return errAnalyticsUnavailable
		}
	}
	return nil
}

func validateSummary(s AnalyticsSummary, surface string, from, to time.Time) error {
	if s.ActiveWorkspaces != nil {
		if err := validateMetric(*s.ActiveWorkspaces); err != nil {
			return err
		}
	}
	if s.Funnel != nil {
		for _, m := range []AnalyticsMetric{s.Funnel.ProjectCreate, s.Funnel.LivePrepare, s.Funnel.LiveStarted, s.Funnel.LiveSucceeded} {
			if err := validateMetric(m); err != nil {
				return err
			}
		}
	}
	if s.Surface != surface || analyticsPopulation(surface) == "" || s.Population != analyticsPopulation(surface) || !s.From.Equal(from) || !s.To.Equal(to) || s.Now.IsZero() || !validAnalyticsWindow(from, to) {
		return errAnalyticsUnavailable
	}
	for _, m := range []AnalyticsMetric{s.Users, s.Sessions, s.SessionsPerUser, s.AverageEngagedSeconds, s.ActiveNow, s.Active30m, s.DAU, s.WAU, s.MAU} {
		if err := validateMetric(m); err != nil {
			return err
		}
	}
	if surface == "website" {
		// Legacy untagged metrics retain their named field semantics. Explicit
		// metadata must agree with those units, even for unavailable metrics.
		for _, item := range []struct {
			metric     AnalyticsMetric
			population string
		}{
			{s.Users, "consented_visitor_ids"},
			{s.Sessions, "website_sessions"},
			{s.SessionsPerUser, "sessions/consented_visitor_id"},
			{s.DAU, "consented_visitor_ids"},
			{s.WAU, "consented_visitor_ids"},
			{s.MAU, "consented_visitor_ids"},
		} {
			if item.metric.Population != "" && item.metric.Population != item.population {
				return errAnalyticsUnavailable
			}
		}
	}
	observed := time.Now().UTC()
	if err := validateEngagement(s, observed); err != nil {
		return err
	}
	ttl := int64(300)
	if surface == "studio" {
		ttl = 120
	}
	if err := validateActive(s.ActiveNow, surface, ttl, s.Now, observed); err != nil {
		return err
	}
	if err := validateActive(s.Active30m, surface, 1800, s.Now, observed); err != nil {
		return err
	}
	if err := validateRanking(s.TopRoutes, 8); err != nil {
		return err
	}
	if err := validateRanking(s.TopFeatures, 8); err != nil {
		return err
	}
	if !validAvailability(s.RetentionD7.Availability) {
		return errAnalyticsUnavailable
	}
	r := s.RetentionD7
	if r.Availability != "available" && (r.CohortUsers != nil || r.ReturningUsers != nil || r.Rate != nil) {
		return errAnalyticsUnavailable
	}
	if r.Availability == "available" && (r.CohortUsers == nil || r.ReturningUsers == nil || *r.ReturningUsers > *r.CohortUsers) {
		return errAnalyticsUnavailable
	}
	if r.Rate != nil && (math.IsNaN(*r.Rate) || math.IsInf(*r.Rate, 0) || *r.Rate < 0 || *r.Rate > 1 || *r.CohortUsers == 0) {
		return errAnalyticsUnavailable
	}
	return nil
}

func (c *analyticsClient) Surface(ctx context.Context, surface string, from, to time.Time, bucket string) (AnalyticsSurfaceReport, error) {
	if (surface != "web" && surface != "studio") || !validAnalyticsBucket(bucket) || !validAnalyticsWindow(from, to) {
		return AnalyticsSurfaceReport{}, errAnalyticsUnavailable
	}
	values := url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}, "bucket": {bucket}}
	var envelope analyticsEnvelope[AnalyticsSurfaceReport]
	if err := c.request(ctx, http.MethodGet, analyticsInternalPrefix+"/"+surface, values, nil, &envelope); err != nil || !envelope.Success {
		if err == errAnalyticsNotEnabled {
			return AnalyticsSurfaceReport{}, err
		}
		return AnalyticsSurfaceReport{}, errAnalyticsUnavailable
	}
	expectedSurface := surface
	if surface == "web" {
		expectedSurface = "website"
	}
	if envelope.Data.TimeZone != businessTimeZone || envelope.Data.Bucket != bucket || envelope.Data.Series.Bucket != bucket || len(envelope.Data.Series.Points) > 367 || !validAvailability(envelope.Data.Series.Availability) || (envelope.Data.Series.Availability != "available" && len(envelope.Data.Series.Points) != 0) {
		return AnalyticsSurfaceReport{}, errAnalyticsUnavailable
	}
	if err := validateSummary(envelope.Data.Summary, expectedSurface, from.UTC(), to.UTC()); err != nil {
		return AnalyticsSurfaceReport{}, err
	}
	var previous time.Time
	for _, point := range envelope.Data.Series.Points {
		// Calendar bucket labels are the start of the bucket containing the event,
		// so the first label may precede `from` (for example midnight for a noon range).
		if point.Timestamp.IsZero() || !point.Timestamp.Equal(analyticsBucketStart(point.Timestamp, bucket)) || !point.Timestamp.Before(to) || point.Timestamp.Before(analyticsBucketStart(from, bucket)) || (!previous.IsZero() && !point.Timestamp.After(previous)) {
			return AnalyticsSurfaceReport{}, errAnalyticsUnavailable
		}
		previous = point.Timestamp
	}
	return envelope.Data, nil
}

func (c *analyticsClient) Realtime(ctx context.Context) (AnalyticsRealtimeReport, error) {
	var envelope analyticsEnvelope[AnalyticsRealtimeReport]
	if err := c.request(ctx, http.MethodGet, analyticsInternalPrefix+"/realtime", nil, nil, &envelope); err != nil || !envelope.Success || envelope.Data.Now.IsZero() {
		if err == errAnalyticsNotEnabled {
			return AnalyticsRealtimeReport{}, err
		}
		return AnalyticsRealtimeReport{}, errAnalyticsUnavailable
	}
	now := time.Now().UTC()
	if envelope.Data.StudioPopulation != analyticsPopulation("studio") || envelope.Data.Now.After(now) || now.Sub(envelope.Data.Now) >= analyticsFreshnessLimit {
		return AnalyticsRealtimeReport{}, errAnalyticsUnavailable
	}
	for _, item := range []struct {
		metric  AnalyticsMetric
		surface string
		ttl     int64
	}{
		{envelope.Data.WebsiteActive5m, "website", 300}, {envelope.Data.WebsiteActive30m, "website", 1800}, {envelope.Data.StudioOnline2m, "studio", 120},
	} {
		if err := validateActive(item.metric, item.surface, item.ttl, envelope.Data.Now, now); err != nil {
			return AnalyticsRealtimeReport{}, err
		}
	}
	return envelope.Data, nil
}

func validateGeoSurface(s AnalyticsGeographySurface, expected string, from, to time.Time) error {
	if s.Surface != expected || !s.From.Equal(from) || !s.To.Equal(to) || !validAvailability(s.Availability) || !validAvailability(s.HistoryAvailability) || len(s.Regions) > 20 {
		return errAnalyticsUnavailable
	}
	if err := validateMetric(s.Coverage); err != nil {
		return err
	}
	if s.Coverage.Value != nil && *s.Coverage.Value > 100 {
		return errAnalyticsUnavailable
	}
	if s.Availability != "available" {
		if s.Total != nil || s.Covered != nil || s.Unknown != nil || len(s.Regions) != 0 || s.Coverage.Value != nil {
			return errAnalyticsUnavailable
		}
		return nil
	}
	if s.Total == nil || s.Covered == nil || *s.Covered > *s.Total {
		return errAnalyticsUnavailable
	}
	if *s.Covered > 0 && s.Source != "trusted_server_coarse_geo" {
		return errAnalyticsUnavailable
	}
	unknown := *s.Total - *s.Covered
	if s.Unknown != nil && *s.Unknown != unknown {
		return errAnalyticsUnavailable
	}
	if *s.Total == 0 {
		if s.Coverage.Value != nil {
			return errAnalyticsUnavailable
		}
	} else {
		want := 100 * float64(*s.Covered) / float64(*s.Total)
		if s.Coverage.Value == nil || math.Abs(*s.Coverage.Value-want) > 1e-9 {
			return errAnalyticsUnavailable
		}
	}
	// Regions are a top-20 subset, not necessarily the entire denominator.
	// Consume each partition's remaining evidence to avoid uint64 sum overflow.
	resolvedRemaining, unknownRemaining := *s.Covered, unknown
	for _, region := range s.Regions {
		if len(region.CountryCode) > 7 || len(region.RegionCode) > 16 || len(region.RegionName) > 120 || len(region.AccuracyClass) > 16 {
			return errAnalyticsUnavailable
		}
		remaining := &resolvedRemaining
		// The producer counts only resolved regions as covered; a country-only
		// group remains Unknown for region coverage and must stay visible.
		if region.RegionCode == "Unknown" {
			if region.AccuracyClass != "unknown" && region.AccuracyClass != "country" {
				return errAnalyticsUnavailable
			}
			remaining = &unknownRemaining
		} else if region.RegionCode == "" || region.CountryCode == "" || region.CountryCode == "Unknown" || s.Source != "trusted_server_coarse_geo" || (region.AccuracyClass != "region" && region.AccuracyClass != "province") {
			return errAnalyticsUnavailable
		}
		if region.Events > *remaining {
			return errAnalyticsUnavailable
		}
		*remaining -= region.Events
	}
	return nil
}

func (c *analyticsClient) Geography(ctx context.Context, from, to time.Time, bucket string) (AnalyticsGeographyReport, error) {
	if !validAnalyticsWindow(from, to) || !validAnalyticsBucket(bucket) {
		return AnalyticsGeographyReport{}, errAnalyticsUnavailable
	}
	values := url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}, "bucket": {bucket}}
	var envelope analyticsEnvelope[AnalyticsGeographyReport]
	// ponytail: no geography producer exists yet, so any 404 means "not enabled"; drop the flag when the producer ships.
	if err := c.requestWith(ctx, http.MethodGet, analyticsInternalPrefix+"/geography", values, nil, &envelope, true); err != nil || !envelope.Success {
		if err == errAnalyticsNotEnabled {
			return AnalyticsGeographyReport{}, err
		}
		return AnalyticsGeographyReport{}, errAnalyticsUnavailable
	}
	if err := validateGeoSurface(envelope.Data.Website, "website", from.UTC(), to.UTC()); err != nil {
		return AnalyticsGeographyReport{}, err
	}
	if err := validateGeoSurface(envelope.Data.Studio, "studio", from.UTC(), to.UTC()); err != nil {
		return AnalyticsGeographyReport{}, err
	}
	return envelope.Data, nil
}

func validateTimestamp(t AnalyticsTimestamp) error {
	if !validAvailability(t.Availability) || (t.Availability == "available") != (t.Value != nil) {
		return errAnalyticsUnavailable
	}
	return nil
}

func validateQualitySurface(s AnalyticsQualitySurface, expected string, from, to time.Time) error {
	if s.Surface != expected || !s.From.Equal(from) || !s.To.Equal(to) {
		return errAnalyticsUnavailable
	}
	if err := validateTimestamp(s.LatestIngested); err != nil {
		return err
	}
	if err := validateTimestamp(s.LatestOccurred); err != nil {
		return err
	}
	for _, m := range []AnalyticsMetric{s.Freshness, s.IngestionLag, s.HeartbeatProducer, s.GeoCoverage, s.ConsentedCoverage, s.DuplicateEvents, s.RejectedEvents} {
		if err := validateMetric(m); err != nil {
			return err
		}
	}
	if (s.GeoCoverage.Value != nil && *s.GeoCoverage.Value > 100) || (s.HeartbeatProducer.Value != nil && *s.HeartbeatProducer.Value > 1) {
		return errAnalyticsUnavailable
	}
	return nil
}

func (c *analyticsClient) DataQuality(ctx context.Context, from, to time.Time, bucket string) (AnalyticsDataQualityReport, error) {
	if !validAnalyticsWindow(from, to) || !validAnalyticsBucket(bucket) {
		return AnalyticsDataQualityReport{}, errAnalyticsUnavailable
	}
	values := url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}, "bucket": {bucket}}
	var envelope analyticsEnvelope[AnalyticsDataQualityReport]
	if err := c.request(ctx, http.MethodGet, analyticsInternalPrefix+"/data-quality", values, nil, &envelope); err != nil || !envelope.Success {
		return AnalyticsDataQualityReport{}, errAnalyticsUnavailable
	}
	if err := validateQualitySurface(envelope.Data.Website, "website", from.UTC(), to.UTC()); err != nil {
		return AnalyticsDataQualityReport{}, err
	}
	if err := validateQualitySurface(envelope.Data.Studio, "studio", from.UTC(), to.UTC()); err != nil {
		return AnalyticsDataQualityReport{}, err
	}
	return envelope.Data, nil
}

func normalizeActivityIDs(ids []string) ([]string, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, errAnalyticsUnavailable
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil || id == uuid.Nil || id.String() != strings.ToLower(strings.TrimSpace(raw)) {
			return nil, errAnalyticsUnavailable
		}
		canonical := id.String()
		if _, ok := seen[canonical]; ok {
			return nil, errAnalyticsUnavailable
		}
		seen[canonical] = struct{}{}
		out = append(out, canonical)
	}
	return out, nil
}

func (c *analyticsClient) UserActivity(ctx context.Context, ids []string, from, to time.Time) (AnalyticsUserActivityReport, error) {
	ids, err := normalizeActivityIDs(ids)
	if err != nil || !validAnalyticsWindow(from, to) {
		return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
	}
	input := struct {
		UserIDs []string  `json:"user_ids"`
		From    time.Time `json:"from"`
		To      time.Time `json:"to"`
	}{ids, from.UTC(), to.UTC()}
	var envelope analyticsEnvelope[AnalyticsUserActivityReport]
	if err := c.request(ctx, http.MethodPost, analyticsInternalPrefix+"/studio/user-activity", nil, input, &envelope); err != nil || !envelope.Success {
		return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
	}
	r := envelope.Data
	if !validAvailability(r.Availability) || !r.From.Equal(from.UTC()) || !r.To.Equal(to.UTC()) || len(r.Items) > len(ids) || len(r.Items) > 100 {
		return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
	}
	if r.Availability == "available" && len(r.Items) != len(ids) {
		return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
	}
	allowed := make(map[string]bool, len(ids))
	for _, id := range ids {
		allowed[id] = true
	}
	seen := map[string]bool{}
	for _, item := range r.Items {
		if !allowed[item.UserID] || seen[item.UserID] || (r.Availability == "available" && item.ActiveInWindow == nil) || (r.Availability != "available" && (item.LastActivityAt != nil || item.ActiveInWindow != nil)) {
			return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
		}
		if r.Availability == "available" && item.ActiveInWindow != nil && (*item.ActiveInWindow != (item.LastActivityAt != nil)) {
			return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
		}
		seen[item.UserID] = true
		if item.LastActivityAt != nil && (item.LastActivityAt.Before(from) || !item.LastActivityAt.Before(to)) {
			return AnalyticsUserActivityReport{}, errAnalyticsUnavailable
		}
	}
	return r, nil
}

func (c *analyticsClient) String() string { return fmt.Sprintf("analyticsClient(%s)", c.base) }
