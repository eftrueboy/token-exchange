package config

import "os"

type Config struct {
	Port             string
	DatabaseURL      string
	ProviderABaseURL string
	ProviderAAPIKey  string
	ProviderAModel   string
	DemoTenantID     string
	DemoUserID       string
	DemoAPIKeyID     string
	AdminToken       string
}

func Load() Config {
	return Config{
		Port:             getenv("GATEWAY_PORT", "8080"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		ProviderABaseURL: os.Getenv("PROVIDER_A_BASE_URL"),
		ProviderAAPIKey:  os.Getenv("PROVIDER_A_API_KEY"),
		ProviderAModel:   os.Getenv("PROVIDER_A_MODEL"),
		DemoTenantID:     getenv("DEMO_TENANT_ID", "tenant_demo"),
		DemoUserID:       getenv("DEMO_USER_ID", "user_demo"),
		DemoAPIKeyID:     getenv("DEMO_API_KEY_ID", "key_demo"),
		AdminToken:       getenv("ADMIN_TOKEN", "change-me"),
	}
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
