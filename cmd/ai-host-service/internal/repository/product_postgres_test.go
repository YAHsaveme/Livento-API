package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

// Runs against a throwaway PostgreSQL that already has migrations 1..N applied:
//
//	PRODUCT_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/livento go test ./internal/repository/
//
// It skips when the variable is not set, so a plain `go test ./...` stays offline.
func productTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("PRODUCT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PRODUCT_TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type seeded struct{ tenant, other, user, session string }

func seed(t *testing.T, db *pgxpool.Pool) seeded {
	t.Helper()
	ctx := context.Background()
	var s seeded
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES (gen_random_uuid()::text || '@test.local', 'x') RETURNING id::text`).Scan(&s.user))
	for _, dst := range []*string{&s.tenant, &s.other} {
		must(db.QueryRow(ctx, `INSERT INTO tenants (name, slug, created_by) VALUES ('t', gen_random_uuid()::text, $1) RETURNING id::text`, s.user).Scan(dst))
	}
	var host, config string
	must(db.QueryRow(ctx, `INSERT INTO ai_hosts (tenant_id, name) VALUES ($1, 'h') RETURNING id::text`, s.tenant).Scan(&host))
	must(db.QueryRow(ctx, `INSERT INTO ai_host_configs (ai_host_id, tenant_id, version) VALUES ($1, $2, 1) RETURNING id::text`, host, s.tenant).Scan(&config))
	must(db.QueryRow(ctx, `
		INSERT INTO stream_sessions (tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, scheduled_start_at, status, auto_start)
		VALUES ($1, $2, $3, 's', 'pending-connection', now() + interval '1 hour', 'draft', false) RETURNING id::text`,
		s.tenant, host, config).Scan(&s.session))
	return s
}

func ptr[T any](v T) *T { return &v }

func TestProductLifecycleAndTenantIsolation(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)

	p, err := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{
		Name: ptr("Áo thun"), SKU: ptr("SKU-1"), ShortDescription: ptr("Áo cotton"), PriceVND: ptr(int64(189000)),
		Stock: ptr(7), Status: ptr(domain.ProductStatusActive),
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.PriceVND != 189000 || p.Stock != 7 || p.Status != "active" || p.SKU != "SKU-1" {
		t.Fatalf("created product: %+v", p)
	}
	if _, err := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Trùng"), SKU: ptr("SKU-1"), PriceVND: ptr(int64(1)), Stock: ptr(0), Status: ptr("active")}); !errors.Is(err, domain.ErrSKUTaken) {
		t.Fatalf("duplicate sku in the same workspace: %v", err)
	}
	// The same SKU is fine in another workspace.
	if _, err := repo.CreateProduct(ctx, s.other, s.user, domain.ProductInput{Name: ptr("Khác"), SKU: ptr("SKU-1"), PriceVND: ptr(int64(1)), Stock: ptr(0), Status: ptr("active")}); err != nil {
		t.Fatalf("same sku in another workspace: %v", err)
	}

	// Update only the price; name and stock stay, an inventory snapshot is not added for a price change.
	p, err = repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(199000))})
	if err != nil || p.PriceVND != 199000 || p.Stock != 7 || p.Name != "Áo thun" {
		t.Fatalf("price update: %+v %v", p, err)
	}
	p, err = repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Stock: ptr(3), SKU: ptr("")})
	if err != nil || p.Stock != 3 || p.SKU != "" {
		t.Fatalf("stock update and sku clear: %+v %v", p, err)
	}

	// Tenant isolation on every read and write.
	if _, err := repo.GetProduct(ctx, s.other, p.ID); !errors.Is(err, domain.ErrProductNotFound) {
		t.Fatalf("other workspace must not read: %v", err)
	}
	if _, err := repo.UpdateProduct(ctx, s.other, p.ID, domain.ProductInput{Name: ptr("Hack")}); !errors.Is(err, domain.ErrProductNotFound) {
		t.Fatalf("other workspace must not update: %v", err)
	}
	if _, err := repo.CreateClaim(ctx, s.other, p.ID, s.user, "feature", "Một sự thật từ nơi khác"); !errors.Is(err, domain.ErrProductNotFound) {
		t.Fatalf("other workspace must not add claims: %v", err)
	}
	if list, _ := repo.ListProducts(ctx, s.other, true); len(list) != 1 || list[0].Name != "Khác" {
		t.Fatalf("list is scoped: %+v", list)
	}

	// Claims: draft first, approval is explicit, editing the wording sends it back to draft.
	c, err := repo.CreateClaim(ctx, s.tenant, p.ID, s.user, "feature", "Vải cotton, có size S, M, L.")
	if err != nil || c.Status != "draft" {
		t.Fatalf("new claim: %+v %v", c, err)
	}
	if _, err = repo.UpdateClaim(ctx, s.tenant, p.ID, c.ID, domain.ClaimInput{Status: ptr("approved"), ExpectedText: ptr("Một bản khác đã được đọc")}); !errors.Is(err, domain.ErrClaimStale) {
		t.Fatalf("approving a wording that is not the stored one must be refused: %v", err)
	}
	c, err = repo.UpdateClaim(ctx, s.tenant, p.ID, c.ID, domain.ClaimInput{Status: ptr("approved"), ExpectedText: ptr(c.Text)})
	if err != nil || c.Status != "approved" {
		t.Fatalf("approve: %+v %v", c, err)
	}
	same, _ := repo.UpdateClaim(ctx, s.tenant, p.ID, c.ID, domain.ClaimInput{Text: ptr(c.Text)})
	if same.Status != "approved" {
		t.Fatalf("saving the same wording keeps the approval: %+v", same)
	}
	c, err = repo.UpdateClaim(ctx, s.tenant, p.ID, c.ID, domain.ClaimInput{Text: ptr("Vải cotton 100%, có size S, M, L."), Status: ptr("approved"), ExpectedText: ptr(c.Text)})
	if err != nil || c.Status != "draft" {
		t.Fatalf("new wording must be approved again: %+v %v", c, err)
	}
	if _, err := repo.UpdateClaim(ctx, s.other, p.ID, c.ID, domain.ClaimInput{Status: ptr("approved"), ExpectedText: ptr(c.Text)}); !errors.Is(err, domain.ErrClaimNotFound) {
		t.Fatalf("other workspace must not approve: %v", err)
	}
	if got, _ := repo.GetProduct(ctx, s.tenant, p.ID); got.PendingClaims != 1 || got.ApprovedClaims != 0 || len(got.Claims) != 1 {
		t.Fatalf("claim counts: %+v", got)
	}
	legacy, err := repo.CreateClaim(ctx, s.tenant, p.ID, s.user, "feature", "Vải <b>cotton</b> 😍")
	if err != nil {
		t.Fatal(err)
	}
	approval := domain.ClaimInput{Status: ptr("approved"), ExpectedText: ptr("Bản cũ"), ApprovedText: ptr("Vải cotton")}
	if _, err := repo.UpdateClaim(ctx, s.tenant, p.ID, legacy.ID, approval); !errors.Is(err, domain.ErrClaimStale) {
		t.Fatalf("cleaning an approval must still check the expected text: %v", err)
	}
	approval.ExpectedText = &legacy.Text
	legacy, err = repo.UpdateClaim(ctx, s.tenant, p.ID, legacy.ID, approval)
	if err != nil || legacy.Status != "approved" || legacy.Text != "Vải cotton" {
		t.Fatalf("approve with cleaned wording: %+v %v", legacy, err)
	}

	// Session product set: replace, order, featured first, ownership, lock.
	p2, _ := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Túi vải"), PriceVND: ptr(int64(149000)), Stock: ptr(1), Status: ptr("active")})
	set, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p2.ID, p.ID})
	if err != nil || len(set.ProductIDs) != 2 || set.ProductIDs[0] != p2.ID {
		t.Fatalf("set: %+v %v", set, err)
	}
	set, _ = repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p.ID})
	if len(set.ProductIDs) != 1 || set.ProductIDs[0] != p.ID {
		t.Fatalf("replace drops the rest: %+v", set)
	}
	var featured int
	_ = db.QueryRow(ctx, `SELECT count(*) FROM stream_session_products WHERE session_id = $1 AND is_featured`, s.session).Scan(&featured)
	var variant *string
	_ = db.QueryRow(ctx, `SELECT variant_id::text FROM stream_session_products WHERE session_id = $1`, s.session).Scan(&variant)
	if featured != 1 || variant == nil {
		t.Fatalf("featured=%d variant=%v", featured, variant)
	}
	if _, err := repo.SetSessionProducts(ctx, s.other, s.session, []string{p.ID}); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Fatalf("other workspace must not touch the session: %v", err)
	}
	foreign, _ := repo.ListProducts(ctx, s.other, true)
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{foreign[0].ID}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("a product of another workspace must be refused: %v", err)
	}
	archived, _ := repo.UpdateProduct(ctx, s.tenant, p2.ID, domain.ProductInput{Status: ptr("archived")})
	if archived.Status != "archived" {
		t.Fatal("archive")
	}
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p2.ID}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("an archived product must be refused: %v", err)
	}
	if active, _ := repo.ListProducts(ctx, s.tenant, false); len(active) != 1 {
		t.Fatalf("archived products are hidden by default: %d", len(active))
	}

	if _, err := db.Exec(ctx, `UPDATE stream_sessions SET status = 'live' WHERE id = $1`, s.session); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p.ID}); !errors.Is(err, domain.ErrSessionLocked) {
		t.Fatalf("a live session is locked: %v", err)
	}
	if got, _ := repo.GetSessionProducts(ctx, s.tenant, s.session); !got.Locked {
		t.Fatalf("locked flag: %+v", got)
	}
}

// What ai-connector reads for a session must be exactly what this API wrote: approved claims only,
// with the price from the default variant.
func TestWrittenCatalogIsWhatTheAIContextReads(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)
	p, _ := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Bình"), PriceVND: ptr(int64(259000)), Stock: ptr(10), Status: ptr("active")})
	approved, _ := repo.CreateClaim(ctx, s.tenant, p.ID, s.user, "feature", "Bình inox 500ml, nắp xoay.")
	_, _ = repo.CreateClaim(ctx, s.tenant, p.ID, s.user, "feature", "Một câu chưa được duyệt.")
	if _, err := repo.UpdateClaim(ctx, s.tenant, p.ID, approved.ID, domain.ClaimInput{Status: ptr("approved")}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p.ID}); err != nil {
		t.Fatal(err)
	}
	var name string
	var price string
	err := db.QueryRow(ctx, `
		SELECT p.name, v.price_amount::text
		FROM stream_session_products sp
		JOIN product_catalog_items p ON p.id = sp.product_id AND p.tenant_id = sp.tenant_id
		JOIN product_variants v ON v.id = sp.variant_id
		WHERE sp.tenant_id = $1 AND sp.session_id = $2 AND p.ai_visibility <> 'hidden' AND p.status IN ('active', 'out_of_stock')`,
		s.tenant, s.session).Scan(&name, &price)
	if err != nil || name != "Bình" || price != "259000.00" {
		t.Fatalf("what the AI context query sees: %q %q %v", name, price, err)
	}
	var approvedCount int
	_ = db.QueryRow(ctx, `SELECT count(*) FROM product_claims WHERE tenant_id = $1 AND product_id = $2 AND status = 'approved'`, s.tenant, p.ID).Scan(&approvedCount)
	if approvedCount != 1 {
		t.Fatalf("only the approved claim is eligible: %d", approvedCount)
	}
}

func startRuntimeSession(t *testing.T, db *pgxpool.Pool, s seeded, status string) {
	t.Helper()
	insertRuntimeSession(t, db, s, status, "0 seconds")
}

// The table's updated_at trigger rewrites it on every UPDATE, so an old row is created by INSERT.
func insertRuntimeSession(t *testing.T, db *pgxpool.Pool, s seeded, status, age string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, `DELETE FROM ai_runtime_sessions WHERE stream_session_id = $1`, s.session); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(ctx, `
		INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, idempotency_key, request_hash, status, updated_at)
		SELECT tenant_id, id, ai_host_id, ai_host_config_id, 'k-' || id::text, repeat('a', 64), $2, now() - $3::interval FROM stream_sessions WHERE id = $1`, s.session, status, age)
	if err != nil {
		t.Fatal(err)
	}
}

// Once the session started preparing content, the facts it was prepared with must not move.
func TestPreparedSessionFreezesItsProducts(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)
	p, _ := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Bình"), PriceVND: ptr(int64(259000)), Stock: ptr(10), Status: ptr("active")})
	claim, _ := repo.CreateClaim(ctx, s.tenant, p.ID, s.user, "feature", "Bình inox 500ml, nắp xoay.")
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p.ID}); err != nil {
		t.Fatal(err)
	}
	// Before preparation starts everything is editable.
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(249000))}); err != nil {
		t.Fatalf("editable before preparation: %v", err)
	}
	startRuntimeSession(t, db, s, "active")
	for name, call := range map[string]func() error{
		"price": func() error {
			_, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(1))})
			return err
		},
		"archive": func() error {
			_, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Status: ptr("archived")})
			return err
		},
		"new claim": func() error {
			_, err := repo.CreateClaim(ctx, s.tenant, p.ID, s.user, "feature", "Một sự thật mới thêm vào")
			return err
		},
		"approve": func() error {
			_, err := repo.UpdateClaim(ctx, s.tenant, p.ID, claim.ID, domain.ClaimInput{Status: ptr("approved"), ExpectedText: ptr(claim.Text)})
			return err
		},
	} {
		if err := call(); !errors.Is(err, domain.ErrProductInUse) {
			t.Errorf("%s while a session is preparing: got %v, want ErrProductInUse", name, err)
		}
	}
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{}); !errors.Is(err, domain.ErrSessionLocked) {
		t.Fatalf("the session product set is frozen too: %v", err)
	}
	// A finished runtime session releases the products.
	if _, err := db.Exec(ctx, `UPDATE ai_runtime_sessions SET status = 'stopped' WHERE stream_session_id = $1`, s.session); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(239000))}); err != nil {
		t.Fatalf("released after the runtime session stopped: %v", err)
	}
}

// ai-connector turns ai_summary into an "allowed claim" when a product has no approved claims, so this API
// must never fill it from the short description.
func TestShortDescriptionNeverBecomesAnAllowedFact(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)
	p, _ := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Áo"), ShortDescription: ptr("Cam kết bền mãi mãi"), PriceVND: ptr(int64(1)), Stock: ptr(1), Status: ptr("active")})
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{ShortDescription: ptr("Rẻ nhất thị trường")}); err != nil {
		t.Fatal(err)
	}
	var summary string
	if err := db.QueryRow(ctx, `SELECT ai_summary FROM product_catalog_items WHERE id = $1`, p.ID).Scan(&summary); err != nil || summary != "" {
		t.Fatalf("ai_summary must stay empty, got %q (%v)", summary, err)
	}
}

// The inventory the AI reads is the latest snapshot: successive edits must keep increasing captured_at.
func TestInventorySnapshotsAreOrderedByWriteOrder(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)
	p, _ := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Áo"), PriceVND: ptr(int64(1)), Stock: ptr(5), Status: ptr("active")})
	for _, stock := range []int{9, 2, 7} {
		if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Stock: ptr(stock)}); err != nil {
			t.Fatal(err)
		}
	}
	var latest int
	if err := db.QueryRow(ctx, `SELECT available_quantity FROM product_inventory_snapshots WHERE product_id = $1 ORDER BY captured_at DESC LIMIT 1`, p.ID).Scan(&latest); err != nil || latest != 7 {
		t.Fatalf("latest snapshot must be the last write: %d %v", latest, err)
	}
}

// A start or stop that never finished must not lock products for ever.
func TestStaleRuntimeStartDoesNotFreezeProducts(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)
	p, _ := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{Name: ptr("Bình"), PriceVND: ptr(int64(1)), Stock: ptr(1), Status: ptr("active")})
	if _, err := repo.SetSessionProducts(ctx, s.tenant, s.session, []string{p.ID}); err != nil {
		t.Fatal(err)
	}
	startRuntimeSession(t, db, s, "starting")
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(2))}); !errors.Is(err, domain.ErrProductInUse) {
		t.Fatalf("a fresh start freezes the product: %v", err)
	}
	insertRuntimeSession(t, db, s, "starting", "20 minutes")
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(3))}); err != nil {
		t.Fatalf("a start stuck for 20 minutes must release the product: %v", err)
	}
	// An active session still freezes it, however long it has been running.
	insertRuntimeSession(t, db, s, "active", "5 hours")
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{PriceVND: ptr(int64(4))}); !errors.Is(err, domain.ErrProductInUse) {
		t.Fatalf("an active session keeps the freeze: %v", err)
	}
}

// The pronunciation round-trips: nil keeps it, "" clears it, and the database refuses one without a brand.
func TestBrandPronunciationRoundTrip(t *testing.T) {
	db := productTestDB(t)
	repo := NewPostgresProductRepository(db)
	ctx := context.Background()
	s := seed(t, db)
	p, err := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{
		Name: ptr("Áo"), Brand: ptr("Livento"), BrandPronunciation: ptr("Lai-ven-to"), PriceVND: ptr(int64(1)), Stock: ptr(1), Status: ptr("active"),
	})
	if err != nil || p.Brand != "Livento" || p.BrandPronunciation != "Lai-ven-to" {
		t.Fatalf("create: %+v %v", p, err)
	}
	p, err = repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Name: ptr("Áo thun")})
	if err != nil || p.BrandPronunciation != "Lai-ven-to" {
		t.Fatalf("an update that does not send it keeps it: %+v %v", p, err)
	}
	if list, _ := repo.ListProducts(ctx, s.tenant, false); len(list) != 1 || list[0].BrandPronunciation != "Lai-ven-to" {
		t.Fatalf("list carries it: %+v", list)
	}
	p, err = repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{BrandPronunciation: ptr("")})
	if err != nil || p.BrandPronunciation != "" || p.Brand != "Livento" {
		t.Fatalf("an empty value clears it: %+v %v", p, err)
	}
	var stored *string
	if err := db.QueryRow(ctx, `SELECT brand_pronunciation FROM product_catalog_items WHERE id = $1`, p.ID).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("cleared means NULL: %v %v", stored, err)
	}
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Brand: ptr(""), BrandPronunciation: ptr("Lai-ven-to")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("a pronunciation without a brand is refused: %v", err)
	}
	// The repository validates against the row it locked, not against what a caller read earlier:
	// A sets the pronunciation, then B (validated by nobody else) changes the brand to a word it contains.
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{BrandPronunciation: ptr("Lai-ven-to")}); err != nil {
		t.Fatalf("A: %v", err)
	}
	if _, err := repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Brand: ptr("Lai")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("B must be refused against the stored pronunciation: %v", err)
	}
	p, err = repo.UpdateProduct(ctx, s.tenant, p.ID, domain.ProductInput{Brand: ptr("")})
	if err != nil || p.Brand != "" || p.BrandPronunciation != "" {
		t.Fatalf("clearing the brand clears its pronunciation in the same write: %+v %v", p, err)
	}
	if _, err := repo.CreateProduct(ctx, s.tenant, s.user, domain.ProductInput{
		Name: ptr("Mũ"), BrandPronunciation: ptr("Lai-ven-to"), PriceVND: ptr(int64(1)), Stock: ptr(1), Status: ptr("active"),
	}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("create without a brand is refused by the CHECK: %v", err)
	}
}
