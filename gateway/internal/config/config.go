package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultMaxRequestBodyBytes is the default upper bound for a Chat completions
	// request body (1 MiB).
	DefaultMaxRequestBodyBytes int64 = 1 << 20
	// DefaultRedisAddr matches the Compose service name and exposed port.
	DefaultRedisAddr = "redis:6379"
	// DefaultRateLimitRPM is the default sliding-window limit per APIKeyID.
	DefaultRateLimitRPM = 60
	// DefaultRateLimitTimeout bounds each Redis rate-limit check.
	DefaultRateLimitTimeout = 50 * time.Millisecond
	// EnvironmentDevelopment enables local demo defaults.
	EnvironmentDevelopment = "development"
	// EnvironmentProduction enforces strong credentials and disables demo keys.
	EnvironmentProduction = "production"
	// DefaultAdminSessionTTL bounds the lifetime of an admin session cookie.
	DefaultAdminSessionTTL = 15 * time.Minute
	// DefaultProviderNonStreamTimeout bounds a complete non-streaming upstream call.
	DefaultProviderNonStreamTimeout = 60 * time.Second
	// DefaultProviderStreamIdleTimeout bounds idle time between streaming reads.
	DefaultProviderStreamIdleTimeout = 120 * time.Second
	// maxProviderTimeout is the upper bound for both provider timeout settings.
	maxProviderTimeout = 30 * time.Minute
	// DemoAPIKeyHash is the SHA-256 hex hash of the demo key seeded by
	// migrations/002_api_keys.sql. It is blocked when demo credentials are off.
	DemoAPIKeyHash = "021a8aa1ce2f5a0ab7b5d5c8583521f99f3121e4149dc31e71dbb38ef6a2944e"
)

var weakAdminTokens = map[string]struct{}{
	"change-me":        {},
	"changeme":         {},
	"change-me-please": {},
	"admin":            {},
	"admin123":         {},
	"admin1234567890":  {},
	"password":         {},
	"password123456":   {},
	"secret":           {},
	"token":            {},
	"test-admin-token": {},
	"123456":           {},
	"1234567890123456": {},
}

// ProviderConfig describes one OpenAI-compatible upstream provider registered
// at gateway startup.
type ProviderConfig struct {
	Name    string `json:"name"`
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type Config struct {
	Port                      string
	DatabaseURL               string
	ProviderABaseURL          string
	ProviderAAPIKey           string
	ProviderAModel            string
	DemoTenantID              string
	DemoUserID                string
	DemoAPIKeyID              string
	AdminToken                string
	Environment               string
	AllowDemoCredentials      bool
	AdminSessionTTL           time.Duration
	AdminCookieSecure         bool
	ProviderNonStreamTimeout  time.Duration
	ProviderStreamIdleTimeout time.Duration
	MaxRequestBodyBytes       int64
	Providers                 []ProviderConfig
	RedisAddr                 string
	RedisPassword             string
	RateLimitRPM              int
	RateLimitTimeout          time.Duration
}

// Load reads configuration from environment variables. PROVIDERS_JSON must be
// a non-empty JSON array of objects with non-empty name, baseURL and apiKey
// fields. When it is unset or blank, a single "tokenhub" provider is derived
// from PROVIDER_A_BASE_URL when configured. ProviderA fields are always kept
// for the existing Admin runtime enrichment.
func Load() (Config, error) {
	env := strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV")))
	if env == "" {
		env = EnvironmentDevelopment
	}
	if env != EnvironmentDevelopment && env != EnvironmentProduction {
		return Config{}, fmt.Errorf("invalid APP_ENV %q: must be development or production", env)
	}

	adminToken := getenv("ADMIN_TOKEN", "change-me")
	if env == EnvironmentProduction {
		if err := validateProductionAdminToken(adminToken); err != nil {
			return Config{}, err
		}
	}

	sessionTTL, err := parseAdminSessionTTL(os.Getenv("ADMIN_SESSION_TTL"))
	if err != nil {
		return Config{}, err
	}
	cookieSecure, err := parseBool("ADMIN_COOKIE_SECURE", os.Getenv("ADMIN_COOKIE_SECURE"), env == EnvironmentProduction)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		Port:                      getenv("GATEWAY_PORT", "8080"),
		DatabaseURL:               os.Getenv("DATABASE_URL"),
		ProviderABaseURL:          os.Getenv("PROVIDER_A_BASE_URL"),
		ProviderAAPIKey:           os.Getenv("PROVIDER_A_API_KEY"),
		ProviderAModel:            os.Getenv("PROVIDER_A_MODEL"),
		DemoTenantID:              getenv("DEMO_TENANT_ID", "tenant_demo"),
		DemoUserID:                getenv("DEMO_USER_ID", "user_demo"),
		DemoAPIKeyID:              getenv("DEMO_API_KEY_ID", "key_demo"),
		AdminToken:                adminToken,
		Environment:               env,
		AllowDemoCredentials:      env != EnvironmentProduction,
		AdminSessionTTL:           sessionTTL,
		AdminCookieSecure:         cookieSecure,
		ProviderNonStreamTimeout:  DefaultProviderNonStreamTimeout,
		ProviderStreamIdleTimeout: DefaultProviderStreamIdleTimeout,
		MaxRequestBodyBytes:       DefaultMaxRequestBodyBytes,
		RedisAddr:                 getenv("REDIS_ADDR", DefaultRedisAddr),
		RedisPassword:             os.Getenv("REDIS_PASSWORD"),
		RateLimitRPM:              DefaultRateLimitRPM,
		RateLimitTimeout:          DefaultRateLimitTimeout,
	}

	maxBody, err := parseMaxRequestBodyBytes(os.Getenv("MAX_REQUEST_BODY_BYTES"))
	if err != nil {
		return Config{}, err
	}
	cfg.MaxRequestBodyBytes = maxBody

	rpm, err := parseRateLimitRPM(os.Getenv("RATE_LIMIT_RPM"))
	if err != nil {
		return Config{}, err
	}
	cfg.RateLimitRPM = rpm

	timeout, err := parseRateLimitTimeout(os.Getenv("RATE_LIMIT_TIMEOUT"))
	if err != nil {
		return Config{}, err
	}
	cfg.RateLimitTimeout = timeout

	nonStreamRaw := os.Getenv("PROVIDER_NON_STREAM_TIMEOUT")
	nonStreamTimeout, err := parseProviderTimeout("PROVIDER_NON_STREAM_TIMEOUT", nonStreamRaw, DefaultProviderNonStreamTimeout)
	if err != nil {
		return Config{}, err
	}
	cfg.ProviderNonStreamTimeout = nonStreamTimeout

	streamIdleRaw := os.Getenv("PROVIDER_STREAM_IDLE_TIMEOUT")
	streamIdleTimeout, err := parseProviderTimeout("PROVIDER_STREAM_IDLE_TIMEOUT", streamIdleRaw, DefaultProviderStreamIdleTimeout)
	if err != nil {
		return Config{}, err
	}
	cfg.ProviderStreamIdleTimeout = streamIdleTimeout

	providersJSON := os.Getenv("PROVIDERS_JSON")
	if strings.TrimSpace(providersJSON) == "" {
		if strings.TrimSpace(cfg.ProviderABaseURL) != "" {
			cfg.Providers = []ProviderConfig{{
				Name:    "tokenhub",
				BaseURL: strings.TrimSpace(cfg.ProviderABaseURL),
				APIKey:  strings.TrimSpace(cfg.ProviderAAPIKey),
			}}
		}
		return cfg, nil
	}

	providers, err := parseProvidersJSON(providersJSON)
	if err != nil {
		return Config{}, err
	}
	cfg.Providers = providers
	return cfg, nil
}

func parseProvidersJSON(raw string) ([]ProviderConfig, error) {
	trimmed := strings.TrimSpace(raw)
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return nil, fmt.Errorf("invalid PROVIDERS_JSON: %w", err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("invalid PROVIDERS_JSON: expected a non-empty JSON array of providers")
	}

	providers := make([]ProviderConfig, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		if entry == nil {
			return nil, fmt.Errorf("invalid PROVIDERS_JSON[%d]: expected an object", i)
		}
		name, err := requiredProviderField(entry, i, "name", "")
		if err != nil {
			return nil, err
		}
		baseURL, err := requiredProviderField(entry, i, "baseURL", "base_url")
		if err != nil {
			return nil, err
		}
		apiKey, err := requiredProviderField(entry, i, "apiKey", "api_key")
		if err != nil {
			return nil, err
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("invalid PROVIDERS_JSON[%d]: duplicate provider name %q", i, name)
		}
		seen[name] = struct{}{}
		providers = append(providers, ProviderConfig{
			Name:    name,
			BaseURL: baseURL,
			APIKey:  apiKey,
		})
	}
	return providers, nil
}

func requiredProviderField(entry map[string]json.RawMessage, index int, key, alias string) (string, error) {
	raw, ok := entry[key]
	if !ok && alias != "" {
		raw, ok = entry[alias]
	}
	if !ok {
		return "", fmt.Errorf("invalid PROVIDERS_JSON[%d]: missing required field %q", index, key)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("invalid PROVIDERS_JSON[%d]: field %q must be a string", index, key)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("invalid PROVIDERS_JSON[%d]: field %q must not be empty", index, key)
	}
	return value, nil
}

func parseMaxRequestBodyBytes(raw string) (int64, error) {
	if raw == "" {
		return DefaultMaxRequestBodyBytes, nil
	}
	trimmed := strings.TrimSpace(raw)
	value, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid MAX_REQUEST_BODY_BYTES %q: must be a positive integer", raw)
	}
	if value <= 0 {
		return 0, fmt.Errorf("invalid MAX_REQUEST_BODY_BYTES %q: must be greater than 0", raw)
	}
	return value, nil
}

func parseRateLimitRPM(raw string) (int, error) {
	if raw == "" {
		return DefaultRateLimitRPM, nil
	}
	trimmed := strings.TrimSpace(raw)
	value, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid RATE_LIMIT_RPM %q: must be a positive integer", raw)
	}
	if value <= 0 {
		return 0, fmt.Errorf("invalid RATE_LIMIT_RPM %q: must be greater than 0", raw)
	}
	return value, nil
}

func parseRateLimitTimeout(raw string) (time.Duration, error) {
	if raw == "" {
		return DefaultRateLimitTimeout, nil
	}
	trimmed := strings.TrimSpace(raw)
	value, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid RATE_LIMIT_TIMEOUT %q: must be a positive duration such as 50ms", raw)
	}
	if value <= 0 {
		return 0, fmt.Errorf("invalid RATE_LIMIT_TIMEOUT %q: must be greater than 0", raw)
	}
	return value, nil
}

func parseProviderTimeout(name, raw string, def time.Duration) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return def, nil
	}
	value, err := time.ParseDuration(trimmed)
	if err != nil || value <= 0 || value > maxProviderTimeout {
		return 0, fmt.Errorf("invalid %s %q: must be a positive duration up to 30m such as %s", name, raw, def)
	}
	return value, nil
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// validateProductionAdminToken rejects empty, short and known weak defaults
// without ever echoing the token value in an error message.
func validateProductionAdminToken(token string) error {
	trimmed := strings.TrimSpace(token)
	if len(trimmed) < 16 {
		return fmt.Errorf("invalid ADMIN_TOKEN in production: must be explicitly set and at least 16 characters")
	}
	if _, weak := weakAdminTokens[strings.ToLower(trimmed)]; weak {
		return fmt.Errorf("invalid ADMIN_TOKEN in production: weak default values are rejected")
	}
	return nil
}

func parseAdminSessionTTL(raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultAdminSessionTTL, nil
	}
	value, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || value <= 0 || value > 24*time.Hour {
		return 0, fmt.Errorf("invalid ADMIN_SESSION_TTL %q: must be a positive duration up to 24h such as 15m", raw)
	}
	return value, nil
}

func parseBool(name, raw string, def bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return def, nil
	case "1", "t", "true", "yes", "on":
		return true, nil
	case "0", "f", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid %s %q: must be a boolean", name, raw)
	}
}
