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
		t.Fatal("production 停用 webhook 認證時預期驗證失敗")
	}
}

func TestConfig_AuthorizationSwitch(t *testing.T) {
	cfg := validTestConfig()
	cfg.Authorization = AuthorizationConfig{Enabled: false}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("停用 authorization 時不應要求 policy：%v", err)
	}
}

func TestConfig_PolicySourceMutualExclusion(t *testing.T) {
	cfg := validTestConfig()
	cfg.Authorization.PolicyDir = "/etc/policies"
	if err := cfg.Validate(); err == nil {
		t.Fatal("同時設定 policy_file 與 policy_dir 時預期驗證失敗")
	}

	cfg = validTestConfig()
	cfg.Authorization.PolicyFile = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("啟用 authorization 但未設定 policy 來源時預期驗證失敗")
	}
}

func TestConfig_InvalidAuthMode(t *testing.T) {
	cfg := validTestConfig()
	cfg.Webhook.AuthMode = "anonymous"
	if err := cfg.Validate(); err == nil {
		t.Fatal("未知 auth mode 時預期驗證失敗")
	}
}

func TestConfig_ListenerPorts(t *testing.T) {
	cfg := validTestConfig()
	cfg.Operations.Port = cfg.Webhook.Port
	if err := cfg.Validate(); err == nil {
		t.Fatal("兩個 listener 使用相同 port 時預期驗證失敗")
	}
}
