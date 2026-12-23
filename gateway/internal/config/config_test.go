package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func clearProviderEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"APP_ENV",
		"ADMIN_TOKEN",
		"ADMIN_SESSION_TTL",
		"ADMIN_COOKIE_SECURE",
		"GATEWAY_PORT",
		"DATABASE_URL",
		"DEMO_TENANT_ID",
		"DEMO_USER_ID",
		"DEMO_API_KEY_ID",
		"PROVIDERS_JSON",
		"PROVIDER_A_BASE_URL",
		"PROVIDER_A_API_KEY",
		"PROVIDER_A_MODEL",
		"MAX_REQUEST_BODY_BYTES",
		"REDIS_ADDR",
		"REDIS_PASSWORD",
		"RATE_LIMIT_RPM",
		"RATE_LIMIT_TIMEOUT",
		"PROVIDER_NON_STREAM_TIMEOUT",
		"PROVIDER_STREAM_IDLE_TIMEOUT",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadMultipleProviders(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDERS_JSON", `[{"name":"tokenhub","baseURL":"https://tokenhub.example/v1","apiKey":"key-a"},{"name":"partner-a","baseURL":"https://partner.example/v1/","apiKey":"key-b"}]`)
	t.Setenv("PROVIDER_A_BASE_URL", "https://legacy.example/v1")
	t.Setenv("PROVIDER_A_API_KEY", "legacy-key")
	t.Setenv("PROVIDER_A_MODEL", "hy4")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []ProviderConfig{
		{Name: "tokenhub", BaseURL: "https://tokenhub.example/v1", APIKey: "key-a"},
		{Name: "partner-a", BaseURL: "https://partner.example/v1/", APIKey: "key-b"},
	}
	if !reflect.DeepEqual(cfg.Providers, want) {
		t.Fatalf("Providers = %+v, want %+v", cfg.Providers, want)
	}
	// ProviderA fields remain available for Admin runtime enrichment.
	if cfg.ProviderABaseURL != "https://legacy.example/v1" || cfg.ProviderAAPIKey != "legacy-key" || cfg.ProviderAModel != "hy4" {
		t.Fatalf("ProviderA fields not preserved: %+v", cfg)
	}
}

func TestLoadLegacyProviderAFallback(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDER_A_BASE_URL", "https://tokenhub.tencentmaas.com/v1")
	t.Setenv("PROVIDER_A_API_KEY", "legacy-key")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []ProviderConfig{{
		Name:    "tokenhub",
		BaseURL: "https://tokenhub.tencentmaas.com/v1",
		APIKey:  "legacy-key",
	}}
	if !reflect.DeepEqual(cfg.Providers, want) {
		t.Fatalf("Providers = %+v, want %+v", cfg.Providers, want)
	}
	if cfg.ProviderABaseURL != "https://tokenhub.tencentmaas.com/v1" || cfg.ProviderAAPIKey != "legacy-key" {
		t.Fatalf("ProviderA fields not preserved: %+v", cfg)
	}
}

func TestLoadBlankProvidersJSONUsesLegacyFallback(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDERS_JSON", "   ")
	t.Setenv("PROVIDER_A_BASE_URL", "https://legacy.example/v1")
	t.Setenv("PROVIDER_A_API_KEY", "legacy-key")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Providers) != 1 || cfg.Providers[0].Name != "tokenhub" || cfg.Providers[0].BaseURL != "https://legacy.example/v1" {
		t.Fatalf("Providers = %+v, want single tokenhub from ProviderA", cfg.Providers)
	}
}

func TestLoadNoProvidersConfigured(t *testing.T) {
	clearProviderEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Providers) != 0 {
		t.Fatalf("Providers = %+v, want empty", cfg.Providers)
	}
}

func TestLoadInvalidProvidersJSON(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantSubstr string
	}{
		{name: "malformed json", raw: `[{"name":"a",]`, wantSubstr: "PROVIDERS_JSON"},
		{name: "trailing garbage", raw: `[{"name":"tokenhub","baseURL":"https://a","apiKey":"k"}] trailing`, wantSubstr: "PROVIDERS_JSON"},
		{name: "empty array", raw: `[]`, wantSubstr: "non-empty JSON array"},
		{name: "json null", raw: `null`, wantSubstr: "non-empty JSON array"},
		{name: "not an array object", raw: `{"name":"tokenhub"}`, wantSubstr: "PROVIDERS_JSON"},
		{name: "not an array string", raw: `"tokenhub"`, wantSubstr: "PROVIDERS_JSON"},
		{name: "null element", raw: `[null]`, wantSubstr: "PROVIDERS_JSON[0]"},
		{name: "wrong element type", raw: `["tokenhub"]`, wantSubstr: "PROVIDERS_JSON"},
		{name: "missing name", raw: `[{"baseURL":"https://a","apiKey":"k"}]`, wantSubstr: `missing required field "name"`},
		{name: "missing baseURL", raw: `[{"name":"tokenhub","apiKey":"k"}]`, wantSubstr: `missing required field "baseURL"`},
		{name: "missing apiKey", raw: `[{"name":"tokenhub","baseURL":"https://a"}]`, wantSubstr: `missing required field "apiKey"`},
		{name: "empty name", raw: `[{"name":"  ","baseURL":"https://a","apiKey":"k"}]`, wantSubstr: `field "name" must not be empty`},
		{name: "empty baseURL", raw: `[{"name":"tokenhub","baseURL":"","apiKey":"k"}]`, wantSubstr: `field "baseURL" must not be empty`},
		{name: "empty apiKey", raw: `[{"name":"tokenhub","baseURL":"https://a","apiKey":" "}]`, wantSubstr: `field "apiKey" must not be empty`},
		{name: "non-string name", raw: `[{"name":123,"baseURL":"https://a","apiKey":"k"}]`, wantSubstr: `field "name" must be a string`},
		{
			name:       "duplicate names",
			raw:        `[{"name":"tokenhub","baseURL":"https://a","apiKey":"k"},{"name":"tokenhub","baseURL":"https://b","apiKey":"k2"}]`,
			wantSubstr: `duplicate provider name "tokenhub"`,
		},
		{
			name:       "second entry missing field",
			raw:        `[{"name":"tokenhub","baseURL":"https://a","apiKey":"k"},{"name":"partner","baseURL":"https://b"}]`,
			wantSubstr: `PROVIDERS_JSON[1]: missing required field "apiKey"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("PROVIDERS_JSON", tc.raw)
			t.Setenv("PROVIDER_A_BASE_URL", "https://legacy.example/v1")
			t.Setenv("PROVIDER_A_API_KEY", "legacy-key")

			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
			if strings.Contains(err.Error(), "legacy-key") || strings.Contains(err.Error(), `"k"`) {
				t.Fatalf("Load() error leaked API key: %q", err.Error())
			}
		})
	}
}

func TestLoadProvidersJSONSnakeCaseAliases(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDERS_JSON", `[{"name":"partner-a","base_url":"https://partner.example/v1","api_key":"key-a"}]`)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []ProviderConfig{{Name: "partner-a", BaseURL: "https://partner.example/v1", APIKey: "key-a"}}
	if !reflect.DeepEqual(cfg.Providers, want) {
		t.Fatalf("Providers = %+v, want %+v", cfg.Providers, want)
	}
}

func TestLoadTrimsProviderWhitespace(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("PROVIDERS_JSON", `[{"name":" tokenhub ","baseURL":" https://tokenhub.example/v1 ","apiKey":" key-a "}]`)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []ProviderConfig{{Name: "tokenhub", BaseURL: "https://tokenhub.example/v1", APIKey: "key-a"}}
	if !reflect.DeepEqual(cfg.Providers, want) {
		t.Fatalf("Providers = %+v, want %+v", cfg.Providers, want)
	}
}

func TestLoadMaxRequestBodyBytesDefault(t *testing.T) {
	clearProviderEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.MaxRequestBodyBytes != 1<<20 {
		t.Fatalf("MaxRequestBodyBytes = %d, want %d (1 MiB)", cfg.MaxRequestBodyBytes, 1<<20)
	}
}

func TestLoadMaxRequestBodyBytesCustom(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want int64
	}{
		{name: "small positive", raw: "1024", want: 1024},
		{name: "with surrounding whitespace", raw: "  4096 \n", want: 4096},
		{name: "max int64", raw: "9223372036854775807", want: 9223372036854775807},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("MAX_REQUEST_BODY_BYTES", tc.raw)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.MaxRequestBodyBytes != tc.want {
				t.Fatalf("MaxRequestBodyBytes = %d, want %d", cfg.MaxRequestBodyBytes, tc.want)
			}
		})
	}
}

func TestLoadMaxRequestBodyBytesInvalid(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantSubstr string
	}{
		{name: "zero", raw: "0", wantSubstr: "must be greater than 0"},
		{name: "negative", raw: "-1", wantSubstr: "must be greater than 0"},
		{name: "negative padded", raw: " -1024 ", wantSubstr: "must be greater than 0"},
		{name: "non-numeric", raw: "abc", wantSubstr: "must be a positive integer"},
		{name: "unit suffix", raw: "1MiB", wantSubstr: "must be a positive integer"},
		{name: "decimal", raw: "1.5", wantSubstr: "must be a positive integer"},
		{name: "whitespace only", raw: "   ", wantSubstr: "must be a positive integer"},
		{name: "int64 overflow", raw: "9223372036854775808", wantSubstr: "must be a positive integer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("MAX_REQUEST_BODY_BYTES", tc.raw)
			t.Setenv("PROVIDERS_JSON", `[{"name":"tokenhub","baseURL":"https://a","apiKey":"k"}]`)

			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), "MAX_REQUEST_BODY_BYTES") || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Load() error = %q, want MAX_REQUEST_BODY_BYTES and %q", err.Error(), tc.wantSubstr)
			}
		})
	}
}

func TestLoadRateLimitDefaults(t *testing.T) {
	clearProviderEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RedisAddr != "redis:6379" {
		t.Fatalf("RedisAddr = %q, want redis:6379", cfg.RedisAddr)
	}
	if cfg.RedisPassword != "" {
		t.Fatalf("RedisPassword = %q, want empty", cfg.RedisPassword)
	}
	if cfg.RateLimitRPM != 60 {
		t.Fatalf("RateLimitRPM = %d, want 60", cfg.RateLimitRPM)
	}
	if cfg.RateLimitTimeout != 50*time.Millisecond {
		t.Fatalf("RateLimitTimeout = %v, want 50ms", cfg.RateLimitTimeout)
	}
}

func TestLoadRedisAndRateLimitCustom(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	t.Setenv("REDIS_PASSWORD", "test-redis-secret")
	t.Setenv("RATE_LIMIT_RPM", "120")
	t.Setenv("RATE_LIMIT_TIMEOUT", " 250ms ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RedisAddr != "127.0.0.1:6379" || cfg.RedisPassword != "test-redis-secret" {
		t.Fatalf("Redis config = (%q, %q), want custom addr/password", cfg.RedisAddr, cfg.RedisPassword)
	}
	if cfg.RateLimitRPM != 120 || cfg.RateLimitTimeout != 250*time.Millisecond {
		t.Fatalf("rate limit config = (%d, %v), want 120/250ms", cfg.RateLimitRPM, cfg.RateLimitTimeout)
	}
}

func TestLoadRateLimitInvalid(t *testing.T) {
	cases := []struct {
		name       string
		env        string
		raw        string
		wantSubstr string
	}{
		{name: "rpm zero", env: "RATE_LIMIT_RPM", raw: "0", wantSubstr: "RATE_LIMIT_RPM"},
		{name: "rpm negative", env: "RATE_LIMIT_RPM", raw: "-10", wantSubstr: "RATE_LIMIT_RPM"},
		{name: "rpm non-numeric", env: "RATE_LIMIT_RPM", raw: "abc", wantSubstr: "RATE_LIMIT_RPM"},
		{name: "rpm decimal", env: "RATE_LIMIT_RPM", raw: "1.5", wantSubstr: "RATE_LIMIT_RPM"},
		{name: "rpm overflow", env: "RATE_LIMIT_RPM", raw: "99999999999999999999999", wantSubstr: "RATE_LIMIT_RPM"},
		{name: "timeout zero", env: "RATE_LIMIT_TIMEOUT", raw: "0s", wantSubstr: "RATE_LIMIT_TIMEOUT"},
		{name: "timeout negative", env: "RATE_LIMIT_TIMEOUT", raw: "-50ms", wantSubstr: "RATE_LIMIT_TIMEOUT"},
		{name: "timeout no unit", env: "RATE_LIMIT_TIMEOUT", raw: "50", wantSubstr: "RATE_LIMIT_TIMEOUT"},
		{name: "timeout invalid unit", env: "RATE_LIMIT_TIMEOUT", raw: "50xb", wantSubstr: "RATE_LIMIT_TIMEOUT"},
		{name: "timeout whitespace", env: "RATE_LIMIT_TIMEOUT", raw: "   ", wantSubstr: "RATE_LIMIT_TIMEOUT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv(tc.env, tc.raw)

			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
		})
	}
}

func TestLoadDevelopmentAllowsDemoDefaults(t *testing.T) {
	for _, appEnv := range []string{"", "development", " DEVELOPMENT "} {
		t.Run("APP_ENV="+appEnv, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("APP_ENV", appEnv)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Environment != EnvironmentDevelopment {
				t.Fatalf("Environment = %q, want %q", cfg.Environment, EnvironmentDevelopment)
			}
			if !cfg.AllowDemoCredentials {
				t.Fatal("AllowDemoCredentials = false, want true in development")
			}
			if cfg.AdminToken != "change-me" {
				t.Fatalf("AdminToken = %q, want %q", cfg.AdminToken, "change-me")
			}
			if cfg.AdminCookieSecure {
				t.Fatal("AdminCookieSecure = true, want false by default in development")
			}
			if cfg.AdminSessionTTL != DefaultAdminSessionTTL {
				t.Fatalf("AdminSessionTTL = %v, want %v", cfg.AdminSessionTTL, DefaultAdminSessionTTL)
			}
		})
	}
}

func TestLoadInvalidAppEnv(t *testing.T) {
	for _, appEnv := range []string{"staging", "prod", "test", "developmentx"} {
		t.Run(appEnv, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("APP_ENV", appEnv)
			t.Setenv("ADMIN_TOKEN", "strong-production-token-9f2c7a1b")

			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), "APP_ENV") {
				t.Fatalf("Load() error = %q, want APP_ENV", err.Error())
			}
		})
	}
}

func TestLoadProductionAdminToken(t *testing.T) {
	const strongToken = "prod-admin-token-9f2c7a1b4e"
	cases := []struct {
		name       string
		token      string
		wantSubstr string
	}{
		{name: "missing", token: "", wantSubstr: "at least 16 characters"},
		{name: "default change-me", token: "change-me", wantSubstr: "at least 16 characters"},
		{name: "short", token: "short", wantSubstr: "at least 16 characters"},
		{name: "fifteen chars", token: "123456789012345", wantSubstr: "at least 16 characters"},
		{name: "padded short", token: "  short  ", wantSubstr: "at least 16 characters"},
		{name: "short password", token: "password123456", wantSubstr: "at least 16 characters"},
		{name: "weak change-me-please", token: "change-me-please", wantSubstr: "weak default"},
		{name: "weak uppercase", token: "CHANGE-ME-PLEASE", wantSubstr: "weak default"},
		{name: "weak numeric", token: "1234567890123456", wantSubstr: "weak default"},
		{name: "weak padded", token: "  1234567890123456  ", wantSubstr: "weak default"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("APP_ENV", EnvironmentProduction)
			t.Setenv("ADMIN_TOKEN", tc.token)

			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
			if trimmed := strings.TrimSpace(tc.token); trimmed != "" && strings.Contains(err.Error(), trimmed) {
				t.Fatalf("Load() error leaked ADMIN_TOKEN: %q", err.Error())
			}
		})
	}

	t.Run("strong token accepted", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("APP_ENV", "PRODUCTION")
		t.Setenv("ADMIN_TOKEN", strongToken)

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Environment != EnvironmentProduction {
			t.Fatalf("Environment = %q, want %q", cfg.Environment, EnvironmentProduction)
		}
		if cfg.AllowDemoCredentials {
			t.Fatal("AllowDemoCredentials = true, want false in production")
		}
		if cfg.AdminToken != strongToken {
			t.Fatalf("AdminToken = %q, want %q", cfg.AdminToken, strongToken)
		}
		if !cfg.AdminCookieSecure {
			t.Fatal("AdminCookieSecure = false, want true by default in production")
		}
		if cfg.AdminSessionTTL != DefaultAdminSessionTTL {
			t.Fatalf("AdminSessionTTL = %v, want %v", cfg.AdminSessionTTL, DefaultAdminSessionTTL)
		}
	})
}

func TestLoadAdminSessionTTL(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		clearProviderEnv(t)

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.AdminSessionTTL != DefaultAdminSessionTTL {
			t.Fatalf("AdminSessionTTL = %v, want %v", cfg.AdminSessionTTL, DefaultAdminSessionTTL)
		}
	})

	for _, tc := range []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "minutes", raw: "30m", want: 30 * time.Minute},
		{name: "seconds with whitespace", raw: " 45s ", want: 45 * time.Second},
		{name: "blank falls back to default", raw: "   ", want: DefaultAdminSessionTTL},
	} {
		t.Run("valid "+tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("ADMIN_SESSION_TTL", tc.raw)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.AdminSessionTTL != tc.want {
				t.Fatalf("AdminSessionTTL = %v, want %v", cfg.AdminSessionTTL, tc.want)
			}
		})
	}

	for _, raw := range []string{"0s", "-5m", "15", "abc", "25h"} {
		t.Run("invalid "+raw, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("ADMIN_SESSION_TTL", raw)

			cfg, err := Load()
			if err == nil {
				t.Fatalf("Load() = %+v, nil; want error", cfg)
			}
			if !strings.Contains(err.Error(), "ADMIN_SESSION_TTL") {
				t.Fatalf("Load() error = %q, want ADMIN_SESSION_TTL", err.Error())
			}
		})
	}
}

func TestLoadProviderTimeouts(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		clearProviderEnv(t)

		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.ProviderNonStreamTimeout != 60*time.Second {
			t.Fatalf("ProviderNonStreamTimeout = %v, want 60s", cfg.ProviderNonStreamTimeout)
		}
		if cfg.ProviderStreamIdleTimeout != 120*time.Second {
			t.Fatalf("ProviderStreamIdleTimeout = %v, want 120s", cfg.ProviderStreamIdleTimeout)
		}
	})

	for _, tc := range []struct {
		name string
		env  string
		raw  string
		want time.Duration
	}{
		{name: "non stream custom", env: "PROVIDER_NON_STREAM_TIMEOUT", raw: "45s", want: 45 * time.Second},
		{name: "non stream padded", env: "PROVIDER_NON_STREAM_TIMEOUT", raw: " 2m30s ", want: 150 * time.Second},
		{name: "non stream max", env: "PROVIDER_NON_STREAM_TIMEOUT", raw: "30m", want: 30 * time.Minute},
		{name: "non stream blank", env: "PROVIDER_NON_STREAM_TIMEOUT", raw: "   ", want: 60 * time.Second},
		{name: "stream custom", env: "PROVIDER_STREAM_IDLE_TIMEOUT", raw: "90s", want: 90 * time.Second},
		{name: "stream padded", env: "PROVIDER_STREAM_IDLE_TIMEOUT", raw: " 3m ", want: 3 * time.Minute},
		{name: "stream max", env: "PROVIDER_STREAM_IDLE_TIMEOUT", raw: "30m", want: 30 * time.Minute},
		{name: "stream blank", env: "PROVIDER_STREAM_IDLE_TIMEOUT", raw: "   ", want: 120 * time.Second},
	} {
		t.Run("valid "+tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv(tc.env, tc.raw)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			got := cfg.ProviderNonStreamTimeout
			if tc.env == "PROVIDER_STREAM_IDLE_TIMEOUT" {
				got = cfg.ProviderStreamIdleTimeout
			}
			if got != tc.want {
				t.Fatalf("%s = %v, want %v", tc.env, got, tc.want)
			}
		})
	}

	for _, env := range []string{"PROVIDER_NON_STREAM_TIMEOUT", "PROVIDER_STREAM_IDLE_TIMEOUT"} {
		for _, raw := range []string{"0s", "-1s", "60", "abc", "30m1s", "31m", "999h"} {
			t.Run("invalid "+env+"="+raw, func(t *testing.T) {
				clearProviderEnv(t)
				t.Setenv(env, raw)

				cfg, err := Load()
				if err == nil {
					t.Fatalf("Load() = %+v, nil; want error", cfg)
				}
				if !strings.Contains(err.Error(), env) {
					t.Fatalf("Load() error = %q, want %q", err.Error(), env)
				}
			})
		}
	}
}

func TestLoadAdminCookieSecure(t *testing.T) {
	const strongToken = "prod-admin-token-9f2c7a1b4e"
	cases := []struct {
		name       string
		appEnv     string
		raw        string
		want       bool
		wantErrors bool
	}{
		{name: "development default", appEnv: "", raw: "", want: false},
		{name: "production default", appEnv: EnvironmentProduction, raw: "", want: true},
		{name: "development explicit true", appEnv: EnvironmentDevelopment, raw: "true", want: true},
		{name: "development explicit 1", appEnv: EnvironmentDevelopment, raw: "1", want: true},
		{name: "production explicit false", appEnv: EnvironmentProduction, raw: "false", want: false},
		{name: "production explicit off", appEnv: EnvironmentProduction, raw: " OFF ", want: false},
		{name: "invalid boolean", appEnv: EnvironmentDevelopment, raw: "maybe", wantErrors: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnv(t)
			t.Setenv("APP_ENV", tc.appEnv)
			t.Setenv("ADMIN_TOKEN", strongToken)
			t.Setenv("ADMIN_COOKIE_SECURE", tc.raw)

			cfg, err := Load()
			if tc.wantErrors {
				if err == nil {
					t.Fatalf("Load() = %+v, nil; want error", cfg)
				}
				if !strings.Contains(err.Error(), "ADMIN_COOKIE_SECURE") {
					t.Fatalf("Load() error = %q, want ADMIN_COOKIE_SECURE", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.AdminCookieSecure != tc.want {
				t.Fatalf("AdminCookieSecure = %v, want %v", cfg.AdminCookieSecure, tc.want)
			}
		})
	}
}
