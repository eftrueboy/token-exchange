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
)

// ProviderConfig describes one OpenAI-compatible upstream provider registered
// at gateway startup.
type ProviderConfig struct {
	Name    string `json:"name"`
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type Config struct {
	Port             string
	DatabaseURL      string
	ProviderABaseURL string
	ProviderAAPIKey  string
	ProviderAModel   string
	DemoTenantID     string
	DemoUserID       string
	DemoAPIKeyID        string
	AdminToken          string
	MaxRequestBodyBytes int64
	Providers           []ProviderConfig
	RedisAddr           string
	RedisPassword       string
	RateLimitRPM        int
	RateLimitTimeout    time.Duration
}

// Load reads configuration from environment variables. PROVIDERS_JSON must be
// a non-empty JSON array of objects with non-empty name, baseURL and apiKey
// fields. When it is unset or blank, a single "tokenhub" provider is derived
// from PROVIDER_A_BASE_URL when configured. ProviderA fields are always kept
// for the existing Admin runtime enrichment.
func Load() (Config, error) {
	cfg := Config{
		Port:                getenv("GATEWAY_PORT", "8080"),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		ProviderABaseURL:    os.Getenv("PROVIDER_A_BASE_URL"),
		ProviderAAPIKey:     os.Getenv("PROVIDER_A_API_KEY"),
		ProviderAModel:      os.Getenv("PROVIDER_A_MODEL"),
		DemoTenantID:        getenv("DEMO_TENANT_ID", "tenant_demo"),
		DemoUserID:          getenv("DEMO_USER_ID", "user_demo"),
		DemoAPIKeyID:        getenv("DEMO_API_KEY_ID", "key_demo"),
		AdminToken:          getenv("ADMIN_TOKEN", "change-me"),
		MaxRequestBodyBytes: DefaultMaxRequestBodyBytes,
		RedisAddr:           getenv("REDIS_ADDR", DefaultRedisAddr),
		RedisPassword:       os.Getenv("REDIS_PASSWORD"),
		RateLimitRPM:        DefaultRateLimitRPM,
		RateLimitTimeout:    DefaultRateLimitTimeout,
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

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
