package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Form v2 on the real order path: side files (reference photo, logo, reference video) are sealed and attached with the order,
// the slot types are enforced, the form is hashed after the server fills it (replay stable), the cap is 10.

func (e *mediaEnv) uploadKind(kind, name, contentType string, size int64) string {
	e.t.Helper()
	tk, err := e.m.PresignInputKind(context.Background(), e.tenant, e.user, kind, name, contentType, size)
	if err != nil {
		e.t.Fatalf("presign %s: %v", kind, err)
	}
	e.put(tk.FileID, size, contentType)
	return tk.FileID
}

// compact undoes the whitespace JSONB adds when it hands the stored form back.
func compact(f json.RawMessage) string {
	return strings.NewReplacer(`": `, `":`, `, `, `,`).Replace(string(f))
}

func v2Body(extra string) json.RawMessage {
	return json.RawMessage(`{"form_version":2,"rights_confirmed":true,"product_name":"Áo","product_type":"Khác","selling_points":"Mềm mát","colors_materials":"Cotton","purpose":"shopee"` + extra + `}`)
}

func TestMediaFormV2OrderWithSideFilesChargesOnceAndReplays(t *testing.T) {
	e := newMediaEnv(t, 20)
	ctx := context.Background()
	product := e.upload(2000, "image/jpeg")
	ref := e.uploadKind("reference", "r.webp", "image/webp", 3000)
	logo := e.uploadKind("logo", "l.png", "image/png", 4000)
	form := v2Body(`,"logo_mode":"add_logo","logo_file_id":"` + logo + `","reference_file_ids":["` + ref + `"],"overlay_text":"Sale"`)
	in := SubmitInput{OrderType: "photo", Quantity: 2, Form: form, FileIDs: []string{product}}
	o, replayed, err := e.m.SubmitOrder(ctx, e.tenant, e.user, "v2-key-0001", in)
	if err != nil || replayed || o.UnitsCharged != 2 {
		t.Fatalf("submit: %+v %v %v", o, replayed, err)
	}
	if n := e.count(`SELECT count(*) FROM media_order_files WHERE order_id=$1 AND role='input' AND status='ready'`, o.ID); n != 3 {
		t.Fatalf("product + reference + logo must all be attached, got %d", n)
	}
	for _, want := range []string{`"form_version":2`, `"risk_flags":["add_logo","overlay_text"]`, `"primary_file_id":"` + product + `"`, `"background":"white"`} {
		if !strings.Contains(compact(o.Form), want) {
			t.Errorf("stored form lacks %s: %s", want, compact(o.Form))
		}
	}
	again, replayed, err := e.m.SubmitOrder(ctx, e.tenant, e.user, "v2-key-0001", in)
	if err != nil || !replayed || again.ID != o.ID || e.wallet.Balance() != 18 {
		t.Fatalf("replay must return the order without a second charge: %v %v balance=%d", err, replayed, e.wallet.Balance())
	}
	other := in
	other.Form = v2Body(`,"overlay_text":"Other"`)
	if _, _, err = e.m.SubmitOrder(ctx, e.tenant, e.user, "v2-key-0001", other); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("same key with another form must conflict: %v", err)
	}
}

func TestMediaFormV2VideoOrderWithReferenceVideo(t *testing.T) {
	e := newMediaEnv(t, 5)
	e.wallet.setBalance("video", 3)
	ctx := context.Background()
	product := e.upload(2000, "image/png")
	clip := e.uploadKind("reference_video", "demo.mov", "video/quicktime", 90<<20)
	o, _, err := e.m.SubmitOrder(ctx, e.tenant, e.user, "v2-video-01", SubmitInput{OrderType: "video", Quantity: 1, FileIDs: []string{product},
		Form: v2Body(`,"video_type":"demo","reference_video_file_id":"` + clip + `","duration_seconds":60`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(compact(o.Form), `"duration_seconds":15`) || !strings.Contains(compact(o.Form), `"risk_flags":["demo_video","reference_video"]`) ||
		e.wallet.BalanceOf("video") != 2 || e.wallet.BalanceOf("photo") != 5 {
		t.Fatalf("video v2: %s video=%d", compact(o.Form), e.wallet.BalanceOf("video"))
	}
	// A video over 100 MB is refused at presign, as are a video as logo kind and an unknown kind.
	for _, c := range []struct {
		kind, ct string
		size     int64
	}{{"reference_video", "video/mp4", 101 << 20}, {"logo", "image/jpeg", 10}, {"logo", "image/png", 6 << 20}, {"product", "video/mp4", 10}, {"reference", "video/quicktime", 10}, {"nope", "image/png", 10}} {
		if _, err := e.m.PresignInputKind(ctx, e.tenant, e.user, c.kind, "x", c.ct, c.size); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("presign %+v must be refused: %v", c, err)
		}
	}
}

func TestMediaFormV2RefusesWrongSlotsAndOverCapWithoutCharging(t *testing.T) {
	e := newMediaEnv(t, 50)
	ctx := context.Background()
	product := e.upload(2000, "image/jpeg")
	jpegLogo := e.upload(1000, "image/jpeg") // a jpeg cannot fill the logo slot
	video := e.uploadKind("reference_video", "v.mp4", "video/mp4", 1000)
	otherTenant := newMediaEnv(t, 5)
	foreign := otherTenant.uploadKind("logo", "l.png", "image/png", 1000)
	for name, c := range map[string]struct {
		qty  int
		ids  []string
		body string
	}{
		"jpeg as logo":              {1, []string{product}, `,"logo_mode":"add_logo","logo_file_id":"` + jpegLogo + `"`},
		"video as reference photo":  {1, []string{product}, `,"reference_file_ids":["` + video + `"]`},
		"video as product photo":    {1, []string{video}, ``},
		"logo of another workspace": {1, []string{product}, `,"logo_mode":"add_logo","logo_file_id":"` + foreign + `"`},
	} {
		_, _, err := e.m.SubmitOrder(ctx, e.tenant, e.user, "slot-"+strings.ReplaceAll(name, " ", "-"), SubmitInput{OrderType: "photo", Quantity: c.qty, FileIDs: c.ids, Form: v2Body(c.body)})
		if !errors.Is(err, domain.ErrFileInvalid) {
			t.Errorf("%s: want FILE_INVALID, got %v", name, err)
		}
	}
	if _, _, err := e.m.SubmitOrder(ctx, e.tenant, e.user, "cap-eleven-1", SubmitInput{OrderType: "photo", Quantity: 11, FileIDs: []string{product}, Form: v2Body(``)}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("quantity 11: %v", err)
	}
	if _, _, err := e.m.SubmitOrder(ctx, e.tenant, e.user, "cap-ten-0001", SubmitInput{OrderType: "photo", Quantity: 10, FileIDs: []string{product}, Form: v2Body(``)}); err != nil {
		t.Errorf("quantity 10: %v", err)
	}
	if e.wallet.Balance() != 40 {
		t.Errorf("only the 10-photo order may be charged, balance %d", e.wallet.Balance())
	}
}

// A version-1 form keeps working end to end, including a quantity above the new cap being refused at the app.
func TestMediaFormV1OrderUnchanged(t *testing.T) {
	e := newMediaEnv(t, 50)
	o, _, err := e.submit("v1-unchanged-1", 3, e.upload(1000, "image/jpeg"))
	if err != nil || strings.Contains(compact(o.Form), "form_version") || !strings.Contains(compact(o.Form), `"must_keep_notes":"giữ logo"`) {
		t.Fatalf("v1: %s %v", compact(o.Form), err)
	}
}
