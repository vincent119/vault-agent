package configs

import "testing"

func validTestConfig() Config {
	return Config{
		App:           AppConfig{Env: "dev"},
		Webhook:       WebhookConfig{Port: 8443, AuthMode: "bearer", BearerTokenFile: "/run/secrets/token"},
		Operations:    OperationsConfig{Port: 8081},
		Authorization: AuthorizationConfig{Enabled: true, PolicyFile: "/etc/policy.yaml"},
		SecretFetch: SecretFetchConfig{
			TimeoutSeconds:             defaultSecretFetchTimeoutSeconds,
			MaxAttempts:                defaultSecretFetchMaxAttempts,
			InitialBackoffMilliseconds: defaultSecretFetchInitialBackoffMilliseconds,
			MaxBackoffMilliseconds:     defaultSecretFetchMaxBackoffMilliseconds,
			MaxConcurrentRequests:      defaultSecretFetchMaxConcurrentRequests,
			MaxQueuedRequests:          defaultSecretFetchMaxQueuedRequests,
		},
	}
}

func TestConfig_SecretFetchValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*SecretFetchConfig)
	}{
		{name: "zero timeout", mutate: func(c *SecretFetchConfig) { c.TimeoutSeconds = 0 }},
		{name: "zero attempts", mutate: func(c *SecretFetchConfig) { c.MaxAttempts = 0 }},
		{name: "zero initial backoff", mutate: func(c *SecretFetchConfig) { c.InitialBackoffMilliseconds = 0 }},
		{name: "initial exceeds maximum", mutate: func(c *SecretFetchConfig) { c.InitialBackoffMilliseconds = c.MaxBackoffMilliseconds + 1 }},
		{name: "zero concurrency", mutate: func(c *SecretFetchConfig) { c.MaxConcurrentRequests = 0 }},
		{name: "negative queue", mutate: func(c *SecretFetchConfig) { c.MaxQueuedRequests = -1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validTestConfig()
			tt.mutate(&cfg.SecretFetch)
			if err := cfg.Validate(); err == nil {
				t.Fatal("invalid secret fetch config must be rejected")
			}
		})
	}

	cfg := validTestConfig()
	cfg.SecretFetch.MaxQueuedRequests = 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("zero queue capacity must be accepted: %v", err)
	}
}

func TestLoadConfig_SecretFetchDefaultsAndEnvironment(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("AUTHORIZATION_POLICY_FILE", "/etc/policy.yaml")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		want := SecretFetchConfig{4, 3, 100, 800, 16, 32}
		if cfg.SecretFetch != want {
			t.Fatalf("secret fetch defaults = %+v, want %+v", cfg.SecretFetch, want)
		}
	})

	t.Run("environment", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("AUTHORIZATION_POLICY_FILE", "/etc/policy.yaml")
		t.Setenv("SECRET_FETCH_TIMEOUT_SECONDS", "7")
		t.Setenv("SECRET_FETCH_MAX_ATTEMPTS", "2")
		t.Setenv("SECRET_FETCH_INITIAL_BACKOFF_MILLISECONDS", "25")
		t.Setenv("SECRET_FETCH_MAX_BACKOFF_MILLISECONDS", "200")
		t.Setenv("SECRET_FETCH_MAX_CONCURRENT_REQUESTS", "8")
		t.Setenv("SECRET_FETCH_MAX_QUEUED_REQUESTS", "0")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		want := SecretFetchConfig{7, 2, 25, 200, 8, 0}
		if cfg.SecretFetch != want {
			t.Fatalf("secret fetch environment config = %+v, want %+v", cfg.SecretFetch, want)
		}
	})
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

func TestAppConfig_Addr(t *testing.T) {
	tests := []struct {
		name string
		port int
		want string
	}{
		{name: "default port", want: ":8080"},
		{name: "configured port", port: 9090, want: ":9090"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (AppConfig{Port: tt.port}).Addr(); got != tt.want {
				t.Fatalf("Addr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestConfig_AdditionalSecurityValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "webhook port below range", mutate: func(c *Config) { c.Webhook.Port = 0 }},
		{name: "webhook port above range", mutate: func(c *Config) { c.Webhook.Port = 65536 }},
		{name: "operations port below range", mutate: func(c *Config) { c.Operations.Port = 0 }},
		{name: "operations port above range", mutate: func(c *Config) { c.Operations.Port = 65536 }},
		{
			name: "mtls without client CA",
			mutate: func(c *Config) {
				c.Webhook.AuthMode = "mtls"
				c.Webhook.ClientCAFile = ""
				c.Webhook.AllowedPrincipals = []string{"client"}
			},
		},
		{
			name: "mtls without allowed principals",
			mutate: func(c *Config) {
				c.Webhook.AuthMode = "mtls"
				c.Webhook.ClientCAFile = "/run/secrets/ca.crt"
				c.Webhook.AllowedPrincipals = nil
			},
		},
		{
			name: "bearer without token file",
			mutate: func(c *Config) {
				c.Webhook.AuthMode = "bearer"
				c.Webhook.BearerTokenFile = " "
			},
		},
		{name: "zero maximum backoff", mutate: func(c *Config) { c.SecretFetch.MaxBackoffMilliseconds = 0 }},
		{name: "timeout duration overflow", mutate: func(c *Config) { c.SecretFetch.TimeoutSeconds = int(^uint(0) >> 1) }},
		{
			name: "initial backoff duration overflow",
			mutate: func(c *Config) {
				maximum := int(^uint(0) >> 1)
				c.SecretFetch.InitialBackoffMilliseconds = maximum
				c.SecretFetch.MaxBackoffMilliseconds = maximum
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validTestConfig()
			tt.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("Validate() error = nil, want validation failure")
			}
		})
	}
}

func TestConfig_NormalizesWebhookAuthMode(t *testing.T) {
	cfg := validTestConfig()
	cfg.Webhook.AuthMode = "  BeArEr  "
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if cfg.Webhook.AuthMode != "bearer" {
		t.Fatalf("normalized auth mode = %q, want bearer", cfg.Webhook.AuthMode)
	}
}
