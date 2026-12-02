package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"
)

type financeStub struct {
	stubRepository
	result any
	calls  int
}

func (s *financeStub) FinanceReport(context.Context, string, financeQuery, bool) (any, error) {
	s.calls++
	return s.result, s.errorRead
}

func TestFinanceQuery(t *testing.T) {
	for _, tt := range []struct {
		report, raw string
		ok          bool
	}{
		{"cash", "", true}, {"cash", "bucket=week&population=all", true},
		{"cash", "population=internal", false}, {"cash", "bucket=hour", false},
		{"cash", "limit=1", false}, {"cash", "bucket=day&bucket=week", false},
		{"cash", "from=2024-01-01T00:00:00Z&to=2025-01-02T00:00:00Z", false},
		{"cash", "from=2024-02-01T00:00:00Z&to=2024-01-01T00:00:00Z", false},
		{"movements", "kind=refund&merchant_id=" + merchantSubject, true},
		{"movements", "kind=chargeback", false}, {"movements", "merchant_id=other", false},
		{"movements", "provenance=no", false}, {"movements", "limit=101", false}, {"movements", "offset=10001", false},
		{"review-items", "status=resolved", true}, {"review-items", "status=closed", false}, {"review-items", "from=now", false},
		{"claims", "state=approved", true}, {"claims", "state=active", false},
		{"receipts", "status=pending_render", true}, {"receipts", "status=failed", false},
		{"tenant-classes", "offset=10000&limit=100", true}, {"tenant-classes", "classification=customer", false},
		{"abandonment", "offset=1", false}, {"abandonment", "to=%", false},
	} {
		t.Run(tt.report+"/"+tt.raw, func(t *testing.T) {
			_, err := parseFinanceQuery(tt.report, tt.raw, time.Now())
			if (err == nil) != tt.ok {
				t.Fatalf("acceptance=%v, err=%v", tt.ok, err)
			}
		})
	}
	for _, source := range []string{"payos_webhook", "payos_reconcile", "momo_ipn", "bank_statement_reconciliation", "legacy_backfill"} {
		if _, err := parseFinanceQuery("movements", "provenance="+source, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFinanceScopeAndAudit(t *testing.T) {
	cfg := testConfig()
	token := adminToken(t, cfg)
	for _, allowed := range []bool{false, true} {
		if allowed {
			cfg.FinanceReadSubjects = map[string]bool{operatorSubject: true}
		}
		if slices.Contains(cfg.scopesFor(operatorSubject), financeScope) != allowed {
			t.Fatal("scope derivation mismatch")
		}
		store := &financeStub{result: cashReport{}}
		h := newHandler(cfg, store, time.Now)
		for _, path := range []string{"cash", "cash.csv", "review-items"} {
			w := request(h, http.MethodGet, adminPrefix+"finance/"+path, token)
			code, outcome := 403, "denied"
			if allowed {
				code, outcome = 200, "allowed"
			}
			if w.Code != code {
				t.Fatalf("%s status %d: %s", path, w.Code, w.Body.String())
			}
			a := store.audits[len(store.audits)-1]
			_, _, label := financeRouteOf(adminPrefix + "finance/" + path)
			if a.Outcome != outcome || a.Route != label {
				t.Fatalf("unexpected audit %+v", a)
			}
			if path == "review-items" {
				if a.Query != nil {
					t.Fatal("windowless audit")
				}
			} else if a.Query == nil || a.Query.Limit != 1 || a.Query.Offset != 0 {
				t.Fatal("cash audit lacks bounds")
			}
		}
		if !allowed && store.calls != 0 {
			t.Fatal("denied subject reached reader")
		}
		if allowed && store.calls != 3 {
			t.Fatal("allowed subject did not reach reader")
		}
	}
	store := &financeStub{result: cashReport{}}
	store.auditErr = errors.New("TEST audit failure")
	w := request(newHandler(cfg, store, time.Now), http.MethodGet, adminPrefix+"finance/cash.xlsx", token)
	if w.Code != 503 || w.Header().Get("Content-Disposition") != "" {
		t.Fatal("audit failure served an attachment")
	}
}
