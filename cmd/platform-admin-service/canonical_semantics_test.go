package main

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A multi-workspace customer's Studio identity contributes once per workspace;
// it must never be presented as the account population from /overview.
func TestCanonicalAnalyticsCountUnits(t *testing.T) {
	for _, tc := range []struct{ route, population string }{
		{"web", "consented_visitor_ids"}, {"studio", "consented_workspace_user_pairs"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			c := testConfig()
			h := newHandler(c, &stubRepository{}, time.Now, withAnalytics(&analyticsStub{}))
			w := request(h, "GET", adminPrefix+"analytics/"+tc.route, adminToken(t, c))
			if w.Code != 200 {
				t.Fatalf("status=%d %s", w.Code, w.Body.String())
			}
			var out struct {
				TimeZone string `json:"time_zone"`
				Summary  struct {
					Population string `json:"population"`
				} `json:"summary"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.TimeZone != businessTimeZone || out.Summary.Population != tc.population {
				t.Fatalf("M3 analytics must expose HCM business calendar and actual count population: %+v", out)
			}
		})
	}
}

// Query capture checks the emitted SQL contract at the DB boundary. The real
// PostgreSQL companion test exercises rows through the restricted projections.
type canonicalSurveyTx struct {
	pgx.Tx
	query string
}

func (tx *canonicalSurveyTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	tx.query = sql
	return &directoryRows{}, nil
}

func TestCanonicalSurveyPaidPredicate(t *testing.T) {
	tx := &canonicalSurveyTx{}
	_, err := readSurveyCandidates(context.Background(), tx, surveyQuery{Cohort: "paying_customer", Channel: "email", Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tx.query, "r.paid_at >= r.created_at") || !strings.Contains(tx.query, "r.currency='VND'") {
		t.Fatalf("paying cohort query accepts invalid payment evidence: %s", tx.query)
	}
}

func TestCanonicalPaidProjectionContracts(t *testing.T) {
	b, err := os.ReadFile("../../migrations/000054_platform_admin_customer_business_views.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	// These are the three paid-only projections; the raw revenue facts view
	// intentionally retains all states for transaction denominators.
	predicates := regexp.MustCompile(`(?m)WHERE p\.(?:user_id=u.id AND p\.)?status='paid'[^\n]*`).FindAllString(string(b), -1)
	if len(predicates) != 3 {
		t.Fatalf("expected customer last-paid and two paid aggregate predicates, got %d", len(predicates))
	}
	for _, predicate := range predicates {
		if !strings.Contains(predicate, "p.paid_at >= p.created_at") || !strings.Contains(predicate, "p.currency='VND'") {
			t.Errorf("restricted paid projection accepts invalid chronology/currency: %s", predicate)
		}
	}
}

func TestCanonicalRealtimeCountUnits(t *testing.T) {
	c := testConfig()
	h := newHandler(c, &stubRepository{}, time.Now, withAnalytics(&analyticsStub{}))
	w := request(h, "GET", adminPrefix+"analytics/realtime", adminToken(t, c))
	var out struct {
		StudioPopulation string `json:"studio_population"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || out.StudioPopulation != "consented_workspace_user_pairs" {
		t.Fatalf("Studio online is workspace-user activity, not account count: %d %s", w.Code, w.Body.String())
	}
}

func TestCanonicalFoundationStudioCountUnit(t *testing.T) {
	c := testConfig()
	w := request(newHandler(c, &stubRepository{}, time.Now), "GET", adminPrefix+"data-quality", adminToken(t, c))
	var out foundationQualityReport
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	item := foundationByID(t, out, "studio_users")
	if w.Code != 200 || item.CoverageScope != "consented_workspace_user_pairs_not_accounts" {
		t.Fatalf("foundation catalog hides Studio count population: %+v", item)
	}
}
