package httpdelivery_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
)

func complete009Binding(t *testing.T, e *facebookSessionEnv, session domain.StreamSession) {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..", "..")
	command := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-run", "^TestFacebook012StreamBindingFixture$", "./cmd/platform-connector-service/internal/repository")
	command.Dir = root
	command.Env = append(os.Environ(), "LIVENTO_012_BINDING_SESSION="+session.ID, "LIVENTO_012_BINDING_TENANT="+session.TenantID,
		"LIVENTO_012_BINDING_CONNECTION="+session.PlatformConnectionID, "LIVENTO_012_BINDING_PAGE="+session.PlatformAccountID)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("real 009 fixture: %v\n%s", err, output)
	}
}

func (e *facebookSessionEnv) readiness(token, sessionID string) domain.SessionReadiness {
	e.t.Helper()
	request, _ := http.NewRequestWithContext(e.t.Context(), http.MethodGet, e.server.URL+"/workspaces/"+e.tenantA+"/streams/"+sessionID+"/readiness", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		e.t.Fatal(err)
	}
	defer response.Body.Close()
	var body struct {
		Data domain.SessionReadiness `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != 200 {
		e.t.Fatalf("readiness %d: %v", response.StatusCode, err)
	}
	return body.Data
}

func TestFacebook012StartReadyGoLiveAndLockContention(t *testing.T) {
	e := newFacebookSessionEnv(t)
	page := "page-" + uuid.NewString()
	connection := e.connection(e.tenantA, "facebook", page, "active", time.Now().Add(time.Hour))
	token := e.token(e.owner, map[string]string{e.tenantA: "owner"})
	base := "/workspaces/" + e.tenantA + "/streams/"
	result := e.call(http.MethodPost, base, token, "", e.facebookBody(connection, page))
	if result.status != 201 {
		t.Fatalf("create = %+v", result)
	}
	session := result.data
	path := base + session.ID
	view := e.readiness(token, session.ID)
	if view.DependencyReady || view.Platform.LiveBound || view.MediaReady || view.ViewerReady {
		t.Fatalf("unbound readiness=%+v", view)
	}
	complete009Binding(t, e, session)

	// Hold the same binding lock as 009 completion. Start must return BUSY
	// immediately and release the stream lock so the provider writer can finish.
	tx, err := e.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `SELECT id FROM facebook_live_bindings WHERE session_id=$1 FOR UPDATE`, session.ID); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	busy := e.call(http.MethodPost, path+"/start", token, "", map[string]any{})
	if busy.status != 409 || busy.code != "FACEBOOK_LIVE_BINDING_BUSY" || time.Since(began) > 3*time.Second {
		t.Fatalf("lock contention=%+v", busy)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	started := e.call(http.MethodPost, path+"/start", token, "", map[string]any{})
	if started.status != 202 || started.data.Status != domain.StatusPreparing || started.data.ExternalSessionID != "live-"+session.ID {
		t.Fatalf("start=%+v", started)
	}
	if got := e.count(`SELECT count(*) FROM stream_session_status_events WHERE session_id=$1 AND to_status='preparing'`, session.ID); got != 1 {
		t.Fatalf("prepare events=%d", got)
	}
	if r := e.call(http.MethodPost, path+"/ready", token, "", map[string]any{"metadata": map[string]any{"merchant_binding_verified": true, "media_ready": true}}); r.code != "READINESS_EVIDENCE_REQUIRED" {
		t.Fatalf("forged ready=%+v", r)
	}

	generation := uuid.NewString()
	runtimeID := "rt-" + generation
	metadata, _ := json.Marshal(map[string]any{"execution_contract": "p0.execution.v1", "execution_generation": generation, "merchant_binding": map[string]any{"generation": generation, "runtime_session_id": runtimeID}})
	e.exec(`INSERT INTO ai_runtime_sessions (id,tenant_id,stream_session_id,ai_host_id,ai_host_config_id,runtime_session_id,idempotency_key,request_hash,status,metadata)
        VALUES ($1,$2,$3,$4,$5,$6,$7,repeat('a',64),'active',$8::jsonb)`, generation, e.tenantA, session.ID, e.hostA, e.configA, runtimeID, "key-"+generation, metadata)
	if r := e.call(http.MethodPost, path+"/ready", token, "", map[string]any{}); r.status != 200 {
		t.Fatalf("ready=%+v", r)
	}
	view = e.readiness(token, session.ID)
	if !view.DependencyReady || !view.Platform.LiveBound || !view.Runtime.MerchantBindingVerified || view.MediaReady || view.ViewerReady || !slices.Contains(view.Blockers, "media_capability_unavailable") {
		t.Fatalf("ready view=%+v", view)
	}
	for _, id := range []string{"injected-live", "live-" + session.ID} {
		if r := e.call(http.MethodPost, path+"/go-live", token, "", map[string]any{"external_session_id": id}); r.status != 403 {
			t.Fatalf("client Live ID=%+v", r)
		}
	}
	if r := e.call(http.MethodPost, path+"/go-live", token, "", map[string]any{}); r.status != 409 || r.code != "MEDIA_CAPABILITY_REQUIRED" {
		t.Fatalf("media gate=%+v", r)
	}
	if got := e.count(`SELECT count(*) FROM stream_sessions WHERE id=$1 AND status='ready' AND external_session_id=$2`, session.ID, "live-"+session.ID); got != 1 {
		t.Fatal("Live ID or status overwritten")
	}
	e.exec(`UPDATE facebook_live_bindings SET state='ended' WHERE session_id=$1`, session.ID)
	view = e.readiness(token, session.ID)
	if view.DependencyReady || view.Platform.LiveBound {
		t.Fatalf("ended binding still ready=%+v", view)
	}
	if r := e.call(http.MethodGet, path+"/readiness", e.token(e.outsider, map[string]string{e.tenantB: "owner"}), "", nil); r.status != 403 {
		t.Fatalf("cross tenant readiness=%+v", r)
	}
}

// Only preparing/ready/live depend on the binding. A runtime failure must not
// wait on, or fail BUSY behind, a 009 writer holding the binding or connection.
func TestFacebook012RuntimeFailureIsNotFencedByBindingWriters(t *testing.T) {
	e := newFacebookSessionEnv(t)
	page := "page-" + uuid.NewString()
	connection := e.connection(e.tenantA, "facebook", page, "active", time.Now().Add(time.Hour))
	token := e.token(e.owner, map[string]string{e.tenantA: "owner"})
	path := "/workspaces/" + e.tenantA + "/streams/"
	created := e.call(http.MethodPost, path, token, "", e.facebookBody(connection, page))
	if created.status != 201 {
		t.Fatalf("create = %+v", created)
	}
	session := created.data
	path += session.ID
	complete009Binding(t, e, session)
	if started := e.call(http.MethodPost, path+"/start", token, "", map[string]any{}); started.status != 202 {
		t.Fatalf("start=%+v", started)
	}
	generation := uuid.NewString()
	metadata, _ := json.Marshal(map[string]any{"execution_contract": "p0.execution.v1", "execution_generation": generation})
	e.exec(`INSERT INTO ai_runtime_sessions (id,tenant_id,stream_session_id,ai_host_id,ai_host_config_id,runtime_session_id,idempotency_key,request_hash,status,metadata)
        VALUES ($1,$2,$3,$4,$5,$6,$7,repeat('a',64),'active',$8::jsonb)`, generation, e.tenantA, session.ID, e.hostA, e.configA, "rt-"+generation, "key-"+generation, metadata)

	tx, err := e.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `SELECT b.id FROM facebook_live_bindings b JOIN platform_connections c ON c.id = b.platform_connection_id
		WHERE b.session_id=$1 FOR UPDATE`, session.ID); err != nil {
		t.Fatal(err)
	}
	if busy := e.call(http.MethodPost, path+"/ready", token, "", map[string]any{}); busy.status != 409 || busy.code != "FACEBOOK_LIVE_BINDING_BUSY" {
		t.Fatalf("ready under binding writer=%+v", busy)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	uc := usecase.NewStreamUsecase(e.repo, usecase.NewLoggingPublisher(slog.New(slog.NewTextHandler(io.Discard, nil))), nil, usecase.Options{})
	failed, err := uc.FailFromRuntime(ctx, e.tenantA, session.ID, domain.RuntimeCallback{Generation: generation})
	if err != nil || failed.Status != domain.StatusFailed {
		t.Fatalf("runtime failure under binding writer: %+v %v", failed, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// 009 writers lock binding -> stream while start locks stream -> binding.
// Interleave both orders: start must succeed or report BUSY, never deadlock.
func TestFacebook012StartVersusBindingWriterNeverDeadlocks(t *testing.T) {
	e := newFacebookSessionEnv(t)
	page := "page-" + uuid.NewString()
	connection := e.connection(e.tenantA, "facebook", page, "active", time.Now().Add(time.Hour))
	token := e.token(e.owner, map[string]string{e.tenantA: "owner"})
	created := e.call(http.MethodPost, "/workspaces/"+e.tenantA+"/streams/", token, "", e.facebookBody(connection, page))
	if created.status != 201 {
		t.Fatalf("create = %+v", created)
	}
	session := created.data
	complete009Binding(t, e, session)
	outcomes := map[string]int{}
	for i := range 20 {
		e.exec(`UPDATE stream_sessions SET status='scheduled' WHERE id=$1`, session.ID)
		locked, done := make(chan struct{}), make(chan error, 1)
		go func() {
			tx, err := e.db.Begin(t.Context())
			if err != nil {
				close(locked)
				done <- err
				return
			}
			defer tx.Rollback(t.Context())
			_, err = tx.Exec(t.Context(), `SELECT id FROM facebook_live_bindings WHERE session_id=$1 FOR UPDATE`, session.ID)
			close(locked)
			if err == nil {
				time.Sleep(time.Duration(i%4) * time.Millisecond)
				_, err = tx.Exec(t.Context(), `UPDATE stream_sessions SET updated_at=now() WHERE id=$1`, session.ID)
			}
			if err == nil {
				err = tx.Commit(t.Context())
			}
			done <- err
		}()
		<-locked
		time.Sleep(time.Duration(i%3) * time.Millisecond)
		started := e.call(http.MethodPost, "/workspaces/"+e.tenantA+"/streams/"+session.ID+"/start", token, "", map[string]any{})
		if err := <-done; err != nil {
			t.Fatalf("iteration %d: 009-order writer failed (deadlock?): %v", i, err)
		}
		switch {
		case started.status == 202 && started.data.Status == domain.StatusPreparing:
			outcomes["started"]++
		case started.status == 409 && started.code == "FACEBOOK_LIVE_BINDING_BUSY":
			outcomes["busy"]++
		default:
			t.Fatalf("iteration %d: start = %+v", i, started)
		}
	}
	t.Logf("start outcomes under contention: %v", outcomes)
}

func runCollectorEligibilityPass(t *testing.T) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-run", "^TestFacebook012CollectorEligibilityFixture$", "./cmd/platform-connector-service/internal/repository")
	command.Dir = filepath.Join("..", "..", "..", "..", "..")
	command.Env = append(os.Environ(), "LIVENTO_012_COLLECTOR_PASS=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("real collector eligibility pass: %v\n%s", err, output)
	}
}

// Layered 011 prerequisite: only C1 start makes the 009 Live collectable, and
// C2 keeps a client go-live from moving the collector to another Live.
func TestFacebook012StartMakesBoundLiveCollectorEligible(t *testing.T) {
	e := newFacebookSessionEnv(t)
	page := "page-" + uuid.NewString()
	connection := e.connection(e.tenantA, "facebook", page, "active", time.Now().Add(time.Hour))
	token := e.token(e.owner, map[string]string{e.tenantA: "owner"})
	body := e.facebookBody(connection, page)
	body["priority"] = 1000000
	created := e.call(http.MethodPost, "/workspaces/"+e.tenantA+"/streams/", token, "", body)
	if created.status != 201 {
		t.Fatalf("create = %+v", created)
	}
	session := created.data
	path := "/workspaces/" + e.tenantA + "/streams/" + session.ID
	live := "live-" + session.ID
	collected := `SELECT count(*) FROM platform_live_comment_bindings WHERE tenant_id=$1 AND session_id=$2 AND platform='facebook'
		AND external_live_id=$3 AND platform_connection_id=$4 AND external_account_id=$5`
	complete009Binding(t, e, session)
	runCollectorEligibilityPass(t)
	if got := e.count(`SELECT count(*) FROM platform_live_comment_bindings WHERE session_id=$1`, session.ID); got != 0 {
		t.Fatalf("scheduled session collected %d bindings", got)
	}
	if r := e.call(http.MethodPost, path+"/start", token, "", map[string]any{}); r.status != 202 {
		t.Fatalf("start = %+v", r)
	}
	for range 2 {
		runCollectorEligibilityPass(t)
		if got := e.count(collected, e.tenantA, session.ID, live, connection, page); got != 1 {
			t.Fatalf("collector bindings for the 009 Live = %d, want exactly 1", got)
		}
	}
	if r := e.call(http.MethodPost, path+"/go-live", token, "", map[string]any{"external_session_id": "injected-live"}); r.status != 403 {
		t.Fatalf("client Live ID = %+v", r)
	}
	runCollectorEligibilityPass(t)
	if got := e.count(collected, e.tenantA, session.ID, live, connection, page); got != 1 {
		t.Fatal("collector moved off the 009 Live")
	}
}
