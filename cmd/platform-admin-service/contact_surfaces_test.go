package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Extend the original Task-2 RED to the other default contact-bearing routes.
// Exercise real HTTP serialization, including retained follow-up/consent metadata.
func TestContactOtherDirectoriesMaskedByDefault(t *testing.T) {
	c := revealConfig(t, true)
	phone := revealPhone
	feedback := &feedbackRouteRepo{page: FeedbackPageResult{Availability: "available", Items: []FeedbackItem{{
		CustomerID: revealCustomer, EmailMasked: maskEmail(revealEmail), PhoneMasked: maskPhone(phone), AllowFollowUp: true, Status: "new",
	}}}}
	survey := &surveyRouteRepo{page: SurveyContactPage{Availability: "available", Channel: "email", Cohort: "new_customer", Items: []SurveyContact{{
		UserID: revealCustomer, EmailMasked: maskEmail(revealEmail), ConsentUpdatedAt: &fixtureNow,
	}}}}
	for _, tc := range []struct {
		name, path string
		repo       repository
	}{
		{"feedback", "feedback", feedback},
		{"survey", "survey-contacts?channel=email&cohort=new_customer", survey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(newHandler(c, tc.repo, time.Now), "GET", adminPrefix+tc.path, adminToken(t, c))
			if w.Code != 200 {
				t.Fatalf("directory: %d %s", w.Code, w.Body.String())
			}
			assertNoRawContact(t, w.Body.String())
			var out struct {
				Items []map[string]any `json:"items"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Items) != 1 {
				t.Fatalf("items: %v %s", err, w.Body.String())
			}
			item := out.Items[0]
			for _, key := range []string{"email", "phone"} {
				if _, ok := item[key]; ok {
					t.Errorf("raw-capable key %s", key)
				}
			}
			if item["email_masked"] == nil || !strings.Contains(item["email_masked"].(string), "*") {
				t.Errorf("missing masked email: %v", item)
			}
			if tc.name == "feedback" && (item["phone_masked"] == nil || item["allow_follow_up"] != true || item["status"] != "new") {
				t.Errorf("feedback metadata/mask: %v", item)
			}
			if tc.name == "survey" && (item["phone_masked"] != nil || item["consent_updated_at"] == nil) {
				t.Errorf("survey channel minimization/consent: %v", item)
			}
		})
	}
}

func TestContactDefaultOpenAPIContract(t *testing.T) {
	root := adminAPIRoot(t)
	for _, tc := range []struct{ file, schema string }{
		{"platform-admin-business.openapi.yaml", "AdminCustomer"},
		{"platform-admin-feedback.openapi.yaml", "FeedbackItem"},
		{"platform-admin-feedback.openapi.yaml", "SurveyContact"},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			n := adminAPIDocument(t, "../../docs/openapi/"+tc.file).at(t, "components", "schemas", tc.schema)
			props := n.at(t, "properties")
			for _, field := range []string{"email", "phone"} {
				if _, ok := props.value[field]; ok {
					t.Errorf("raw-capable %s schema property", field)
				}
				masked := props.at(t, field+"_masked")
				if masked.value["nullable"] != true {
					t.Errorf("absent %s channel must be nullable", field)
				}
			}
		})
	}
	op := root.at(t, "paths", adminPrefix+"customers/{id}/contacts/reveal", "post")
	if op.value["x-required-scope"] != scopeContactsReveal {
		t.Fatal("reveal needs its dedicated scope")
	}
	body := op.at(t, "requestBody", "content", "application/json", "schema")
	if body.value["additionalProperties"] != false {
		t.Fatal("reveal body must reject extra properties")
	}
	for field, want := range map[string]string{"field": "email phone", "purpose": "customer_support account_security billing_support compliance"} {
		got := body.at(t, "properties", field).value["enum"].([]any)
		if len(got) != len(strings.Fields(want)) {
			t.Fatalf("%s enum: %v", field, got)
		}
		for _, v := range got {
			if !strings.Contains(" "+want+" ", " "+v.(string)+" ") {
				t.Errorf("unexpected %s enum %s", field, v)
			}
		}
	}
	for _, status := range []string{"200", "400", "401", "403", "404", "429", "503"} {
		op.at(t, "responses", status, "content", "application/json", "schema")
	}
}

func TestContactFreeTextIsPrivateAtJSONBoundary(t *testing.T) {
	text := "Support " + revealEmail + " or " + revealPhone + " / +84 (90) 123-45-67"
	for _, body := range []any{
		AdminUsersResult{Items: []AdminCustomer{{ID: revealCustomer, Name: &text, Workspaces: []CustomerWorkspace{{Name: text, Subscriptions: []CustomerSubscription{{PlanName: text}}}}}}},
		FeedbackPageResult{Items: []FeedbackItem{{Message: text, CustomerName: &text, WorkspaceName: &text}}},
		SurveyContactPage{Items: []SurveyContact{{Name: &text}}},
		AdminMerchantsResult{Items: []AdminMerchant{{Name: &text}}},
	} {
		w := httptest.NewRecorder()
		writeJSON(w, 200, body)
		assertNoRawContact(t, w.Body.String())
		if strings.Contains(w.Body.String(), "+84 (90) 123-45-67") {
			t.Fatal("formatted phone leaked")
		}
		if _, users := body.(AdminUsersResult); users && !strings.Contains(w.Body.String(), revealCustomer) {
			t.Fatal("opaque customer id was redacted")
		}
	}
}

func TestContactRevealAccessLogsHaveBoundedRoute(t *testing.T) {
	for _, path := range []string{"../../deployments/nginx/nginx.conf", "../../deployments/free-preview/gateway.conf"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		format := regexp.MustCompile(`(?s)log_format\s+platform_admin_safe\s+escape=json\s+(.*?);`).FindStringSubmatch(s)
		if len(format) != 2 || strings.Contains(format[1], "$uri") || !strings.Contains(format[1], "$platform_admin_route") {
			t.Errorf("%s: access log must use bounded route label", path)
		}
		for _, clause := range []string{"map $uri $platform_admin_route", "default /api/v1/platform-admin/unknown;", " /api/v1/platform-admin/customers/:id/contacts/reveal;"} {
			if !strings.Contains(s, clause) {
				t.Errorf("%s: missing %s", path, clause)
			}
		}
	}
}

func TestContactPrivacyBoundaryHandlesPointerAndAdjacentPhones(t *testing.T) {
	for name, body := range map[string]any{
		"pointer":     &FeedbackPageResult{Items: []FeedbackItem{{Message: revealEmail}}},
		"adjacent":    FeedbackPageResult{Items: []FeedbackItem{{Message: revealPhone + " 0901234567"}}},
		"local-phone": FeedbackPageResult{Items: []FeedbackItem{{Message: "Call +1234567"}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeJSON(w, 200, body)
			assertNoRawContact(t, w.Body.String())
			if strings.Contains(w.Body.String(), "0901234567") || strings.Contains(w.Body.String(), "+1234567") {
				t.Fatal("phone text leaked")
			}
		})
	}
}

func TestContactPrivacyPreservesNonContactValues(t *testing.T) {
	name := "Studio 7 — billing support, invoice 42"
	joined := time.Date(2026, 10, 16, 9, 30, 0, 123456000, time.UTC)
	value := AdminUsersResult{Items: []AdminCustomer{{ID: revealCustomer, Name: &name, SignupAt: joined, Workspaces: []CustomerWorkspace{{ID: revealCase, Name: "Support workspace", JoinedAt: joined}}}}, Total: 9007199254740993}
	got, err := privateDirectoryJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded AdminUsersResult
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Total != value.Total || len(decoded.Items) != 1 || decoded.Items[0].ID != revealCustomer || *decoded.Items[0].Name != name || !decoded.Items[0].SignupAt.Equal(joined) || decoded.Items[0].Workspaces[0].ID != revealCase || decoded.Items[0].Workspaces[0].Name != "Support workspace" {
		t.Fatalf("non-contact values changed: %s", got)
	}
}
