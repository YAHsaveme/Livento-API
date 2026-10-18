package main

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestContactRevealReadErrorRequiresDurableFailureAudit(t *testing.T) {
	c := revealConfig(t, true)
	for _, auditDown := range []bool{false, true} {
		name := "failure-outcome-persisted"
		wantCode := "PLATFORM_ADMIN_DATA_UNAVAILABLE"
		if auditDown {
			name, wantCode = "failure-outcome-audit-down", "PLATFORM_ADMIN_AUDIT_UNAVAILABLE"
		}
		t.Run(name, func(t *testing.T) {
			repo := newContactStub()
			repo.readErr = errors.New("private contact read failure: " + revealEmail + " " + revealPhone)
			if auditDown {
				repo.auditErrAt = "unavailable"
			}
			w := revealRequest(newHandler(c, repo, time.Now), "POST", revealPath(revealCustomer), adminToken(t, c), `{"field":"email","purpose":"customer_support"}`)
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 503 || body.Error.Code != wantCode || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("read failure must expose audit persistence failure: got %d %s; want 503 %s", w.Code, w.Body.String(), wantCode)
			}
			assertNoRawContact(t, w.Body.String())
			if strings.Contains(w.Body.String(), `"value"`) || strings.Contains(w.Body.String(), "private") {
				t.Fatal("read error leaked value or internals")
			}
			wantLog := "audit:contacts-reveal:allowed,disclosure:authorized,read:email,disclosure:unavailable"
			if repo.contactRead != 1 || strings.Join(repo.log, ",") != wantLog {
				t.Fatalf("failure audit sequence: %v", repo.log)
			}
			wantRows := 2
			if auditDown {
				wantRows = 1
			}
			if len(repo.disclosures) != wantRows || repo.disclosures[0].Outcome != "authorized" {
				t.Fatalf("durable evidence: %+v", repo.disclosures)
			}
			if !auditDown && (repo.disclosures[1].Outcome != "unavailable" || repo.disclosures[0].RequestID != repo.disclosures[1].RequestID) {
				t.Fatalf("missing correlated authorized + unavailable evidence: %+v", repo.disclosures)
			}
			evidence, err := json.Marshal(repo.disclosures)
			if err != nil {
				t.Fatal(err)
			}
			assertNoRawContact(t, string(evidence))
		})
	}
}

func TestContactRevealOpenAPIUUIDMatchesRuntime(t *testing.T) {
	op := adminAPIRoot(t).at(t, "paths", adminPrefix+"customers/{id}/contacts/reveal", "post")
	var idSchema adminAPINode
	for _, param := range op.value["parameters"].([]any) {
		n := (adminAPINode{op.file, param.(map[string]any)}).resolve(t)
		if n.value["in"] == "path" && n.value["name"] == "id" {
			idSchema = n.at(t, "schema")
		}
	}
	if idSchema.value == nil {
		t.Fatal("customer id path schema missing")
	}
	caseSchema := op.at(t, "requestBody", "content", "application/json", "schema", "properties", "case_id")
	const canonical = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	const nilUUID = "00000000-0000-0000-0000-000000000000"
	for name, schema := range map[string]adminAPINode{"id": idSchema, "case_id": caseSchema} {
		t.Run(name, func(t *testing.T) {
			if schema.value["type"] != "string" || schema.value["format"] != "uuid" || schema.value["pattern"] != canonical {
				t.Errorf("schema must enforce the runtime lowercase canonical UUID shape: %v", schema.value)
			}
			not, _ := schema.value["not"].(map[string]any)
			excluded, _ := not["enum"].([]any)
			if len(excluded) != 1 || excluded[0] != nilUUID {
				t.Errorf("schema must explicitly exclude only the nil UUID: %v", schema.value["not"])
			}
			if pattern, ok := schema.value["pattern"].(string); ok {
				re, err := regexp.Compile(pattern)
				if err != nil {
					t.Fatal(err)
				}
				for _, value := range []string{revealCustomer, "cccccccc-cccc-0ccc-0ccc-cccccccccccc", "cccccccc-cccc-fccc-fccc-cccccccccccc", strings.ToUpper(revealCustomer), strings.ReplaceAll(revealCustomer, "-", "")} {
					if re.MatchString(value) != safeSubject(value) {
						t.Errorf("UUID shape disagrees with runtime for %s", value)
					}
				}
			}
		})
	}
}
