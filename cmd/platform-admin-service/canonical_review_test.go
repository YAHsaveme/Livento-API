package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCanonicalSessionMigrationClearsDefaultACLs(t *testing.T) {
	sql := a2MigrationSQL(t, "000062_platform_admin_sessions.up.sql")
	for _, contract := range []string{"aclexplode(c.relacl)", "aclexplode(a.attacl)", "REVOKE ALL (%I) ON public.platform_admin_sessions", "acl.grantee <> c.relowner"} {
		if !strings.Contains(sql, contract) {
			t.Errorf("session migration retains unexpected inherited table/column privileges: missing %s", contract)
		}
	}
}

func TestCanonicalAdminErrorLogsCannotExposeQueries(t *testing.T) {
	for _, file := range []string{"../../deployments/nginx/nginx.conf", "../../deployments/free-preview/gateway.conf"} {
		t.Run(file, func(t *testing.T) {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			text := regexp.MustCompile(`(?m)#.*$`).ReplaceAllString(string(b), "")
			locations := regexp.MustCompile(`(?s)location\s+\^~\s+/api/v1/platform-admin/(?:internal/)?\s*\{([^{}]*)\}`).FindAllStringSubmatch(text, -1)
			if len(locations) != 2 {
				t.Fatalf("expected both Admin boundary locations, got %d", len(locations))
			}
			for _, location := range locations {
				if !regexp.MustCompile(`error_log\s+/dev/null\s+crit\s*;`).MatchString(location[1]) || !strings.Contains(location[1], "platform_admin_safe;") {
					t.Errorf("raw query-bearing errors can escape through inherited Nginx logs: %s", location[1])
				}
			}
		})
	}
}

type canonicalFeedbackEvidenceRow struct {
	history   bool
	aggregate bool
}

func (r canonicalFeedbackEvidenceRow) Scan(dest ...any) error {
	if r.aggregate {
		*dest[0].(*int64), *dest[1].(*int64), *dest[3].(*int64), *dest[4].(*int64) = 0, 0, 0, 0
		*dest[2].(**float64) = nil
	} else {
		*dest[0].(*bool) = r.history
	}
	return nil
}

type canonicalFeedbackEvidenceTx struct {
	pgx.Tx
	history bool
}

func (tx canonicalFeedbackEvidenceTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	return canonicalFeedbackEvidenceRow{history: tx.history, aggregate: !strings.Contains(sql, "EXISTS")}
}
func (canonicalFeedbackEvidenceTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &directoryRows{}, nil
}

func TestCanonicalFeedbackRequiresProducerEvidence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		history      bool
		availability string
	}{
		{"no_history", false, "unknown"}, {"observed_empty_window", true, "available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			out, err := readFeedbackSummary(context.Background(), canonicalFeedbackEvidenceTx{history: tc.history}, feedbackQuery{From: at, To: at.Add(time.Hour), Bucket: "day", Limit: 1})
			if err != nil {
				t.Fatal(err)
			}
			if out.Availability != tc.availability {
				t.Fatalf("unobserved producer cannot prove zero: %+v", out)
			}
			if !tc.history && (out.Submissions != nil || out.UniqueCustomers != nil || out.FollowUpAllowed != nil || out.NewUnresolved != nil || out.Reason == "") {
				t.Fatalf("missing producer must carry unknown/null evidence: %+v", out)
			}
			if tc.history && (out.Submissions == nil || *out.Submissions != 0) {
				t.Fatalf("retained prior evidence must preserve a measured empty window: %+v", out)
			}
		})
	}
}
