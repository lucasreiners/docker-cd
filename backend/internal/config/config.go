package config

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lucasreiners/docker-cd/internal/freshness"
)

// DriftPolicy constants define how to handle configuration drift.
const (
	DriftPolicyRevert = "revert" // Automatically revert to desired state
	DriftPolicyFlag   = "flag"   // Flag drift but don't auto-revert
)

// Config holds runtime configuration for the Docker-CD service.
type Config struct {
	Port         int
	ProjectName  string
	DockerSocket string
	DataDir      string

	// Git repository settings
	GitRepoURL     string
	GitAccessToken string
	GitRevision    string
	GitDeployDir   string

	// Refresh settings
	WebhookSecret       string
	RefreshPollInterval time.Duration

	// Reconcile settings
	ReconcileEnabled       bool
	ReconcileRemoveEnabled bool
	DriftPolicy            string // "revert" or "flag"

	// Updater settings
	UpdaterEnabled bool   // UPDATER_ENABLED
	UpdaterCron    string // UPDATER_CRON

	FreshnessEnabled            bool
	FreshnessRegistries         []string
	FreshnessPrivateRegistries  []string
	FreshnessInsecureRegistries []string
	// FreshnessTransport replaces the policy-checking registry dialer in isolated
	// tests. It is never read from the environment.
	FreshnessTransport http.RoundTripper
}

// Load reads configuration from environment variables, falling back to defaults.
// It returns the config and a slice of validation errors for required git fields.
func Load() (Config, []string) {
	port := 8080
	if v := os.Getenv("PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			port = p
		}
	}

	projectName := "Docker-CD"
	if v := os.Getenv("PROJECT_NAME"); v != "" {
		projectName = v
	}

	dockerSocket := "/var/run/docker.sock"
	if v := os.Getenv("DOCKER_SOCKET"); v != "" {
		dockerSocket = v
	}

	gitRepoURL := os.Getenv("GIT_REPO_URL")
	gitAccessToken := os.Getenv("GIT_ACCESS_TOKEN")
	gitRevision := os.Getenv("GIT_REVISION")
	gitDeployDir := os.Getenv("GIT_DEPLOY_DIR")

	webhookSecret := os.Getenv("WEBHOOK_SECRET")

	var refreshPollInterval time.Duration
	if v := os.Getenv("REFRESH_POLL_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil && d > 0 {
			refreshPollInterval = d
		}
	}

	reconcileEnabled := true
	if v := os.Getenv("RECONCILE_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			reconcileEnabled = b
		}
	}

	reconcileRemoveEnabled := false
	if v := os.Getenv("RECONCILE_REMOVE_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			reconcileRemoveEnabled = b
		}
	}

	driftPolicy := DriftPolicyRevert
	if v := os.Getenv("DRIFT_POLICY"); v != "" {
		v = strings.ToLower(v)
		if v == DriftPolicyRevert || v == DriftPolicyFlag {
			driftPolicy = v
		}
	}

	// Updater settings
	updaterEnabled := false
	if v := os.Getenv("UPDATER_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			updaterEnabled = b
		}
	}

	updaterCron := "0 3 * * *" // Default: 3 AM UTC daily
	if v := os.Getenv("UPDATER_CRON"); v != "" {
		updaterCron = v
	}

	cfg := Config{
		DataDir:                     os.Getenv("DATA_DIR"),
		Port:                        port,
		ProjectName:                 projectName,
		DockerSocket:                dockerSocket,
		GitRepoURL:                  gitRepoURL,
		GitAccessToken:              gitAccessToken,
		GitRevision:                 gitRevision,
		GitDeployDir:                gitDeployDir,
		WebhookSecret:               webhookSecret,
		RefreshPollInterval:         refreshPollInterval,
		ReconcileEnabled:            reconcileEnabled,
		ReconcileRemoveEnabled:      reconcileRemoveEnabled,
		DriftPolicy:                 driftPolicy,
		UpdaterEnabled:              updaterEnabled,
		UpdaterCron:                 updaterCron,
		FreshnessEnabled:            os.Getenv("FRESHNESS_ENABLED") != "false",
		FreshnessRegistries:         registryList("FRESHNESS_ALLOWED_REGISTRIES", "docker.io,ghcr.io,quay.io,registry.k8s.io"),
		FreshnessPrivateRegistries:  registryList("FRESHNESS_PRIVATE_REGISTRIES", ""),
		FreshnessInsecureRegistries: registryList("FRESHNESS_INSECURE_REGISTRIES", ""),
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "/data"
	}

	var errs []string
	if cfg.GitRepoURL == "" {
		errs = append(errs, "GIT_REPO_URL is required")
	} else {
		u, err := url.Parse(cfg.GitRepoURL)
		if err != nil || !strings.EqualFold(u.Scheme, "https") {
			errs = append(errs, fmt.Sprintf("GIT_REPO_URL must be an HTTPS URL, got %q", cfg.GitRepoURL))
		}
	}
	if cfg.GitAccessToken == "" {
		errs = append(errs, "GIT_ACCESS_TOKEN is required")
	}
	if cfg.GitRevision == "" {
		errs = append(errs, "GIT_REVISION is required")
	}
	if cfg.FreshnessEnabled && cfg.FreshnessPolicy().Validate() != nil {
		errs = append(errs, "Invalid freshness registry policy; use exact host[:port] entries and allowlist private/insecure registries first")
	}

	return cfg, errs
}

// Validate performs additional runtime validation checks.
func (c *Config) Validate() error {
	if c.FreshnessEnabled {
		if err := c.FreshnessPolicy().Validate(); err != nil {
			return err
		}
	}
	// Validate drift policy is valid
	if c.DriftPolicy != DriftPolicyRevert && c.DriftPolicy != DriftPolicyFlag {
		return fmt.Errorf("invalid drift policy %q, must be %q or %q",
			c.DriftPolicy, DriftPolicyRevert, DriftPolicyFlag)
	}

	// Validate port is in valid range
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("invalid port %d, must be between 1 and 65535", c.Port)
	}

	// Validate Git URL is parseable (in case Load was bypassed)
	if c.GitRepoURL != "" {
		u, err := url.Parse(c.GitRepoURL)
		if err != nil {
			return fmt.Errorf("invalid GIT_REPO_URL: %w", err)
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return fmt.Errorf("GIT_REPO_URL must use HTTPS scheme, got %q", u.Scheme)
		}
	}

	return nil
}

func registryList(key, fallback string) []string {
	value, exists := os.LookupEnv(key)
	if !exists {
		value = fallback
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}
func (c Config) FreshnessPolicy() freshness.Policy {
	return freshness.Policy{Allowed: c.FreshnessRegistries, Private: c.FreshnessPrivateRegistries, Insecure: c.FreshnessInsecureRegistries}
}
