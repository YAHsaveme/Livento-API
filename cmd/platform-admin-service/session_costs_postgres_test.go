package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The cost view is read through the real restricted reader role: it sees the view and nothing else, two tenants never
// mix, a started session without evidence still appears (as "nothing measured"), and the evidence identifiers are not
// exposed at all.
func TestSessionCostsPostgres(t *testing.T) {
	repo, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user := uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'private')`, user, user+"@invalid.test")
	from := time.Date(1996, 3, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	type fixture struct{ tenant, stream, runtime string }
	seed := func(startedAt time.Time, ends bool) fixture {
		t.Helper()
		f := fixture{uuid.NewString(), uuid.NewString(), ""}
		f.runtime = "rt-" + f.stream
		var ended any
		if ends {
			ended = startedAt.Add(10 * time.Minute)
		}
		host, cfg := uuid.NewString(), uuid.NewString()
		exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'private',$1::text,$2)`, f.tenant, user)
		exec(`INSERT INTO ai_hosts(id,tenant_id,name) VALUES($1,$2,'host')`, host, f.tenant)
		exec(`INSERT INTO ai_host_configs(id,ai_host_id,tenant_id,version,status) VALUES($1,$2,$3,1,'active')`, cfg, host, f.tenant)
		exec(`INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform_account_id,status,scheduled_start_at,actual_start_at,actual_end_at)
			VALUES($1,$2,$3,$4,'PRIVATE_TITLE','acct','ended',$5,$5,$6)`, f.stream, f.tenant, host, cfg, startedAt, ended)
		exec(`INSERT INTO ai_runtime_sessions(tenant_id,stream_session_id,ai_host_id,ai_host_config_id,runtime_session_id,idempotency_key,request_hash,status,metadata)
			VALUES($1,$2,$3,$4,$5,$5,repeat('a',64),'stopped','{"execution_generation":"g1"}')`, f.tenant, f.stream, host, cfg, f.runtime)
		return f
	}
	a := seed(from.Add(2*time.Hour), true)
	b := seed(from.Add(3*time.Hour), true)
	quiet := seed(from.Add(4*time.Hour), false)
	outside := seed(from.Add(-time.Hour), true) // started before the window
	insertEvent := func(f fixture, kind, key, provider, model, source string, in, out, chars, audio any, seconds any) {
		t.Helper()
		exec(`INSERT INTO session_cost_events(tenant_id,stream_session_id,runtime_session_id,generation,event_id,cost_kind,cost_key,provider,model,usage_source,input_tokens,output_tokens,characters,audio_ms,seconds,occurred_at,content_hash)
			VALUES($1,$2,$3,'g1',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,repeat('e',64))`,
			f.tenant, f.stream, f.runtime, "uk:"+uuid.NewString(), kind, key, provider, model, source, in, out, chars, audio, seconds, from.Add(5*time.Hour))
	}
	insertEvent(a, "LLM", "c1", "openai", "gpt-x", "provider", 400, 100, nil, nil, nil)
	insertEvent(a, "LLM", "c2", "openai", "gpt-x", "provider", 600, 400, nil, nil, nil)
	insertEvent(a, "AVATAR", "s:0", "lemonslice", "", "measured", nil, nil, nil, nil, 60.5)
	insertEvent(b, "LLM", "c1", "openai", "gpt-x", "unknown", nil, nil, nil, nil, nil)
	insertEvent(b, "TTS", "u1", "selfhost", "", "measured", nil, nil, 50, 4000, nil)
	insertEvent(outside, "LLM", "c1", "openai", "gpt-x", "provider", 1, 1, nil, nil, nil)

	// Nobody but the view owner reads the table; the reader role reads the view only.
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	if _, err := tx.Exec(ctx, `SAVEPOINT direct`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM public.session_cost_events`); err == nil {
		t.Fatal("the reader role must not read the source table")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT direct`); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"event_id", "cost_key", "content_hash", "runtime_session_id", "generation"} {
		if _, err := tx.Exec(ctx, `SAVEPOINT col`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT `+column+` FROM public.platform_admin_session_costs_v1 LIMIT 1`); err == nil {
			t.Fatalf("view must not expose %s", column)
		}
		if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT col`); err != nil {
			t.Fatal(err)
		}
	}

	data, err := adminSessionCosts(ctx, tx, businessQuery{From: from, To: to, Limit: 25, ObservedAt: to})
	if err != nil {
		t.Fatal(err)
	}
	if data.Total != 3 || len(data.Sessions) != 3 {
		t.Fatalf("three sessions started in the window (one without evidence, one outside excluded): %+v", data)
	}
	byStream := map[string]costSessionRow{}
	for _, s := range data.Sessions {
		byStream[s.StreamSessionID] = s
	}
	if _, present := byStream[outside.stream]; present {
		t.Fatal("a session started outside the window must not be listed")
	}
	if data.Sessions[0].StreamSessionID != quiet.stream || data.Sessions[2].StreamSessionID != a.stream {
		t.Fatalf("newest first: %+v", data.Sessions)
	}
	if got := byStream[quiet.stream]; len(got.Groups) != 0 || got.EndedAt != nil {
		t.Fatalf("a started session with no evidence has no groups: %+v", got)
	}
	sa := byStream[a.stream]
	if sa.TenantID != a.tenant || len(sa.Groups) != 2 {
		t.Fatalf("session a: %+v", sa)
	}
	for _, g := range sa.Groups {
		switch g.Kind {
		case "LLM":
			if g.Events != 2 || g.InputN != 2 || g.Input != 1000 || g.Output != 500 {
				t.Fatalf("LLM aggregate: %+v", g)
			}
		case "AVATAR":
			if g.Events != 1 || g.SecondsN != 1 || g.Seconds != 60.5 {
				t.Fatalf("AVATAR aggregate: %+v", g)
			}
		default:
			t.Fatalf("unexpected kind %s", g.Kind)
		}
	}
	sb := byStream[b.stream]
	if sb.TenantID != b.tenant || len(sb.Groups) != 2 {
		t.Fatalf("session b must hold only its own evidence: %+v", sb)
	}
	for _, g := range sb.Groups {
		if g.Kind == "LLM" && (g.InputN != 0 || g.Events != 1) {
			t.Fatalf("a provider that reported no tokens keeps NULL, not zero: %+v", g)
		}
	}

	card, err := parseRateCard([]byte(goodCard))
	if err != nil {
		t.Fatal(err)
	}
	res := computeSessionCosts(data, card, businessQuery{From: from, To: to, Limit: 25, ObservedAt: to})
	var gotA, gotB SessionCost
	for _, s := range res.Sessions {
		switch s.StreamSessionID {
		case a.stream:
			gotA = s
		case b.stream:
			gotB = s
		}
	}
	// a: LLM 1000*2/1e6 + 500*8/1e6 = 0.006; AVATAR 60.5/60*0.5 = 0.504167
	if gotA.Kinds["LLM"].Availability != "available" || *gotA.Kinds["LLM"].Value != 0.006 || *gotA.Kinds["AVATAR"].Value != 0.504167 {
		t.Fatalf("session a costs: %+v", gotA.Kinds)
	}
	if gotB.Kinds["LLM"].Availability != "unknown" || gotB.Kinds["LLM"].Reason != "usage_missing" || gotB.Kinds["TTS"].Availability != "available" {
		t.Fatalf("session b costs: %+v", gotB.Kinds)
	}
	if gotA.TotalUSD.Availability != "partial" || gotB.TotalUSD.Availability != "partial" {
		t.Fatalf("totals are partial while LiveKit is unmeasured: %+v %+v", gotA.TotalUSD, gotB.TotalUSD)
	}
	if strings.Contains(string(mustJSON(t, res)), "PRIVATE_TITLE") {
		t.Fatal("no session title may reach the response")
	}

	// Paging stays inside the window.
	page, err := adminSessionCosts(ctx, tx, businessQuery{From: from, To: to, Limit: 1, Offset: 1, ObservedAt: to})
	if err != nil || page.Total != 3 || len(page.Sessions) != 1 || page.Sessions[0].StreamSessionID != b.stream {
		t.Fatalf("page 2: %+v %v", page, err)
	}
	if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	if err := repo.validateRoles(ctx); err != nil {
		t.Fatalf("the restricted roles must still validate with the new view: %v", err)
	}
}
