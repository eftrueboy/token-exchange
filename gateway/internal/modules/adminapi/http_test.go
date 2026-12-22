package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	contract "token-exchange/gateway/internal/contracts/adminapi"
)

var _ contract.Repository = (*contract.MockRepository)(nil)

func TestAdminAPIOverviewContract(t *testing.T) {
	repo := &contract.MockRepository{
		GetOverviewFunc: func(context.Context) (contract.Overview, error) {
			return contract.Overview{TotalRequests: 2, SuccessRequests: 1, UsageSourceDist: map[string]int64{"actual": 1}}, nil
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{}), "/admin/overview")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var body contract.Overview
	decode(t, response, &body)
	if body.TotalRequests != 2 || body.SuccessRequests != 1 || body.UsageSourceDist["actual"] != 1 {
		t.Fatalf("unexpected overview: %+v", body)
	}
	assertJSONKeys(t, response.Body.Bytes(), "total_requests", "success_requests", "error_requests",
		"success_rate", "avg_latency_ms", "p95_latency_ms", "prompt_tokens", "completion_tokens",
		"total_tokens", "reasoning_tokens", "usage_source_dist", "model_count", "provider_count")
}

func TestAdminAPIQueryParameterContract(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		configure func(*testing.T, *contract.MockRepository)
	}{
		{
			name: "requests valid limit", path: "/admin/requests?limit=5",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.ListRecentRequestsFunc = func(_ context.Context, limit int) ([]contract.RequestLogView, error) {
					if limit != 5 {
						t.Fatalf("limit = %d, want 5", limit)
					}
					return []contract.RequestLogView{{RequestID: "req-1"}}, nil
				}
			},
		},
		{
			name: "requests invalid limit falls back", path: "/admin/requests?limit=201",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.ListRecentRequestsFunc = func(_ context.Context, limit int) ([]contract.RequestLogView, error) {
					if limit != 20 {
						t.Fatalf("limit = %d, want 20", limit)
					}
					return nil, nil
				}
			},
		},
		{
			name: "usage valid limit", path: "/admin/usage/events?limit=200",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.ListUsageEventsFunc = func(_ context.Context, limit int) ([]contract.UsageEventView, error) {
					if limit != 200 {
						t.Fatalf("limit = %d, want 200", limit)
					}
					return nil, nil
				}
			},
		},
		{
			name: "usage invalid limit falls back", path: "/admin/usage/events?limit=0",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.ListUsageEventsFunc = func(_ context.Context, limit int) ([]contract.UsageEventView, error) {
					if limit != 20 {
						t.Fatalf("limit = %d, want 20", limit)
					}
					return nil, nil
				}
			},
		},
		{
			name: "timeseries valid hours", path: "/admin/timeseries?hours=168",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.GetTimeseriesFunc = func(_ context.Context, hours int) ([]contract.TimeseriesPoint, error) {
					if hours != 168 {
						t.Fatalf("hours = %d, want 168", hours)
					}
					return []contract.TimeseriesPoint{{Requests: 3}}, nil
				}
			},
		},
		{
			name: "timeseries invalid hours falls back", path: "/admin/timeseries?hours=0",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.GetTimeseriesFunc = func(_ context.Context, hours int) ([]contract.TimeseriesPoint, error) {
					if hours != 24 {
						t.Fatalf("hours = %d, want 24", hours)
					}
					return nil, nil
				}
			},
		},
		{
			name: "timeseries over limit falls back", path: "/admin/timeseries?hours=169",
			configure: func(t *testing.T, m *contract.MockRepository) {
				m.GetTimeseriesFunc = func(_ context.Context, hours int) ([]contract.TimeseriesPoint, error) {
					if hours != 24 {
						t.Fatalf("hours = %d, want 24", hours)
					}
					return nil, nil
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &contract.MockRepository{}
			tt.configure(t, repo)
			response := request(t, NewHandler(repo, ProviderConfig{}), tt.path)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestAdminAPIModelsContract(t *testing.T) {
	repo := &contract.MockRepository{
		ListModelsFunc: func(context.Context) ([]contract.ModelAliasView, []contract.ModelPriceView, error) {
			return []contract.ModelAliasView{{Alias: "chat-default"}}, []contract.ModelPriceView{{ModelAlias: "chat-default", Currency: "CNY"}}, nil
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{}), "/admin/models")
	var body struct {
		Aliases []contract.ModelAliasView `json:"aliases"`
		Prices  []contract.ModelPriceView `json:"prices"`
	}
	decode(t, response, &body)
	if len(body.Aliases) != 1 || len(body.Prices) != 1 || body.Prices[0].Currency != "CNY" {
		t.Fatalf("unexpected models response: %+v", body)
	}
	assertJSONKeys(t, response.Body.Bytes(), "aliases", "prices")
}

func TestAdminAPIProvidersContract(t *testing.T) {
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{
				{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true},
				{Name: "other", Models: []string{"other-model"}},
			}, nil
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{TokenHubBaseURL: "https://provider.invalid/v1", TokenHubKeySet: true}), "/admin/providers")
	var body struct {
		Data []contract.ProviderView `json:"data"`
	}
	decode(t, response, &body)
	if len(body.Data) != 2 {
		t.Fatalf("providers = %+v", body.Data)
	}
	if body.Data[0].BaseURL != "https://provider.invalid/v1" || !body.Data[0].KeyConfigured {
		t.Fatalf("tokenhub runtime config missing: %+v", body.Data[0])
	}
	if body.Data[1].BaseURL != "" || body.Data[1].KeyConfigured {
		t.Fatalf("non-tokenhub provider was enriched: %+v", body.Data[1])
	}
	assertJSONKeys(t, response.Body.Bytes(), "data")
}

func TestAdminAPIErrorContract(t *testing.T) {
	repo := &contract.MockRepository{
		GetOverviewFunc: func(context.Context) (contract.Overview, error) {
			return contract.Overview{}, errors.New("database unavailable")
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{}), "/admin/overview")
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", response.Code)
	}
	var body map[string]map[string]string
	decode(t, response, &body)
	want := map[string]string{"message": "database unavailable", "type": "gateway_error"}
	if !reflect.DeepEqual(body["error"], want) {
		t.Fatalf("error = %#v, want %#v", body["error"], want)
	}
}

func TestAdminAPINullListContractIsPreserved(t *testing.T) {
	repo := &contract.MockRepository{
		ListRecentRequestsFunc: func(context.Context, int) ([]contract.RequestLogView, error) {
			return nil, nil
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{}), "/admin/requests")
	var body map[string]json.RawMessage
	decode(t, response, &body)
	if string(body["data"]) != "null" {
		t.Fatalf("data = %s, want null", body["data"])
	}
}

func TestAdminAPIListRecordContracts(t *testing.T) {
	repo := &contract.MockRepository{
		ListRecentRequestsFunc: func(context.Context, int) ([]contract.RequestLogView, error) {
			return []contract.RequestLogView{{RequestID: "req-1", AttemptID: "attempt-1", TenantID: "tenant-1"}}, nil
		},
		ListUsageEventsFunc: func(context.Context, int) ([]contract.UsageEventView, error) {
			return []contract.UsageEventView{{EventID: "event-1", RequestID: "req-1", UsageDetails: json.RawMessage(`{"prompt_tokens":1}`)}}, nil
		},
	}
	handler := NewHandler(repo, ProviderConfig{})

	requests := request(t, handler, "/admin/requests")
	var requestBody struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	decode(t, requests, &requestBody)
	if len(requestBody.Data) != 1 {
		t.Fatalf("request data = %+v", requestBody.Data)
	}
	assertJSONKeys(t, mustMarshal(t, requestBody.Data[0]), "request_id", "attempt_id", "tenant_id", "user_id",
		"api_key_id", "model_alias", "provider", "upstream_model", "status", "http_status", "latency_ms",
		"error_code", "created_at")

	events := request(t, handler, "/admin/usage/events")
	var eventBody struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	decode(t, events, &eventBody)
	if len(eventBody.Data) != 1 {
		t.Fatalf("usage data = %+v", eventBody.Data)
	}
	assertJSONKeys(t, mustMarshal(t, eventBody.Data[0]), "event_id", "event_type", "tenant_id", "user_id",
		"api_key_id", "request_id", "attempt_id", "resource_id", "usage_details", "usage_source", "status", "created_at")
}

func assertJSONKeys(t *testing.T, raw []byte, keys ...string) {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	if len(object) != len(keys) {
		t.Fatalf("JSON keys = %v, want %v", object, keys)
	}
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			t.Fatalf("missing JSON key %q in %s", key, raw)
		}
	}
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func request(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder
}

func decode(t *testing.T, response *httptest.ResponseRecorder, target any) {
	t.Helper()
	if err := json.Unmarshal(response.Body.Bytes(), target); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, response.Body.String())
	}
}

func TestAdminAPIAllHandlerErrorContracts(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		configure func(*contract.MockRepository)
	}{
		{"overview", "/admin/overview", func(m *contract.MockRepository) {
			m.GetOverviewFunc = func(context.Context) (contract.Overview, error) {
				return contract.Overview{}, errors.New("database unavailable")
			}
		}},
		{"timeseries", "/admin/timeseries", func(m *contract.MockRepository) {
			m.GetTimeseriesFunc = func(context.Context, int) ([]contract.TimeseriesPoint, error) {
				return nil, errors.New("database unavailable")
			}
		}},
		{"requests", "/admin/requests", func(m *contract.MockRepository) {
			m.ListRecentRequestsFunc = func(context.Context, int) ([]contract.RequestLogView, error) {
				return nil, errors.New("database unavailable")
			}
		}},
		{"usage events", "/admin/usage/events", func(m *contract.MockRepository) {
			m.ListUsageEventsFunc = func(context.Context, int) ([]contract.UsageEventView, error) {
				return nil, errors.New("database unavailable")
			}
		}},
		{"models", "/admin/models", func(m *contract.MockRepository) {
			m.ListModelsFunc = func(context.Context) ([]contract.ModelAliasView, []contract.ModelPriceView, error) {
				return nil, nil, errors.New("database unavailable")
			}
		}},
		{"providers", "/admin/providers", func(m *contract.MockRepository) {
			m.ListProvidersFunc = func(context.Context) ([]contract.ProviderView, error) {
				return nil, errors.New("database unavailable")
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &contract.MockRepository{}
			tt.configure(repo)
			response := request(t, NewHandler(repo, ProviderConfig{}), tt.path)
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
			}
			var body struct {
				Error struct {
					Message string `json:"message"`
					Type    string `json:"type"`
				} `json:"error"`
			}
			decode(t, response, &body)
			if body.Error.Message != "database unavailable" || body.Error.Type != "gateway_error" {
				t.Fatalf("error = %+v", body.Error)
			}
			assertJSONKeys(t, response.Body.Bytes(), "error")
		})
	}
}

func TestAdminAPIQueryParameterBoundaries(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		want      int
		configure func(*contract.MockRepository, *int)
	}{
		{"requests limit lower bound", "/admin/requests?limit=1", 1, func(m *contract.MockRepository, got *int) {
			m.ListRecentRequestsFunc = func(_ context.Context, limit int) ([]contract.RequestLogView, error) {
				*got = limit
				return nil, nil
			}
		}},
		{"requests limit upper bound", "/admin/requests?limit=200", 200, func(m *contract.MockRepository, got *int) {
			m.ListRecentRequestsFunc = func(_ context.Context, limit int) ([]contract.RequestLogView, error) {
				*got = limit
				return nil, nil
			}
		}},
		{"requests negative limit falls back", "/admin/requests?limit=-1", 20, func(m *contract.MockRepository, got *int) {
			m.ListRecentRequestsFunc = func(_ context.Context, limit int) ([]contract.RequestLogView, error) {
				*got = limit
				return nil, nil
			}
		}},
		{"requests non-numeric limit falls back", "/admin/requests?limit=abc", 20, func(m *contract.MockRepository, got *int) {
			m.ListRecentRequestsFunc = func(_ context.Context, limit int) ([]contract.RequestLogView, error) {
				*got = limit
				return nil, nil
			}
		}},
		{"usage lower bound", "/admin/usage/events?limit=1", 1, func(m *contract.MockRepository, got *int) {
			m.ListUsageEventsFunc = func(_ context.Context, limit int) ([]contract.UsageEventView, error) {
				*got = limit
				return nil, nil
			}
		}},
		{"usage over limit falls back", "/admin/usage/events?limit=201", 20, func(m *contract.MockRepository, got *int) {
			m.ListUsageEventsFunc = func(_ context.Context, limit int) ([]contract.UsageEventView, error) {
				*got = limit
				return nil, nil
			}
		}},
		{"timeseries lower bound", "/admin/timeseries?hours=1", 1, func(m *contract.MockRepository, got *int) {
			m.GetTimeseriesFunc = func(_ context.Context, hours int) ([]contract.TimeseriesPoint, error) {
				*got = hours
				return nil, nil
			}
		}},
		{"timeseries upper bound", "/admin/timeseries?hours=168", 168, func(m *contract.MockRepository, got *int) {
			m.GetTimeseriesFunc = func(_ context.Context, hours int) ([]contract.TimeseriesPoint, error) {
				*got = hours
				return nil, nil
			}
		}},
		{"timeseries negative falls back", "/admin/timeseries?hours=-5", 24, func(m *contract.MockRepository, got *int) {
			m.GetTimeseriesFunc = func(_ context.Context, hours int) ([]contract.TimeseriesPoint, error) {
				*got = hours
				return nil, nil
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &contract.MockRepository{}
			got := -1
			tt.configure(repo, &got)
			response := request(t, NewHandler(repo, ProviderConfig{}), tt.path)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", response.Code, response.Body.String())
			}
			if got != tt.want {
				t.Fatalf("parameter = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestAdminAPINullListsArePreserved(t *testing.T) {
	repo := &contract.MockRepository{
		ListRecentRequestsFunc: func(context.Context, int) ([]contract.RequestLogView, error) {
			return nil, nil
		},
		ListUsageEventsFunc: func(context.Context, int) ([]contract.UsageEventView, error) {
			return nil, nil
		},
		GetTimeseriesFunc: func(context.Context, int) ([]contract.TimeseriesPoint, error) {
			return nil, nil
		},
		ListModelsFunc: func(context.Context) ([]contract.ModelAliasView, []contract.ModelPriceView, error) {
			return nil, nil, nil
		},
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return nil, nil
		},
	}
	handler := NewHandler(repo, ProviderConfig{})
	tests := []struct {
		path string
		keys []string
	}{
		{"/admin/requests", []string{"data"}},
		{"/admin/usage/events", []string{"data"}},
		{"/admin/timeseries", []string{"data"}},
		{"/admin/models", []string{"aliases", "prices"}},
		{"/admin/providers", []string{"data"}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			response := request(t, handler, tt.path)
			var body map[string]json.RawMessage
			decode(t, response, &body)
			for _, key := range tt.keys {
				if string(body[key]) != "null" {
					t.Fatalf("%s = %s, want null", key, body[key])
				}
			}
		})
	}
}

func TestAdminAPIProviderEnrichmentOnlyForTokenHub(t *testing.T) {
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{{Name: "other", Models: []string{"model"}}}, nil
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{
		TokenHubBaseURL: "https://provider.invalid/v1",
		TokenHubKeySet:  true,
	}), "/admin/providers")
	var body struct {
		Data []contract.ProviderView `json:"data"`
	}
	decode(t, response, &body)
	if len(body.Data) != 1 || body.Data[0].BaseURL != "" || body.Data[0].KeyConfigured {
		t.Fatalf("non-tokenhub provider was enriched: %+v", body.Data)
	}
}

func TestAdminAPIProvidersMultiProviderMapping(t *testing.T) {
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{
				{Name: "partner-a", Models: []string{"model-a"}, Enabled: true},
				{Name: "partner-b", Models: []string{"model-b"}},
				{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true},
			}, nil
		},
	}
	cfg := ProviderConfig{
		TokenHubBaseURL: "https://legacy.invalid/v1",
		TokenHubKeySet:  false,
		Providers: map[string]ProviderRuntime{
			"partner-a": {BaseURL: "https://partner-a.invalid/v1", KeyConfigured: true},
			"partner-b": {BaseURL: "https://partner-b.invalid/v1", KeyConfigured: false},
			"tokenhub":  {BaseURL: "https://tokenhub.invalid/v1", KeyConfigured: true},
			"unused":    {BaseURL: "https://unused.invalid/v1", KeyConfigured: true},
		},
	}
	response := request(t, NewHandler(repo, cfg), "/admin/providers")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var body struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	decode(t, response, &body)
	if len(body.Data) != 3 {
		t.Fatalf("providers = %+v", body.Data)
	}
	for _, raw := range body.Data {
		assertJSONKeys(t, mustMarshal(t, raw), "name", "base_url", "models", "enabled", "key_configured")
	}
	var decoded struct {
		Data []contract.ProviderView `json:"data"`
	}
	decode(t, response, &decoded)
	want := []contract.ProviderView{
		{Name: "partner-a", BaseURL: "https://partner-a.invalid/v1", Models: []string{"model-a"}, Enabled: true, KeyConfigured: true},
		{Name: "partner-b", BaseURL: "https://partner-b.invalid/v1", Models: []string{"model-b"}},
		{Name: "tokenhub", BaseURL: "https://tokenhub.invalid/v1", Models: []string{"hy4"}, Enabled: true, KeyConfigured: true},
	}
	if !reflect.DeepEqual(decoded.Data, want) {
		t.Fatalf("providers = %+v, want %+v", decoded.Data, want)
	}
}

func TestAdminAPIProvidersTokenHubFallback(t *testing.T) {
	tests := []struct {
		name      string
		providers map[string]ProviderRuntime
	}{
		{name: "nil provider map", providers: nil},
		{name: "map without tokenhub", providers: map[string]ProviderRuntime{
			"partner-a": {BaseURL: "https://partner-a.invalid/v1", KeyConfigured: true},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &contract.MockRepository{
				ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
					return []contract.ProviderView{
						{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true},
						{Name: "other", Models: []string{"other-model"}},
					}, nil
				},
			}
			cfg := ProviderConfig{
				TokenHubBaseURL: "https://legacy.invalid/v1",
				TokenHubKeySet:  true,
				Providers:       tt.providers,
			}
			response := request(t, NewHandler(repo, cfg), "/admin/providers")
			var body struct {
				Data []contract.ProviderView `json:"data"`
			}
			decode(t, response, &body)
			if len(body.Data) != 2 {
				t.Fatalf("providers = %+v", body.Data)
			}
			if body.Data[0].BaseURL != "https://legacy.invalid/v1" || !body.Data[0].KeyConfigured {
				t.Fatalf("tokenhub fallback missing: %+v", body.Data[0])
			}
			if body.Data[1].BaseURL != "" || body.Data[1].KeyConfigured {
				t.Fatalf("non-tokenhub provider was enriched: %+v", body.Data[1])
			}
		})
	}
}

func TestAdminAPIProvidersUnknownProviderStaysZero(t *testing.T) {
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{
				{Name: "unknown", BaseURL: "https://forged.invalid/v1", Models: []string{"m"}, Enabled: true, KeyConfigured: true},
				{Name: "partner-a", Models: []string{"model-a"}},
			}, nil
		},
	}
	cfg := ProviderConfig{
		TokenHubBaseURL: "https://legacy.invalid/v1",
		TokenHubKeySet:  true,
		Providers: map[string]ProviderRuntime{
			"partner-a": {BaseURL: "https://partner-a.invalid/v1", KeyConfigured: true},
		},
	}
	response := request(t, NewHandler(repo, cfg), "/admin/providers")
	var body struct {
		Data []contract.ProviderView `json:"data"`
	}
	decode(t, response, &body)
	if len(body.Data) != 2 {
		t.Fatalf("providers = %+v", body.Data)
	}
	if body.Data[0].BaseURL != "" || body.Data[0].KeyConfigured {
		t.Fatalf("unknown provider forged runtime values were not cleared: %+v", body.Data[0])
	}
	if !reflect.DeepEqual(body.Data[0].Models, []string{"m"}) || !body.Data[0].Enabled {
		t.Fatalf("unknown provider non-runtime fields were altered: %+v", body.Data[0])
	}
	if body.Data[1].BaseURL != "https://partner-a.invalid/v1" || !body.Data[1].KeyConfigured {
		t.Fatalf("mapped provider was not enriched: %+v", body.Data[1])
	}
}

func TestAdminAPIProvidersTokenHubEmptyMappingDoesNotFallback(t *testing.T) {
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true}}, nil
		},
	}
	cfg := ProviderConfig{
		TokenHubBaseURL: "https://legacy.invalid/v1",
		TokenHubKeySet:  true,
		Providers: map[string]ProviderRuntime{
			"tokenhub": {BaseURL: "", KeyConfigured: false},
		},
	}
	response := request(t, NewHandler(repo, cfg), "/admin/providers")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var body struct {
		Data []contract.ProviderView `json:"data"`
	}
	decode(t, response, &body)
	if len(body.Data) != 1 {
		t.Fatalf("providers = %+v", body.Data)
	}
	if body.Data[0].BaseURL != "" || body.Data[0].KeyConfigured {
		t.Fatalf("empty tokenhub mapping fell back to legacy config: %+v", body.Data[0])
	}
	if !reflect.DeepEqual(body.Data[0].Models, []string{"hy4"}) || !body.Data[0].Enabled {
		t.Fatalf("tokenhub non-runtime fields were altered: %+v", body.Data[0])
	}
}

func TestAdminAPIProvidersNeverLeakAPIKeys(t *testing.T) {
	const secret = "sk-secret-do-not-expose-12345"
	type upstreamProvider struct {
		Name    string
		BaseURL string
		APIKey  string
	}
	runtimeByProvider := make(map[string]ProviderRuntime)
	for _, p := range []upstreamProvider{
		{Name: "tokenhub", BaseURL: "https://tokenhub.invalid/v1", APIKey: secret},
		{Name: "partner-a", BaseURL: "https://partner-a.invalid/v1", APIKey: secret},
	} {
		runtimeByProvider[p.Name] = ProviderRuntime{
			BaseURL:       p.BaseURL,
			KeyConfigured: p.APIKey != "",
		}
	}
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{{Name: "tokenhub"}, {Name: "partner-a"}}, nil
		},
	}
	response := request(t, NewHandler(repo, ProviderConfig{Providers: runtimeByProvider}), "/admin/providers")
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("API key leaked in response: %s", response.Body.String())
	}
	var body struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	decode(t, response, &body)
	if len(body.Data) != 2 {
		t.Fatalf("providers = %+v", body.Data)
	}
	for _, raw := range body.Data {
		assertJSONKeys(t, mustMarshal(t, raw), "name", "base_url", "models", "enabled", "key_configured")
	}
	if runtimeType := reflect.TypeOf(ProviderRuntime{}); runtimeType.NumField() != 2 {
		t.Fatalf("ProviderRuntime fields = %d, want 2 (no API key field)", runtimeType.NumField())
	}
}

func TestAdminAPIPropagatesRequestContext(t *testing.T) {
	type contextKey struct{}
	repo := &contract.MockRepository{
		GetOverviewFunc: func(ctx context.Context) (contract.Overview, error) {
			if ctx.Value(contextKey{}) != "sentinel" {
				t.Fatal("request context was not propagated to repository")
			}
			return contract.Overview{}, nil
		},
	}
	req := httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKey{}, "sentinel"))
	recorder := httptest.NewRecorder()
	NewHandler(repo, ProviderConfig{}).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
}
