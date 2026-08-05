package configs

import "testing"

func validTestConfig() Config {
	return Config{
		App:           AppConfig{Env: "dev"},
		Webhook:       WebhookConfig{Port: 8443, AuthMode: "bearer", BearerTokenFile: "/run/secrets/token"},
		Operations:    OperationsConfig{Port: 8081},
		Authorization: AuthorizationConfig{Enabled: true, PolicyFile: "/etc/policy.yaml"},
	}
}

func TestConfig_ProductionWebhookAuthRequired(t *testing.T) {
	cfg := validTestConfig()
	cfg.App.Env = "prod"
	cfg.Webhook.AuthMode = "disabled"
	if err := cfg.Validate(); err == nil {
		t.Fatal("production must reject disabled webhook authentication")
	}
}

func TestConfig_AuthorizationSwitch(t *testing.T) {
	cfg := validTestConfig()
	cfg.Authorization = AuthorizationConfig{Enabled: false}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled authorization must not require a policy: %v", err)
	}
}

func TestConfig_PolicySourceMutualExclusion(t *testing.T) {
	cfg := validTestConfig()
	cfg.Authorization.PolicyDir = "/etc/policies"
	if err := cfg.Validate(); err == nil {
		t.Fatal("policy_file and policy_dir must be mutually exclusive")
	}

	cfg = validTestConfig()
	cfg.Authorization.PolicyFile = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("enabled authorization must require a policy source")
	}
}

func TestConfig_AuthorizationReloadInterval(t *testing.T) {
	if defaultAuthorizationReloadIntervalSeconds != 30 {
		t.Fatalf("default authorization reload interval = %d, want 30", defaultAuthorizationReloadIntervalSeconds)
	}

	cfg := validTestConfig()
	cfg.Authorization.ReloadIntervalSeconds = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative authorization reload interval must be rejected")
	}

	cfg.Authorization.ReloadIntervalSeconds = 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("zero authorization reload interval must disable hot reload: %v", err)
	}
}

func TestConfig_AuthorizationAuditRequiresEnabledForIdentity(t *testing.T) {
	cfg := validTestConfig()
	cfg.Authorization.Audit.IncludeIdentity = true
	if err := cfg.Validate(); err == nil {
		t.Fatal("identity audit without audit enabled must be rejected")
	}
	cfg.Authorization.Audit.Enabled = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("enabled identity audit must be accepted: %v", err)
	}
}

func TestLoadConfig_AuthorizationReloadIntervalDefaultAndEnvironment(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("AUTHORIZATION_POLICY_FILE", "/etc/policy.yaml")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if cfg.Authorization.ReloadIntervalSeconds != 30 {
			t.Fatalf("reload interval = %d, want 30", cfg.Authorization.ReloadIntervalSeconds)
		}
	})

	t.Run("environment disables reload", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("AUTHORIZATION_POLICY_FILE", "/etc/policy.yaml")
		t.Setenv("AUTHORIZATION_RELOAD_INTERVAL_SECONDS", "0")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if cfg.Authorization.ReloadIntervalSeconds != 0 {
			t.Fatalf("reload interval = %d, want 0", cfg.Authorization.ReloadIntervalSeconds)
		}
	})
}

func TestLoadConfig_AuthorizationAuditEnvironment(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("AUTHORIZATION_POLICY_FILE", "/etc/policy.yaml")
	t.Setenv("AUTHORIZATION_AUDIT_ENABLED", "true")
	t.Setenv("AUTHORIZATION_AUDIT_INCLUDE_IDENTITY", "true")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if !cfg.Authorization.Audit.Enabled || !cfg.Authorization.Audit.IncludeIdentity {
		t.Fatalf("authorization audit config = %+v, want both enabled", cfg.Authorization.Audit)
	}
}

func TestConfig_InvalidAuthMode(t *testing.T) {
	cfg := validTestConfig()
	cfg.Webhook.AuthMode = "anonymous"
	if err := cfg.Validate(); err == nil {
		t.Fatal("unknown authentication mode must be rejected")
	}
}

func TestConfig_ListenerPorts(t *testing.T) {
	cfg := validTestConfig()
	cfg.Operations.Port = cfg.Webhook.Port
	if err := cfg.Validate(); err == nil {
		t.Fatal("listener ports must differ")
	}
}
