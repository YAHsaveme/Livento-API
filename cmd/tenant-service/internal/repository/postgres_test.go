package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/pashagolub/pgxmock/v4"
)

func TestCreateTenant(t *testing.T) {
	mock, err := pgxmock.NewPool()
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}
	defer mock.Close()

	repo := NewPostgresTenantRepository(mock)

	now := time.Now().UTC()
	tenant := &domain.Tenant{
		ID:        "tenant-123",
		Name:      "Test Tenant",
		Slug:      "test-tenant",
		CreatedBy: "user-456",
		Config:    map[string]interface{}{"theme": "dark"},
		CreatedAt: now,
		UpdatedAt: now,
	}

	query := `INSERT INTO tenants \(id, name, slug, created_by, config, created_at, updated_at\) VALUES \(\$1, \$2, \$3, \$4, \$5, \$6, \$7\)`
	mock.ExpectExec(query).
		WithArgs(tenant.ID, tenant.Name, tenant.Slug, tenant.CreatedBy, tenant.Config, tenant.CreatedAt, tenant.UpdatedAt).
		WillReturnResult(pgxmock.NewResult("INSERT", 1))

	err = repo.CreateTenant(context.Background(), tenant)
	if err != nil {
		t.Errorf("error was not expected while creating tenant: %s", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetTenantByID(t *testing.T) {
	mock, err := pgxmock.NewPool()
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}
	defer mock.Close()

	repo := NewPostgresTenantRepository(mock)
	now := time.Now().UTC()

	query := `SELECT id, name, slug, created_by, config, created_at, updated_at FROM tenants WHERE id = \$1`

	rows := pgxmock.NewRows([]string{"id", "name", "slug", "created_by", "config", "created_at", "updated_at"}).
		AddRow("tenant-123", "Test Tenant", "test-tenant", "user-456", map[string]interface{}{"theme": "dark"}, now, now)

	mock.ExpectQuery(query).WithArgs("tenant-123").WillReturnRows(rows)

	tenant, err := repo.GetTenantByID(context.Background(), "tenant-123")
	if err != nil {
		t.Errorf("error was not expected while getting tenant: %s", err)
	}
	if tenant == nil || tenant.ID != "tenant-123" {
		t.Errorf("unexpected tenant returned")
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetTenantByID_NotFound(t *testing.T) {
	mock, err := pgxmock.NewPool()
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}
	defer mock.Close()

	repo := NewPostgresTenantRepository(mock)

	query := `SELECT id, name, slug, created_by, config, created_at, updated_at FROM tenants WHERE id = \$1`
	mock.ExpectQuery(query).WithArgs("tenant-not-found").WillReturnRows(pgxmock.NewRows([]string{"id"}))

	tenant, err := repo.GetTenantByID(context.Background(), "tenant-not-found")
	if err != nil {
		t.Errorf("error was not expected, expecting nil tenant, got: %s", err)
	}
	if tenant != nil {
		t.Errorf("expected nil tenant, got: %v", tenant)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestDeleteTenant(t *testing.T) {
	mock, err := pgxmock.NewPool()
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}
	defer mock.Close()

	repo := NewPostgresTenantRepository(mock)

	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM tenant_members WHERE tenant_id = \$1`).WithArgs("tenant-123").WillReturnResult(pgxmock.NewResult("DELETE", 1))
	query := `DELETE FROM tenants WHERE id = \$1`
	mock.ExpectExec(query).WithArgs("tenant-123").WillReturnResult(pgxmock.NewResult("DELETE", 1))
	mock.ExpectCommit()

	err = repo.DeleteTenant(context.Background(), "tenant-123")
	if err != nil {
		t.Errorf("error was not expected while deleting tenant: %s", err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}
