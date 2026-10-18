package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// Producer-level acceptance vectors. These remain declarative until a canonical
// heartbeat producer is available; validator RED is not a substitute for running
// these through that producer. Upper bound is inclusive; lower bound exclusive.
var mvpM3TTLBoundaries = []struct {
	surface  string
	ttl, age time.Duration
	active   bool
}{
	{"website", 5 * time.Minute, 5*time.Minute - time.Millisecond, true},
	{"website", 5 * time.Minute, 5 * time.Minute, false},
	{"website", 5 * time.Minute, 5*time.Minute + time.Millisecond, false},
	{"website", 5 * time.Minute, 0, true},
	{"website", 5 * time.Minute, -time.Millisecond, false},
	{"studio", 2 * time.Minute, 2*time.Minute - time.Millisecond, true},
	{"studio", 2 * time.Minute, 2 * time.Minute, false},
	{"studio", 2 * time.Minute, 2*time.Minute + time.Millisecond, false},
	{"studio", 2 * time.Minute, 0, true},
	{"studio", 2 * time.Minute, -time.Millisecond, false},
}

// M3 only. Sources below distinguish retained facts from unimplemented producers.
// "none" is a producer gap, never an observed zero. These are requirements,
// not a declaration that a named source currently exists in this checkout.
var mvpM3Contract = []struct {
	id, source, population, nullRule, clock string
}{
	{"website_users", "web_traffic_events FINAL / consented visitor HMAC", "consented_visitor_ids", "unavailable without producer/history; empty covered window may be zero", "HCM [from,to)"},
	{"website_sessions", "web_traffic_events FINAL / session UUID", "consented_session_ids", "unavailable without producer/history", "HCM [from,to)"},
	{"website_session_frequency", "web_traffic_events FINAL / sessions divided by visitors", "sessions/consented_visitor", "zero visitors => null", "HCM day/week Monday/month/year"},
	{"studio_users", "authenticated consented product usage; producer absent here", "consented_workspace_user_pairs", "unavailable without producer; never website visitors or accounts", "HCM [from,to)"},
	{"studio_sessions", "authenticated consented product usage; producer absent here", "authenticated_session_ids", "unavailable without producer", "HCM day/week Monday/month/year"},
	{"website_realtime", "visible consented website heartbeat; producer absent here", "consented_visitor_ids", "unavailable without producer/fresh coverage; exclude stale and future heartbeats", "last_seen in (now-300s,now]; auxiliary 1800s window separately named"},
	{"studio_realtime", "authenticated visible heartbeat; producer absent here", "consented_workspace_user_pairs", "unavailable without producer/fresh coverage; never sum with website", "last_seen in (now-120s,now]"},
	{"website_engagement", "bounded visible event intervals; producer absent here", "seconds/covered_website_session", "null without duration evidence or incomplete coverage; never page counts", "each measured interval capped at 45s; dedup before summing"},
	{"studio_engagement", "bounded visible event intervals; producer absent here", "seconds/covered_studio_session", "null without duration evidence or incomplete coverage; never credit debits", "each measured interval capped at 45s; dedup before summing"},
	{"coarse_geography", "trusted server coarse geo resolver; producer absent here", "observed_events separately per surface", "unresolved stays Unknown; absent resolver => unavailable/null", "selected HCM window; source/freshness declared"},
	{"utm_source_medium_campaign", "consented allowlisted UTM producer; absent here", "website_sessions", "missing attribution unknown; no referrer-derived campaign", "trim; lowercase source/medium; campaign case preserved; no content/term"},
	{"visit", "web_traffic_events FINAL", "consented_visitor_ids", "count may exist; visit-to-account conversion null without canonical link", "HCM cohort window; dedup/replay safe"},
	{"signup", "platform_admin_customers_v1.signup_at", "canonical_user_id", "null adjacent rate without canonical visitor link", "HCM signup cohort; never count Studio pairs as signups"},
	{"first_successful_live", "platform_admin_business_cohorts_v1 + platform_admin_business_executions_v1", "shop_id linked to canonical cohort", "null without evidenced broadcast and canonical account/shop link", "ordered first qualifying live; never scheduled/booked duration"},
	{"first_paid", "platform_admin_revenue_v1 + paidEvidence", "canonical_user_id linked to canonical cohort", "null without valid first payment ordered after preceding stage", "all retained first-payment history; not current plan status"},
	{"week_4_retained", "platform_admin_business_cohorts_v1 + platform_admin_business_executions_v1", "mature first-live cohort shop_id linked to preceding stages", "immature or missing links => null; never use D7 usage retention", "qualifying broadcast in [first_live+21d,first_live+28d); full 28d followup"},
	{"consultation_requested", "none", "unsupported", "omit or unsupported/null; never click/contact intent", "no canonical producer proven"},
	{"adjacent_conversion_and_dropoff", "ordered linked lifecycle cohort, not independent dashboard totals", "same linked cohort at both adjacent supported stages", "preceding count zero or unlinked units => unknown/null", "CR=next/previous; drop=(previous-next)/previous; HCM cohort/followup"},
}

func TestMVPM3CoreContract(t *testing.T) {
	for _, vector := range mvpM3TTLBoundaries {
		t.Logf("producer acceptance vector (declarative): surface=%s TTL=%s age=%s active=%t", vector.surface, vector.ttl, vector.age, vector.active)
	}
	seen := map[string]bool{}
	for _, row := range mvpM3Contract {
		t.Run(row.id, func(t *testing.T) {
			if seen[row.id] || row.source == "" || row.population == "" || row.nullRule == "" || row.clock == "" {
				t.Fatalf("incomplete or duplicate M3 contract: %+v", row)
			}
			seen[row.id] = true
			// Reuse the foundation catalog; do not create a second production catalog.
			for _, spec := range foundationSpecs {
				if spec.id == row.id && (spec.source == "" || spec.scope == "" || spec.gap == "") {
					t.Errorf("existing foundation lost provenance/null semantics: %+v", spec)
				}
			}
		})
	}
	if len(seen) != 18 {
		t.Fatalf("core contract lost a metric/stage: %d", len(seen))
	}
}

// RED shape checks use existing wire types rather than inventing methods or a
// migration. The implementer may revise the placement of these metadata fields
// while preserving the semantics in mvpM3Contract and the behavior regressions.
func TestMVPM3MeasurementCanExpressEvidenceCoverageAndTTL(t *testing.T) {
	typ := reflect.TypeOf(AnalyticsMetric{})
	fields := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		fields[strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	for _, key := range []string{"source", "population", "window_seconds", "source_freshness_seconds", "covered_sessions", "total_sessions"} {
		if !fields[key] {
			t.Errorf("M3 measurement cannot express %q; numeric availability alone cannot prove bounded/fresh/complete evidence", key)
		}
	}
}

func TestMVPM3LifecycleCanExpressEveryAdjacentStage(t *testing.T) {
	// Existing two-stage signup/payment funnel must remain reusable and truthful.
	// A unified lifecycle projection is missing; a bare int64 count cannot express
	// an unsupported/unlinked stage, and only LargestDropOff loses other edges.
	typ := reflect.TypeOf(AdminFunnelStep{})
	fields := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		fields[strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	for _, key := range []string{"source", "population", "availability", "drop_off"} {
		if !fields[key] {
			t.Errorf("M3 lifecycle stage lacks %q; do not relabel independent account/shop/visitor totals as one ordered funnel", key)
		}
	}
}
