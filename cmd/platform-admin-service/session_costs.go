package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Estimated cost per live session (M7.3). The Runtime reports MEASURED QUANTITIES only; money appears here, at read time,
// from an operator rate card that ships EMPTY. A missing source, a missing price or a missing token count is "unknown",
// never 0, and a kind is only summed when every one of its events can be priced. LiveKit USD and margin are always
// unknown in this version: there is no measured egress source and no plan-price basis yet.

const (
	costKindLLM, costKindTTS, costKindAvatar, costKindLiveKit = "LLM", "TTS", "AVATAR", "LIVEKIT"
	costMaxWindow                                             = 31 * 24 * time.Hour // the audit CHECK allows 31 days for this route
	rateCardMaxBytes                                          = 64 << 10
)

var costKinds = []string{costKindLLM, costKindTTS, costKindAvatar, costKindLiveKit}

// ---- rate card ------------------------------------------------------------------------------------------------

type llmRate struct {
	Provider       string   `json:"provider"`
	Model          string   `json:"model"`
	InputPer1MUSD  *float64 `json:"input_per_1m_usd"`
	OutputPer1MUSD *float64 `json:"output_per_1m_usd"`
}
type ttsRate struct {
	Provider          string   `json:"provider"`
	Per1KCharsUSD     *float64 `json:"per_1k_chars_usd"`
	PerAudioSecondUSD *float64 `json:"per_audio_second_usd"`
}
type avatarRate struct {
	Provider     string   `json:"provider"`
	PerMinuteUSD *float64 `json:"per_minute_usd"`
}

// rateCard is operator configuration (LIVENTO_COST_RATES_FILE). There is no built-in price list and no FX: amounts are USD.
type rateCard struct {
	Version string       `json:"version"`
	LLM     []llmRate    `json:"llm"`
	TTS     []ttsRate    `json:"tts"`
	Avatar  []avatarRate `json:"avatar"`
	// UsdVnd is the operator's USD->VND rate for the VND columns of costs/tenants. Optional: absent = VND is "unknown"
	// (no built-in rate, no silent default).
	UsdVnd *float64 `json:"usd_vnd"`
}

func validRate(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1e6 }

// parseRateCard is strict: unknown fields, duplicates, negative or non-finite prices and empty keys fail startup, so a typo can
// never turn into a silently missing price.
func parseRateCard(raw []byte) (*rateCard, error) {
	if len(raw) > rateCardMaxBytes {
		return nil, errors.New("cost rate card too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c rateCard
	if err := dec.Decode(&c); err != nil {
		return nil, errors.New("cost rate card is not valid JSON of the expected shape")
	}
	if dec.More() {
		return nil, errors.New("cost rate card has trailing data")
	}
	if v := strings.TrimSpace(c.Version); v == "" || len(v) > 64 || v != c.Version {
		return nil, errors.New("cost rate card needs a version of 1..64 characters")
	}
	seen := map[string]bool{}
	once := func(kind string, parts ...string) error {
		key := kind + "\x00" + strings.Join(parts, "\x00")
		for _, p := range parts {
			if p == "" || strings.TrimSpace(p) != p || len(p) > 120 {
				return errors.New("cost rate card keys must be non-empty, trimmed and at most 120 characters")
			}
		}
		if seen[key] {
			return errors.New("cost rate card has a duplicate entry")
		}
		seen[key] = true
		return nil
	}
	for _, r := range c.LLM {
		if err := once("llm", r.Provider, r.Model); err != nil {
			return nil, err
		}
		if r.InputPer1MUSD == nil || r.OutputPer1MUSD == nil || !validRate(*r.InputPer1MUSD) || !validRate(*r.OutputPer1MUSD) {
			return nil, errors.New("cost rate card prices must be finite and non-negative")
		}
	}
	for _, r := range c.TTS {
		if err := once("tts", r.Provider); err != nil {
			return nil, err
		}
		if (r.Per1KCharsUSD == nil) == (r.PerAudioSecondUSD == nil) {
			return nil, errors.New("each cost rate card tts entry needs exactly one of per_1k_chars_usd and per_audio_second_usd")
		}
		for _, p := range []*float64{r.Per1KCharsUSD, r.PerAudioSecondUSD} {
			if p != nil && !validRate(*p) {
				return nil, errors.New("cost rate card prices must be finite and non-negative")
			}
		}
	}
	for _, r := range c.Avatar {
		if err := once("avatar", r.Provider); err != nil {
			return nil, err
		}
		if r.PerMinuteUSD == nil || !validRate(*r.PerMinuteUSD) {
			return nil, errors.New("cost rate card prices must be finite and non-negative")
		}
	}
	if c.UsdVnd != nil && (!validRate(*c.UsdVnd) || *c.UsdVnd < 1) {
		return nil, errors.New("cost rate card usd_vnd must be a finite rate of at least 1")
	}
	return &c, nil
}

// loadRateCard returns nil (every price unknown) when no file is configured.
func loadRateCard(path string) (*rateCard, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cost rate card file cannot be read")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, rateCardMaxBytes+1))
	if err != nil {
		return nil, errors.New("cost rate card file cannot be read")
	}
	return parseRateCard(raw)
}

// ---- stored quantities ----------------------------------------------------------------------------------------

// costGroup is the aggregate of one (session, kind, provider, model, usage source). N* count the events that carried the
// quantity, so a NULL quantity (provider reported none) is never folded into a sum as zero.
type costGroup struct {
	Kind, Provider, Model, UsageSource string
	Events                             int64
	InputN, Input, OutputN, Output     int64
	CharsN, Chars, AudioN, Audio       int64
	SecondsN                           int64
	Seconds                            float64
}
type costSessionRow struct {
	TenantID, StreamSessionID string
	StartedAt                 time.Time
	EndedAt                   *time.Time
	Groups                    []costGroup
}
type sessionCostData struct {
	Sessions []costSessionRow
	Total    int64
}

type costsReader interface {
	AdminSessionCosts(context.Context, businessQuery) (sessionCostData, error)
}

func (p *pgRepository) AdminSessionCosts(c context.Context, q businessQuery) (sessionCostData, error) {
	return businessRead(c, p, q, adminSessionCosts)
}

// Only the reviewed view is read, and every statement carries the session window; groups are fetched for explicit
// (tenant, session) pairs so two tenants can never mix.
func adminSessionCosts(ctx context.Context, tx pgx.Tx, q businessQuery) (sessionCostData, error) {
	out := sessionCostData{Sessions: []costSessionRow{}}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM public.platform_admin_session_costs_v1
 WHERE session_started_at >= $1 AND session_started_at < $2 GROUP BY tenant_id, stream_session_id) s`, q.From, q.To).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT tenant_id::text, stream_session_id::text, min(session_started_at), min(session_ended_at)
 FROM public.platform_admin_session_costs_v1 WHERE session_started_at >= $1 AND session_started_at < $2
 GROUP BY tenant_id, stream_session_id ORDER BY min(session_started_at) DESC, stream_session_id DESC LIMIT $3 OFFSET $4`, q.From, q.To, q.Limit, q.Offset)
	if err != nil {
		return out, err
	}
	var tenants, streams []string
	index := map[string]int{}
	for rows.Next() {
		var s costSessionRow
		if err := rows.Scan(&s.TenantID, &s.StreamSessionID, &s.StartedAt, &s.EndedAt); err != nil {
			rows.Close()
			return out, err
		}
		index[s.TenantID+"/"+s.StreamSessionID] = len(out.Sessions)
		out.Sessions = append(out.Sessions, s)
		tenants, streams = append(tenants, s.TenantID), append(streams, s.StreamSessionID)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out.Sessions) == 0 {
		return out, err
	}
	groups, err := tx.Query(ctx, `SELECT tenant_id::text, stream_session_id::text, cost_kind, provider, model, usage_source, count(*),
 count(input_tokens), coalesce(sum(input_tokens),0)::bigint, count(output_tokens), coalesce(sum(output_tokens),0)::bigint,
 count(characters), coalesce(sum(characters),0)::bigint, count(audio_ms), coalesce(sum(audio_ms),0)::bigint,
 count(seconds), coalesce(sum(seconds),0)::double precision
 FROM public.platform_admin_session_costs_v1
 WHERE cost_kind IS NOT NULL AND (tenant_id, stream_session_id) IN (SELECT * FROM unnest($1::uuid[], $2::uuid[]))
 GROUP BY tenant_id, stream_session_id, cost_kind, provider, model, usage_source
 ORDER BY cost_kind, provider, model, usage_source`, tenants, streams)
	if err != nil {
		return out, err
	}
	defer groups.Close()
	for groups.Next() {
		var tenant, stream string
		var g costGroup
		if err := groups.Scan(&tenant, &stream, &g.Kind, &g.Provider, &g.Model, &g.UsageSource, &g.Events, &g.InputN, &g.Input, &g.OutputN, &g.Output,
			&g.CharsN, &g.Chars, &g.AudioN, &g.Audio, &g.SecondsN, &g.Seconds); err != nil {
			return out, err
		}
		if i, ok := index[tenant+"/"+stream]; ok {
			out.Sessions[i].Groups = append(out.Sessions[i].Groups, g)
		}
	}
	return out, groups.Err()
}

// ---- response -------------------------------------------------------------------------------------------------

type CostQuantities struct {
	Events       int64    `json:"events"`
	InputTokens  *int64   `json:"input_tokens"`
	OutputTokens *int64   `json:"output_tokens"`
	Characters   *int64   `json:"characters"`
	AudioMS      *int64   `json:"audio_ms"`
	Seconds      *float64 `json:"seconds"`
}
type CostKindValue struct {
	adminMeasuredValue
	Quantities  CostQuantities `json:"quantities"`
	UsageSource *string        `json:"usage_source"`
}
type SessionCost struct {
	TenantID         string                   `json:"tenant_id"`
	StreamSessionID  string                   `json:"stream_session_id"`
	StartedAt        time.Time                `json:"started_at"`
	LiveSeconds      adminMeasuredValue       `json:"live_seconds"`
	Kinds            map[string]CostKindValue `json:"kinds"`
	TotalUSD         adminMeasuredValue       `json:"total_usd"`
	KnownUSD         *float64                 `json:"known_usd"`
	PerLiveMinuteUSD adminMeasuredValue       `json:"per_live_minute_usd"`
	MissingKinds     []string                 `json:"missing_kinds"`
}
type SessionCostSummary struct {
	Sessions         int                           `json:"sessions"`
	TotalUSD         adminMeasuredValue            `json:"total_usd"`
	KnownUSD         *float64                      `json:"known_usd"`
	PerLiveMinuteUSD adminMeasuredValue            `json:"per_live_minute_usd"`
	ByKind           map[string]adminMeasuredValue `json:"by_kind"`
	Margin           adminMeasuredValue            `json:"margin"`
}
type AdminSessionCostsResult struct {
	Window       window             `json:"window"`
	RatesVersion *string            `json:"rates_version"`
	Currency     string             `json:"currency"`
	Summary      SessionCostSummary `json:"summary"`
	Sessions     []SessionCost      `json:"sessions"`
	Total        int64              `json:"total"`
	Limit        int                `json:"limit"`
	Offset       int                `json:"offset"`
	NextOffset   *int               `json:"next_offset"`
	ObservedAt   time.Time          `json:"observed_at"`
}

func usd(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func partial(reason string) adminMeasuredValue {
	return adminMeasuredValue{Availability: "partial", Reason: reason}
}

// priceGroup prices one aggregate or says exactly why it cannot.
func priceGroup(c *rateCard, g costGroup) (float64, string) {
	switch g.Kind {
	case costKindLLM:
		if g.InputN != g.Events || g.OutputN != g.Events {
			return 0, "usage_missing"
		}
		if c != nil {
			for _, r := range c.LLM {
				if r.Provider == g.Provider && r.Model == g.Model {
					return float64(g.Input)/1e6**r.InputPer1MUSD + float64(g.Output)/1e6**r.OutputPer1MUSD, ""
				}
			}
		}
	case costKindTTS:
		if c != nil {
			for _, r := range c.TTS {
				if r.Provider != g.Provider {
					continue
				}
				if r.PerAudioSecondUSD != nil {
					if g.AudioN != g.Events {
						return 0, "usage_missing"
					}
					return float64(g.Audio) / 1000 * *r.PerAudioSecondUSD, ""
				}
				if g.CharsN != g.Events {
					return 0, "usage_missing"
				}
				return float64(g.Chars) / 1000 * *r.Per1KCharsUSD, ""
			}
		}
	case costKindAvatar:
		if c != nil {
			for _, r := range c.Avatar {
				if r.Provider == g.Provider {
					if g.SecondsN != g.Events {
						return 0, "usage_missing"
					}
					return g.Seconds / 60 * *r.PerMinuteUSD, ""
				}
			}
		}
	}
	return 0, "rate_not_configured"
}

func costKindResult(c *rateCard, kind string, groups []costGroup) CostKindValue {
	var out CostKindValue
	sources := map[string]bool{}
	var in, outTok, chars, audio int64
	var inN, outN, charsN, audioN, secN int64
	var seconds float64
	for _, g := range groups {
		out.Quantities.Events += g.Events
		in, outTok, chars, audio, seconds = in+g.Input, outTok+g.Output, chars+g.Chars, audio+g.Audio, seconds+g.Seconds
		inN, outN, charsN, audioN, secN = inN+g.InputN, outN+g.OutputN, charsN+g.CharsN, audioN+g.AudioN, secN+g.SecondsN
		sources[g.UsageSource] = true
	}
	// A quantity is shown only when every event carried it: a partial sum would read as a smaller, wrong number.
	if n := out.Quantities.Events; n > 0 {
		if inN == n {
			out.Quantities.InputTokens = &in
		}
		if outN == n {
			out.Quantities.OutputTokens = &outTok
		}
		if charsN == n {
			out.Quantities.Characters = &chars
		}
		if audioN == n {
			out.Quantities.AudioMS = &audio
		}
		if secN == n {
			s := seconds
			out.Quantities.Seconds = &s
		}
		names := make([]string, 0, len(sources))
		for s := range sources {
			names = append(names, s)
		}
		sort.Strings(names)
		joined := strings.Join(names, ",")
		out.UsageSource = &joined
	}
	switch {
	case kind == costKindLiveKit:
		out.adminMeasuredValue = unknownValue("livekit_usd_not_measured")
	case len(groups) == 0:
		out.adminMeasuredValue = unknownValue("no_cost_evidence")
	default:
		var sum float64
		reason := ""
		for _, g := range groups {
			v, why := priceGroup(c, g)
			if why != "" && (reason == "" || why == "usage_missing") {
				reason = why
			}
			sum += v
		}
		if reason != "" {
			out.adminMeasuredValue = unknownValue(reason)
		} else {
			out.adminMeasuredValue = measured(usd(sum))
		}
	}
	return out
}

// combine folds the values of one kind (or the kinds of one session) into available / partial / unknown without ever
// summing across a gap: partial carries no value, only the known part is reported separately.
func combine(vals []adminMeasuredValue, missingReason string) (adminMeasuredValue, *float64) {
	var known float64
	have := 0
	reason := ""
	for _, v := range vals {
		if v.Availability == "available" && v.Value != nil {
			known += *v.Value
			have++
		} else if reason == "" {
			reason = v.Reason
		}
	}
	switch {
	case len(vals) > 0 && have == len(vals):
		k := usd(known)
		return measured(k), &k
	case have > 0:
		k := usd(known)
		return partial(missingReason), &k
	case reason == "":
		reason = "no_cost_evidence"
	}
	return unknownValue(reason), nil
}

func computeSessionCosts(data sessionCostData, c *rateCard, q businessQuery) AdminSessionCostsResult {
	res := AdminSessionCostsResult{Window: window{q.From, q.To}, Currency: "USD", Sessions: []SessionCost{}, Total: data.Total,
		Limit: q.Limit, Offset: q.Offset, ObservedAt: businessObservedAt(q)}
	if c != nil {
		v := c.Version
		res.RatesVersion = &v
	}
	byKind := map[string][]adminMeasuredValue{}
	var totals []adminMeasuredValue
	var perMinute []adminMeasuredValue
	var liveSeconds float64
	liveKnown := true
	for _, s := range data.Sessions {
		sc := SessionCost{TenantID: s.TenantID, StreamSessionID: s.StreamSessionID, StartedAt: s.StartedAt.UTC(), Kinds: map[string]CostKindValue{}, MissingKinds: []string{}}
		switch {
		case s.EndedAt == nil:
			sc.LiveSeconds = unknownValue("session_not_ended")
		case s.EndedAt.Before(s.StartedAt):
			sc.LiveSeconds = unknownValue("invalid_session_times")
		default:
			sc.LiveSeconds = measured(s.EndedAt.Sub(s.StartedAt).Seconds())
		}
		var vals []adminMeasuredValue
		for _, kind := range costKinds {
			var groups []costGroup
			for _, g := range s.Groups {
				if g.Kind == kind {
					groups = append(groups, g)
				}
			}
			kv := costKindResult(c, kind, groups)
			sc.Kinds[kind] = kv
			vals = append(vals, kv.adminMeasuredValue)
			byKind[kind] = append(byKind[kind], kv.adminMeasuredValue)
			if kv.Availability != "available" {
				sc.MissingKinds = append(sc.MissingKinds, kind)
			}
		}
		sc.TotalUSD, sc.KnownUSD = combine(vals, "kinds_missing")
		sc.PerLiveMinuteUSD = perLiveMinute(sc.TotalUSD, sc.LiveSeconds)
		if sc.LiveSeconds.Availability == "available" && sc.LiveSeconds.Value != nil {
			liveSeconds += *sc.LiveSeconds.Value
		} else {
			liveKnown = false
		}
		totals, perMinute = append(totals, sc.TotalUSD), append(perMinute, sc.PerLiveMinuteUSD)
		res.Sessions = append(res.Sessions, sc)
	}
	sum := SessionCostSummary{Sessions: len(res.Sessions), ByKind: map[string]adminMeasuredValue{},
		Margin: unknownValue("plan_price_basis_not_configured")}
	sum.TotalUSD, sum.KnownUSD = combine(totals, "sessions_incomplete")
	// A session total that is itself partial still contributes its known part to the page's known_usd.
	var knownSum float64
	haveKnown := 0
	for _, sc := range res.Sessions {
		if sc.KnownUSD != nil {
			knownSum += *sc.KnownUSD
			haveKnown++
		}
	}
	if haveKnown > 0 {
		k := usd(knownSum)
		sum.KnownUSD = &k
		if sum.TotalUSD.Availability == "unknown" {
			sum.TotalUSD = partial("sessions_incomplete")
		}
	}
	for _, kind := range costKinds {
		sum.ByKind[kind], _ = combine(byKind[kind], "sessions_incomplete")
	}
	// Per live minute only exists when every session on the page has a complete total and a measured duration.
	sum.PerLiveMinuteUSD = unknownValue("page_incomplete")
	if len(perMinute) > 0 && sum.TotalUSD.Availability == "available" && sum.TotalUSD.Value != nil && liveKnown {
		sum.PerLiveMinuteUSD = perLiveMinute(sum.TotalUSD, measured(liveSeconds))
	}
	res.Summary = sum
	if next := q.Offset + len(data.Sessions); int64(next) < data.Total {
		res.NextOffset = &next
	}
	return res
}

func perLiveMinute(total, live adminMeasuredValue) adminMeasuredValue {
	switch {
	case total.Availability != "available" || total.Value == nil:
		return unknownValue("total_cost_incomplete")
	case live.Availability != "available" || live.Value == nil:
		return unknownValue(live.Reason)
	case *live.Value <= 0:
		return unknownValue("live_seconds_zero")
	}
	return measured(usd(*total.Value / (*live.Value / 60)))
}
