package contract

import (
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTask3ReviewDeploymentOwnerCommandConfiguration(t *testing.T) {
	for _, path := range []string{"docker-compose.yaml", "deployments/free-preview/compose.yaml"} {
		t.Run(path, func(t *testing.T) {
			var doc struct {
				Services map[string]struct {
					Environment any `yaml:"environment"`
				} `yaml:"services"`
			}
			if err := yaml.Unmarshal([]byte(readContractFile(t, filepath.Join("../..", path))), &doc); err != nil {
				t.Fatal(err)
			}
			env := func(service string) map[string]any {
				t.Helper()
				value, ok := doc.Services[service].Environment.(map[string]any)
				if !ok {
					t.Fatalf("%s environment must be a mapping", service)
				}
				return value
			}
			for service, names := range map[string][]string{
				"platform-admin-service": {"LIVENTO_PLATFORM_ADMIN_PROFILE_MANAGE_SUBJECTS", "LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS", "LIVENTO_INTERNAL_SERVICE_SECRET"},
				"customer-service":       {"LIVENTO_PLATFORM_ADMIN_JWT_SECRET", "LIVENTO_PLATFORM_ADMIN_SUBJECTS", "LIVENTO_PLATFORM_ADMIN_PROFILE_MANAGE_SUBJECTS", "LIVENTO_INTERNAL_SERVICE_SECRET"},
				"auth-service":           {"LIVENTO_PLATFORM_ADMIN_JWT_SECRET", "LIVENTO_PLATFORM_ADMIN_SUBJECTS", "LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS", "LIVENTO_INTERNAL_SERVICE_SECRET"},
			} {
				for _, name := range names {
					value := env(service)[name]
					if value != "${"+name+":-}" && value != "${"+name+":?"+name+" is required}" {
						t.Errorf("%s %s must reference its exact environment name without literal credential/default; configured=%v", service, name, value != nil)
					}
				}
			}
			for name, origin := range map[string]string{"LIVENTO_PLATFORM_ADMIN_CUSTOMER_BASE_URL": "http://customer-service:8012", "LIVENTO_PLATFORM_ADMIN_AUTH_BASE_URL": "http://auth-service:8001"} {
				value := env("platform-admin-service")[name]
				if value != origin && value != "${"+name+":-"+origin+"}" {
					t.Errorf("%s must default to canonical owning origin %s", name, origin)
				}
			}
		})
	}
	shared := readContractFile(t, "../admincommand/command.go")
	main := readContractFile(t, "../../cmd/platform-admin-service/main.go")
	for _, name := range []string{"LIVENTO_PLATFORM_ADMIN_JWT_SECRET", "LIVENTO_PLATFORM_ADMIN_SUBJECTS", "LIVENTO_INTERNAL_SERVICE_SECRET"} {
		if !strings.Contains(shared, `"`+name+`"`) {
			t.Errorf("owner guard no longer reads deployment name %s", name)
		}
	}
	for _, name := range []string{"LIVENTO_PLATFORM_ADMIN_CUSTOMER_BASE_URL", "LIVENTO_PLATFORM_ADMIN_AUTH_BASE_URL", "LIVENTO_PLATFORM_ADMIN_PROFILE_MANAGE_SUBJECTS", "LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS", "LIVENTO_INTERNAL_SERVICE_SECRET"} {
		if !strings.Contains(main, `"`+name+`"`) {
			t.Errorf("Admin no longer reads deployment name %s", name)
		}
	}
}
