package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/authoringpolicy"
	"github.com/livento/livento/pkg/middleware"
)

type integratedMainRepository struct {
	*memCreditRepo
	policyReads, policyWrites int
}

func (r *integratedMainRepository) AuthoringPolicy(context.Context) (authoringpolicy.Policy, error) {
	r.policyReads++
	return authoringpolicy.Default(), nil
}

func (r *integratedMainRepository) UpdateAuthoringPolicy(_ context.Context, p authoringpolicy.Policy, _ string) (authoringpolicy.Policy, error) {
	r.policyWrites++
	return p, nil
}

// Retain the real route dependencies but deliberately omit sessionStore.
type mainRepositoryWithoutSessions struct {
	repository
	creditRepository
	settingsRepository
}

func TestMainSurfacesRequireActiveV2Session(t *testing.T) {
	for _, route := range []struct{ method, path, body string }{
		{"GET", "authoring-settings", ""},
		{"PUT", "authoring-settings", `{"version":1,"target_seconds":420,"full_runs":4,"part_runs":12}`},
		{"GET", "credit-commands", ""},
		{"POST", "credit-commands", createBody(tenantA, 10, "session regression")},
		{"GET", "credit-commands/" + revealCase, ""},
		{"POST", "credit-commands/" + revealCase + "/dispatch", ""},
		{"POST", "credit-commands/" + revealCase + "/reconcile", ""},
		{"GET", "tenants/" + tenantA + "/credit-summary", ""},
	} {
		for _, state := range []string{"unknown", "revoked", "expired-session", "missing-jti", "store-outage", "no-store"} {
			t.Run(route.method+"/"+route.path+"/"+state, func(t *testing.T) {
				c := testConfig()
				c.CreditEnabled = true
				now := time.Now().UTC()
				token, session, err := issueSessionToken(c, operatorSubject, 5*time.Minute, now)
				if err != nil {
					t.Fatal(err)
				}
				sessions := newMemorySessions()
				if state == "expired-session" {
					session.ExpiresAt = now.Add(-time.Second)
				}
				if state != "unknown" {
					if err := sessions.RegisterSession(context.Background(), session, now); err != nil {
						t.Fatal(err)
					}
				}
				if state == "revoked" {
					if err := sessions.RevokeSession(context.Background(), session.JTI, session.Subject, now); err != nil {
						t.Fatal(err)
					}
				}
				if state == "missing-jti" {
					claims := &middleware.Claims{}
					if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
						t.Fatal(err)
					}
					claims.ID = ""
					token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(c.Secret))
					if err != nil {
						t.Fatal(err)
					}
				}
				want := 401
				if state == "store-outage" {
					sessions.err = errors.New("unavailable")
					want = 503
				}
				repo := &integratedMainRepository{memCreditRepo: newMemCreditRepo()}
				var store repository = repo
				if state == "no-store" {
					store = mainRepositoryWithoutSessions{repo, repo, repo}
					sessions = nil
					want = 503
				}
				h := newHandler(c, store, func() time.Time { return now })
				if sessions != nil {
					h.sessions = sessions
				}
				usage := &fakeUsage{}
				h.granter = usage
				w := send(h, route.method, adminPrefix+route.path, token, route.body)
				if w.Code != want {
					t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body.String())
				}
				if repo.policyReads != 0 || repo.policyWrites != 0 || len(repo.commands) != 0 || len(repo.events) != 0 || len(usage.requests) != 0 {
					t.Fatal("an unproven session reached a protected dependency")
				}
				if want == 503 && !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_SESSION_UNAVAILABLE") {
					t.Fatal("session outage must remain distinguishable from invalid credentials")
				}
			})
		}
	}
}

func TestV2AuditMigrationsRetainMainRoutes(t *testing.T) {
	files, err := filepath.Glob("../../migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	check := regexp.MustCompile(`CHECK \(route IN \(([^)]+)\)\)`)
	checked := 0
	for _, file := range files {
		if filepath.Base(file) < "000060_" {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range check.FindAllStringSubmatch(string(raw), -1) {
			if match[1] == "%s" {
				// 000104 (and later) rebuild the list from the LIVE constraint, so earlier routes can never be dropped; a real
				// replay of every migration proves it (TestGroup3BMigrationShapesCompose).
				continue
			}
			checked++
			for _, route := range []string{"dashboard", "unknown", "authoring-settings", creditCommandsRoute, creditSummaryRoute} {
				if !strings.Contains(match[1], "'"+route+"'") {
					t.Errorf("%s removes the earlier %s audit route", filepath.Base(file), route)
				}
			}
		}
	}
	// 14 through migration 74, the 75 pair (operations-communications) and the 78, 81 and 82 pairs (revenue-orders, costs-sessions, avatars) and the 92 pair (live-sessions, session-commands, password-commands) and the 93 pair (tts-endpoint, tts-commands) and the 102 pair (plans, plan-commands, tenant-wallets).
	if checked != 28 {
		t.Fatalf("expected 28 combined audit allowlists, checked %d", checked)
	}
}
