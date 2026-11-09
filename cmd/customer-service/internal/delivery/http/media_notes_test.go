package httpdelivery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
)

// notesStore overrides only the two note methods; any other store call panics (nil embedded interface), which proves the
// note routes touch nothing else.
type notesStore struct {
	usecase.MediaOrderStore
	added []domain.MediaOrderNote
	order string
}

func (s *notesStore) AddMediaNote(_ context.Context, orderID, author, body string) (*domain.MediaOrderNote, error) {
	if orderID != s.order {
		return nil, domain.ErrNotFound
	}
	n := domain.MediaOrderNote{ID: int64(len(s.added) + 1), Author: author, Body: body, CreatedAt: time.Unix(1_700_000_000, 0).UTC()}
	s.added = append(s.added, n)
	return &n, nil
}

func (s *notesStore) ListMediaNotes(_ context.Context, orderID string, _ int) ([]domain.MediaOrderNote, error) {
	if orderID != s.order {
		return nil, domain.ErrNotFound
	}
	return append([]domain.MediaOrderNote{}, s.added...), nil
}

const notesOrderID = "22222222-2222-4222-8222-222222222222"

func notesRouter(store *notesStore) http.Handler {
	h := (&Handler{}).WithMediaOrders(usecase.NewMediaOrders(store, nil, nil, usecase.MediaOrdersConfig{Enabled: true}, nil))
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), mediaActorKey{}, "operator-1")))
		})
	})
	r.Get("/{orderID}/notes", h.mediaGate(h.teamNotes))
	r.Post("/{orderID}/notes", h.mediaGate(h.teamAddNote))
	return r
}

func notesCall(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestTeamNotesAddAndListRecordTheAuthor(t *testing.T) {
	store := &notesStore{order: notesOrderID}
	h := notesRouter(store)
	rec := notesCall(h, "POST", "/"+notesOrderID+"/notes", `{"text":"  khách hay đổi ý  "}`)
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), `"author":"operator-1"`) || !strings.Contains(rec.Body.String(), `"text":"khách hay đổi ý"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	rec = notesCall(h, "GET", "/"+notesOrderID+"/notes", "")
	var got struct {
		Data struct {
			Notes []struct{ Author, Text string } `json:"notes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got.Data.Notes) != 1 || got.Data.Notes[0].Author != "operator-1" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestTeamNoteValidation(t *testing.T) {
	store := &notesStore{order: notesOrderID}
	h := notesRouter(store)
	long := strings.Repeat("ạ", 2001)
	for name, c := range map[string]struct {
		path, body string
		want       int
	}{
		"empty":          {"/" + notesOrderID + "/notes", `{"text":""}`, 400},
		"blank":          {"/" + notesOrderID + "/notes", `{"text":"   "}`, 400},
		"too long":       {"/" + notesOrderID + "/notes", `{"text":"` + long + `"}`, 400},
		"control char":   {"/" + notesOrderID + "/notes", `{"text":"a\u0000b"}`, 400},
		"unknown field":  {"/" + notesOrderID + "/notes", `{"text":"x","author":"someone else"}`, 400},
		"not json":       {"/" + notesOrderID + "/notes", `nope`, 400},
		"bad order id":   {"/not-a-uuid/notes", `{"text":"x"}`, 404},
		"unknown order":  {"/33333333-3333-4333-8333-333333333333/notes", `{"text":"x"}`, 404},
		"exactly 2000":   {"/" + notesOrderID + "/notes", `{"text":"` + strings.Repeat("ạ", 2000) + `"}`, 201},
		"newline is ok":  {"/" + notesOrderID + "/notes", `{"text":"a\nb"}`, 201},
		"list bad id":    {"/xyz/notes", ``, 404},
		"list not found": {"/33333333-3333-4333-8333-333333333333/notes", ``, 404},
	} {
		method := "POST"
		if c.body == "" {
			method = "GET"
		}
		if rec := notesCall(h, method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s: got %d want %d (%s)", name, rec.Code, c.want, rec.Body.String())
		}
	}
}

// Notes are team-only: the order view (customer and team) has no notes field, and the customer routes have no notes path.
func TestNotesNeverReachCustomerSurfaces(t *testing.T) {
	h := (&Handler{}).WithMediaOrders(usecase.NewMediaOrders(nil, nil, nil, usecase.MediaOrdersConfig{Enabled: true}, nil))
	o := &domain.MediaOrder{ID: notesOrderID, Status: domain.MediaStatusNew, OrderType: domain.MediaTypePhoto, Quantity: 1, Form: json.RawMessage(`{}`),
		Events: []domain.MediaOrderEvent{{EventType: "claimed", ActorKind: "operator", ActorID: "op", Detail: json.RawMessage(`{}`), CreatedAt: time.Now()}}}
	for _, team := range []bool{false, true} {
		raw, err := json.Marshal(h.mediaView(o, team))
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		_ = json.Unmarshal(raw, &keys)
		for k := range keys {
			if strings.Contains(strings.ToLower(k), "note") && k != "delivery_note" {
				t.Errorf("team=%v: order view exposes %q", team, k)
			}
		}
	}
	router := chi.NewRouter()
	h.registerMediaOrders(router)
	seen := 0
	_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasSuffix(route, "/notes") || strings.HasSuffix(route, "/notes/") {
			seen++
			if !strings.HasPrefix(route, "/internal/v1/admin/media-orders/") {
				t.Errorf("notes route outside the internal team group: %s %s", method, route)
			}
		}
		return nil
	})
	if seen != 2 {
		t.Fatalf("expected GET and POST notes under the internal team group, saw %d", seen)
	}
}
