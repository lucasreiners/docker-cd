package config_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lucasreiners/docker-cd/internal/config"
)

func TestLoad_Defaults(t *testing.T) {
	os.Unsetenv("PORT")
	os.Unsetenv("PROJECT_NAME")
	os.Unsetenv("DOCKER_SOCKET")

	// Set required git fields to avoid validation errors
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.Port != 8080 {
		t.Errorf("expected default port 8080, got %d", cfg.Port)
	}
	if cfg.ProjectName != "Docker-CD" {
		t.Errorf("expected default project name Docker-CD, got %q", cfg.ProjectName)
	}
	if cfg.DockerSocket != "/var/run/docker.sock" {
		t.Errorf("expected default socket /var/run/docker.sock, got %q", cfg.DockerSocket)
	}
}

func TestLoad_EnvOverrides(t *testing.T) {
	t.Setenv("PORT", "9090")
	t.Setenv("PROJECT_NAME", "TestProject")
	t.Setenv("DOCKER_SOCKET", "/tmp/docker.sock")
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.Port != 9090 {
		t.Errorf("expected port 9090, got %d", cfg.Port)
	}
	if cfg.ProjectName != "TestProject" {
		t.Errorf("expected project name TestProject, got %q", cfg.ProjectName)
	}
	if cfg.DockerSocket != "/tmp/docker.sock" {
		t.Errorf("expected socket /tmp/docker.sock, got %q", cfg.DockerSocket)
	}
}

func TestLoad_InvalidPort(t *testing.T) {
	t.Setenv("PORT", "notanumber")
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")

	cfg, _ := config.Load()

	if cfg.Port != 8080 {
		t.Errorf("expected default port 8080 for invalid PORT env, got %d", cfg.Port)
	}
}

func TestLoad_MissingGitRepoURL(t *testing.T) {
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("GIT_REPO_URL")

	_, errs := config.Load()

	found := false
	for _, e := range errs {
		if e == "GIT_REPO_URL is required" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected GIT_REPO_URL required error, got %v", errs)
	}
}

func TestLoad_NonHTTPSRepoURL(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "git@github.com:org/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")

	_, errs := config.Load()

	found := false
	for _, e := range errs {
		if strings.Contains(e, "must be an HTTPS URL") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected HTTPS URL error, got %v", errs)
	}
}

func TestLoad_MissingAllGitFields(t *testing.T) {
	os.Unsetenv("GIT_REPO_URL")
	os.Unsetenv("GIT_ACCESS_TOKEN")
	os.Unsetenv("GIT_REVISION")

	_, errs := config.Load()

	if len(errs) != 3 {
		t.Errorf("expected 3 errors for all missing git fields, got %d: %v", len(errs), errs)
	}
}

func TestLoad_GitDeployDirDefault(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("GIT_DEPLOY_DIR")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.GitDeployDir != "" {
		t.Errorf("expected empty deploy dir by default, got %q", cfg.GitDeployDir)
	}
}

func TestLoad_GitDeployDirOverride(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("GIT_DEPLOY_DIR", "deployments/host-a")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.GitDeployDir != "deployments/host-a" {
		t.Errorf("expected deploy dir deployments/host-a, got %q", cfg.GitDeployDir)
	}
}

func TestLoad_WebhookSecretDefault(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("WEBHOOK_SECRET")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.WebhookSecret != "" {
		t.Errorf("expected empty webhook secret by default, got %q", cfg.WebhookSecret)
	}
}

func TestLoad_WebhookSecretOverride(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("WEBHOOK_SECRET", "my-secret-value")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.WebhookSecret != "my-secret-value" {
		t.Errorf("expected webhook secret my-secret-value, got %q", cfg.WebhookSecret)
	}
}

func TestLoad_RefreshPollIntervalDefault(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("REFRESH_POLL_INTERVAL")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.RefreshPollInterval != 0 {
		t.Errorf("expected zero poll interval by default, got %v", cfg.RefreshPollInterval)
	}
}

func TestLoad_RefreshPollIntervalValid(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("REFRESH_POLL_INTERVAL", "60s")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.RefreshPollInterval != 60*time.Second {
		t.Errorf("expected 60s poll interval, got %v", cfg.RefreshPollInterval)
	}
}

func TestLoad_RefreshPollIntervalInvalid(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("REFRESH_POLL_INTERVAL", "notaduration")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.RefreshPollInterval != 0 {
		t.Errorf("expected zero poll interval for invalid value, got %v", cfg.RefreshPollInterval)
	}
}

func TestLoad_ReconcileEnabledDefault(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("RECONCILE_ENABLED")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if !cfg.ReconcileEnabled {
		t.Error("expected ReconcileEnabled true by default")
	}
}

func TestLoad_ReconcileEnabledFalse(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("RECONCILE_ENABLED", "false")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.ReconcileEnabled {
		t.Error("expected ReconcileEnabled false")
	}
}

func TestLoad_ReconcileRemoveEnabledDefault(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("RECONCILE_REMOVE_ENABLED")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.ReconcileRemoveEnabled {
		t.Error("expected ReconcileRemoveEnabled false by default")
	}
}

func TestLoad_ReconcileRemoveEnabledTrue(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("RECONCILE_REMOVE_ENABLED", "true")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if !cfg.ReconcileRemoveEnabled {
		t.Error("expected ReconcileRemoveEnabled true")
	}
}

func TestLoad_DriftPolicyDefault(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	os.Unsetenv("DRIFT_POLICY")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.DriftPolicy != "revert" {
		t.Errorf("expected drift policy revert by default, got %q", cfg.DriftPolicy)
	}
}

func TestLoad_DriftPolicyFlag(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("DRIFT_POLICY", "flag")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.DriftPolicy != "flag" {
		t.Errorf("expected drift policy flag, got %q", cfg.DriftPolicy)
	}
}

func TestLoad_DriftPolicyInvalid(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	t.Setenv("DRIFT_POLICY", "invalid")

	cfg, errs := config.Load()

	if len(errs) != 0 {
		t.Fatalf("expected no errors, got %v", errs)
	}
	if cfg.DriftPolicy != "revert" {
		t.Errorf("expected drift policy revert for invalid value, got %q", cfg.DriftPolicy)
	}
}

func TestLoad_FreshnessDefaultsAndRegistryPolicy(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")

	cfg, errs := config.Load()
	if len(errs) != 0 || !cfg.FreshnessEnabled {
		t.Fatalf("freshness should be enabled by default: %v", errs)
	}
	if got := strings.Join(cfg.FreshnessRegistries, ","); got != "docker.io,ghcr.io,quay.io,registry.k8s.io" {
		t.Errorf("default registries = %q", got)
	}
	if len(cfg.FreshnessPrivateRegistries) != 0 || len(cfg.FreshnessInsecureRegistries) != 0 || cfg.FreshnessTransport != nil {
		t.Errorf("private or insecure access granted by default: %+v", cfg)
	}

	t.Setenv("FRESHNESS_ALLOWED_REGISTRIES", " registry.internal:5000 , ghcr.io ,")
	t.Setenv("FRESHNESS_PRIVATE_REGISTRIES", "registry.internal:5000")
	t.Setenv("FRESHNESS_INSECURE_REGISTRIES", "registry.internal:5000")
	cfg, errs = config.Load()
	if len(errs) != 0 {
		t.Fatalf("valid policy rejected: %v", errs)
	}
	policy := cfg.FreshnessPolicy()
	if strings.Join(policy.Allowed, ",") != "registry.internal:5000,ghcr.io" || strings.Join(policy.Private, ",") != "registry.internal:5000" || strings.Join(policy.Insecure, ",") != "registry.internal:5000" {
		t.Errorf("policy = %+v", policy)
	}

	t.Setenv("FRESHNESS_ALLOWED_REGISTRIES", "")
	t.Setenv("FRESHNESS_PRIVATE_REGISTRIES", "")
	t.Setenv("FRESHNESS_INSECURE_REGISTRIES", "")
	if cfg, errs = config.Load(); len(errs) != 0 || len(cfg.FreshnessRegistries) != 0 {
		t.Errorf("an empty allowlist must allow nothing: %v %v", cfg.FreshnessRegistries, errs)
	}
}

func TestLoad_FreshnessRejectsUnsafeRegistryPolicy(t *testing.T) {
	t.Setenv("GIT_REPO_URL", "https://github.com/example/repo.git")
	t.Setenv("GIT_ACCESS_TOKEN", "tok")
	t.Setenv("GIT_REVISION", "main")
	for name, env := range map[string][2]string{
		"private registry not allowlisted":  {"FRESHNESS_PRIVATE_REGISTRIES", "registry.internal:5000"},
		"insecure registry not allowlisted": {"FRESHNESS_INSECURE_REGISTRIES", "registry.internal:5000"},
		"URL instead of host":               {"FRESHNESS_ALLOWED_REGISTRIES", "https://ghcr.io/owner"},
		"credentials in entry":              {"FRESHNESS_ALLOWED_REGISTRIES", "user:secret@ghcr.io"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(env[0], env[1])
			_, errs := config.Load()
			if len(errs) != 1 || !strings.Contains(errs[0], "freshness registry policy") {
				t.Fatalf("policy accepted: %v", errs)
			}
			if strings.Contains(errs[0], "secret") {
				t.Fatal("configuration value echoed in error")
			}
			t.Setenv("FRESHNESS_ENABLED", "false")
			if _, errs := config.Load(); len(errs) != 0 {
				t.Fatalf("disabled feature still validated: %v", errs)
			}
		})
	}
}
