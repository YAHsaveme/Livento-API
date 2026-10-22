package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCurrentWorkspaceRoleForBodyTenants(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		tenants    []string
		lookupErr  error
		wantRole   string
		wantOK     bool
		wantErr    bool
	}{
		{"current member", "admin", []string{"t1"}, nil, "admin", true, false},
		{"removed after token issue", "", []string{"t1"}, nil, "", false, false},
		{"token without tenant scope", "owner", nil, nil, "", false, false},
		{"other tenant in token", "owner", []string{"t2"}, nil, "", false, false},
		{"database timeout", "", []string{"t1"}, context.DeadlineExceeded, "", false, true},
		{"lookup failure", "", []string{"t1"}, errors.New("offline"), "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := withWorkspaceLookup(func(context.Context, string, string) (string, error) { return tc.role, tc.lookupErr })(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					role, ok, err := CurrentWorkspaceRole(r, "t1")
					if role != tc.wantRole || ok != tc.wantOK || (err != nil) != tc.wantErr {
						t.Fatalf("got %q %v %v", role, ok, err)
					}
				}))
			req := httptest.NewRequest("POST", "/", nil)
			ctx := context.WithValue(req.Context(), UserIDKey, "u1")
			ctx = context.WithValue(ctx, TenantIDsKey, tc.tenants)
			ctx = context.WithValue(ctx, TenantRolesKey, map[string]string{"t1": "owner"})
			h.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
		})
	}
}
