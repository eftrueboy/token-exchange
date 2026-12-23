package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"token-exchange/gateway/internal/config"
	contract "token-exchange/gateway/internal/contracts/adminapi"
	contractauth "token-exchange/gateway/internal/contracts/auth"
	contractinference "token-exchange/gateway/internal/contracts/inference"
)

func TestAdminAuthenticationAndModuleAssembly(t *testing.T) {
	called := false
	repo := &contract.MockRepository{
		GetOverviewFunc: func(context.Context) (contract.Overview, error) {
			called = true
			return contract.Overview{TotalRequests: 7}, nil
		},
	}
	handler := New(Deps{
		Cfg:             config.Config{AdminToken: "test-admin-token"},
		AdminRepository: repo,
	})

	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/admin/overview", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d", unauthorized.Code)
	}
	if called {
		t.Fatal("repository was called before authentication")
	}

	sessionCookie := loginAdmin(t, handler, "test-admin-token")
	request := httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
	request.AddCookie(sessionCookie)
	authorized := httptest.NewRecorder()
	handler.ServeHTTP(authorized, request)
	if authorized.Code != http.StatusOK {
		t.Fatalf("authorized status = %d, body=%s", authorized.Code, authorized.Body.String())
	}
	if !called || !strings.Contains(authorized.Body.String(), `"total_requests":7`) {
		t.Fatalf("assembled admin module was not called: %s", authorized.Body.String())
	}
}

func clearProviderEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PROVIDERS_JSON",
		"PROVIDER_A_BASE_URL",
		"PROVIDER_A_API_KEY",
		"PROVIDER_A_MODEL",
		"ADMIN_TOKEN",
		"MAX_REQUEST_BODY_BYTES",
	} {
		t.Setenv(key, "")
	}
}

func TestAdminProvidersFromProvidersJSON(t *testing.T) {
	clearProviderEnv(t)
	const (
		adminToken     = "test-admin-token"
		tokenhubSecret = "secret-tokenhub-key"
		partnerASecret = "secret-partner-a-key"
		partnerBSecret = "secret-partner-b-key"
		legacySecret   = "secret-legacy-key"
	)
	t.Setenv("ADMIN_TOKEN", adminToken)
	t.Setenv("PROVIDERS_JSON", `[`+
		`{"name":"tokenhub","baseURL":"https://tokenhub.example/v1","apiKey":"`+tokenhubSecret+`"},`+
		`{"name":"partner-a","baseURL":"https://partner-a.example/v1","apiKey":"`+partnerASecret+`"},`+
		`{"name":"partner-b","baseURL":"https://partner-b.example/v1","apiKey":"`+partnerBSecret+`"}`+
		`]`)
	t.Setenv("PROVIDER_A_BASE_URL", "https://legacy.example/v1")
	t.Setenv("PROVIDER_A_API_KEY", legacySecret)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{
				{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true, BaseURL: "https://forged.invalid/v1", KeyConfigured: false},
				{Name: "partner-a", Models: []string{"model-a"}, Enabled: true},
				{Name: "unknown", Models: []string{"model-x"}, Enabled: true, BaseURL: "https://forged.invalid/v1", KeyConfigured: true},
			}, nil
		},
	}
	handler := New(Deps{Cfg: cfg, AdminRepository: repo})

	body := adminProvidersRequestRaw(t, handler, adminToken)
	for _, secret := range []string{tokenhubSecret, partnerASecret, partnerBSecret, legacySecret} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET /admin/providers leaked API key %q: %s", secret, body)
		}
	}
	want := []contract.ProviderView{
		{Name: "tokenhub", BaseURL: "https://tokenhub.example/v1", Models: []string{"hy4"}, Enabled: true, KeyConfigured: true},
		{Name: "partner-a", BaseURL: "https://partner-a.example/v1", Models: []string{"model-a"}, Enabled: true, KeyConfigured: true},
		{Name: "unknown", Models: []string{"model-x"}, Enabled: true},
	}
	assertProviderViews(t, body, want)
}

func TestAdminProvidersJSONDoesNotFallBackToLegacyTokenHub(t *testing.T) {
	clearProviderEnv(t)
	const (
		adminToken     = "test-admin-token"
		partnerASecret = "secret-partner-a-key"
		legacySecret   = "secret-legacy-key"
		legacyBaseURL  = "https://legacy.example/v1"
	)
	t.Setenv("ADMIN_TOKEN", adminToken)
	t.Setenv("PROVIDERS_JSON", `[{"name":"partner-a","baseURL":"https://partner-a.example/v1","apiKey":"`+partnerASecret+`"}]`)
	t.Setenv("PROVIDER_A_BASE_URL", legacyBaseURL)
	t.Setenv("PROVIDER_A_API_KEY", legacySecret)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{
				{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true},
				{Name: "partner-a", Models: []string{"model-a"}, Enabled: true},
			}, nil
		},
	}
	handler := New(Deps{Cfg: cfg, AdminRepository: repo})

	body := adminProvidersRequestRaw(t, handler, adminToken)
	for _, secret := range []string{partnerASecret, legacySecret} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET /admin/providers leaked API key %q: %s", secret, body)
		}
	}
	if strings.Contains(body, legacyBaseURL) {
		t.Fatalf("GET /admin/providers leaked legacy tokenhub base URL: %s", body)
	}
	want := []contract.ProviderView{
		{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true},
		{Name: "partner-a", BaseURL: "https://partner-a.example/v1", Models: []string{"model-a"}, Enabled: true, KeyConfigured: true},
	}
	assertProviderViews(t, body, want)
}

func TestAdminProvidersLegacyTokenHubFallback(t *testing.T) {
	const legacySecret = "secret-legacy-key"
	const legacyBaseURL = "https://legacy.example/v1"
	repo := &contract.MockRepository{
		ListProvidersFunc: func(context.Context) ([]contract.ProviderView, error) {
			return []contract.ProviderView{
				{Name: "tokenhub", Models: []string{"hy4"}, Enabled: true},
				{Name: "partner-a", Models: []string{"model-a"}, Enabled: true},
			}, nil
		},
	}

	t.Run("env config fallback", func(t *testing.T) {
		clearProviderEnv(t)
		t.Setenv("ADMIN_TOKEN", "test-admin-token")
		t.Setenv("PROVIDER_A_BASE_URL", legacyBaseURL)
		t.Setenv("PROVIDER_A_API_KEY", legacySecret)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load() error = %v", err)
		}
		handler := New(Deps{Cfg: cfg, AdminRepository: repo})
		body := adminProvidersRequestRaw(t, handler, "test-admin-token")
		if strings.Contains(body, legacySecret) {
			t.Fatalf("GET /admin/providers leaked API key: %s", body)
		}
		want := []contract.ProviderView{
			{Name: "tokenhub", BaseURL: legacyBaseURL, Models: []string{"hy4"}, Enabled: true, KeyConfigured: true},
			{Name: "partner-a", Models: []string{"model-a"}, Enabled: true},
		}
		assertProviderViews(t, body, want)
	})

	t.Run("legacy TokenHub fields without Providers map", func(t *testing.T) {
		handler := New(Deps{
			Cfg: config.Config{
				AdminToken:       "test-admin-token",
				ProviderABaseURL: legacyBaseURL,
				ProviderAAPIKey:  legacySecret,
			},
			AdminRepository: repo,
		})
		body := adminProvidersRequestRaw(t, handler, "test-admin-token")
		if strings.Contains(body, legacySecret) {
			t.Fatalf("GET /admin/providers leaked API key: %s", body)
		}
		want := []contract.ProviderView{
			{Name: "tokenhub", BaseURL: legacyBaseURL, Models: []string{"hy4"}, Enabled: true, KeyConfigured: true},
			{Name: "partner-a", Models: []string{"model-a"}, Enabled: true},
		}
		assertProviderViews(t, body, want)
	})
}

func loginAdmin(t *testing.T, handler http.Handler, adminToken string) *http.Cookie {
	t.Helper()
	body, err := json.Marshal(map[string]string{"token": adminToken})
	if err != nil {
		t.Fatalf("marshal login body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /admin/login status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	cookies := recorder.Result().Cookies()
	for _, cookie := range cookies {
		if cookie.Name == adminSessionCookieName {
			return cookie
		}
	}
	t.Fatalf("POST /admin/login did not set %s cookie", adminSessionCookieName)
	return nil
}

func adminProvidersRequestRaw(t *testing.T, handler http.Handler, adminToken string) string {
	t.Helper()
	sessionCookie := loginAdmin(t, handler, adminToken)
	req := httptest.NewRequest(http.MethodGet, "/admin/providers", nil)
	req.AddCookie(sessionCookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /admin/providers status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func assertProviderViews(t *testing.T, body string, want []contract.ProviderView) {
	t.Helper()
	var payload struct {
		Data []contract.ProviderView `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("invalid providers JSON: %v, body=%s", err, body)
	}
	if !reflect.DeepEqual(payload.Data, want) {
		t.Fatalf("providers = %+v, want %+v", payload.Data, want)
	}
}

func assertErrorResponse(t *testing.T, recorder *httptest.ResponseRecorder,
	status int, message, errType string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d, body=%s", recorder.Code, status, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid error JSON: %v", err)
	}
	if payload.Error.Message != message || payload.Error.Type != errType {
		t.Fatalf("error = %#v, want message=%q type=%q", payload.Error, message, errType)
	}
}

func TestAPIKeyAuthMiddlewareRejectsMissingOrInvalidHeader(t *testing.T) {
	cases := []struct {
		name   string
		header string
	}{
		{"missing header", ""},
		{"non-bearer scheme", "Basic dXNlcjpwYXNz"},
		{"bearer without space", "Bearer"},
		{"lowercase scheme", "bearer raw-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			authSvc := &contractauth.MockService{
				AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
					t.Fatal("Authenticate must not be called for invalid Authorization header")
					return contractauth.KeyInfo{}, nil
				},
			}
			handler := apiKeyAuthMiddleware(authSvc)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Fatal("next handler must not be called")
			}))
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)

			assertErrorResponse(t, recorder, http.StatusUnauthorized,
				"missing or invalid Authorization header", "invalid_request_error")
		})
	}
}

func TestAPIKeyAuthMiddlewareInvalidCredentials(t *testing.T) {
	cases := []struct {
		name string
		svc  contractauth.Service
	}{
		{"sentinel", &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{}, contractauth.ErrInvalidCredentials
			},
		}},
		{"wrapped sentinel", &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{}, fmt.Errorf("lookup: %w", contractauth.ErrInvalidCredentials)
			},
		}},
		{"unexpected error", &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{}, errors.New("db unavailable")
			},
		}},
		{"unconfigured mock", &contractauth.MockService{}},
		{"nil service", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var svc contractauth.Service = tc.svc
			if mock, ok := tc.svc.(*contractauth.MockService); ok && mock.AuthenticateFunc != nil {
				orig := mock.AuthenticateFunc
				mock.AuthenticateFunc = func(ctx context.Context, token string) (contractauth.KeyInfo, error) {
					calls++
					if token != "raw-token" {
						t.Fatalf("Authenticate token = %q, want raw-token", token)
					}
					return orig(ctx, token)
				}
			}
			handler := apiKeyAuthMiddleware(svc)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Fatal("next handler must not be called")
			}))
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("Authorization", "Bearer raw-token")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)

			assertErrorResponse(t, recorder, http.StatusUnauthorized,
				"invalid API key", "invalid_request_error")
			wantCalls := 0
			if mock, ok := tc.svc.(*contractauth.MockService); ok && mock.AuthenticateFunc != nil {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("Authenticate called %d times, want %d", calls, wantCalls)
			}
		})
	}
}

func TestAPIKeyAuthMiddlewareSuccessContext(t *testing.T) {
	want := contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}
	calls := 0
	authSvc := &contractauth.MockService{
		AuthenticateFunc: func(_ context.Context, token string) (contractauth.KeyInfo, error) {
			calls++
			if token != "raw-token" {
				t.Fatalf("Authenticate token = %q, want raw-token", token)
			}
			return want, nil
		},
	}
	nextCalls := 0
	handler := apiKeyAuthMiddleware(authSvc)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalls++
		got, ok := r.Context().Value(KeyInfoKey).(contractauth.KeyInfo)
		if !ok {
			t.Fatal("context does not hold contractauth.KeyInfo")
		}
		if got != want {
			t.Fatalf("context KeyInfo = %#v, want %#v", got, want)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer raw-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK || calls != 1 || nextCalls != 1 {
		t.Fatalf("status=%d authCalls=%d nextCalls=%d, want 200/1/1",
			recorder.Code, calls, nextCalls)
	}
}

func TestChatAssemblyAuthContextAndInferenceService(t *testing.T) {
	wantKey := contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}
	authCalls, inferenceCalls := 0, 0
	authSvc := &contractauth.MockService{
		AuthenticateFunc: func(_ context.Context, token string) (contractauth.KeyInfo, error) {
			authCalls++
			if token != "raw-token" {
				t.Fatalf("Authenticate token = %q, want raw-token", token)
			}
			return wantKey, nil
		},
	}
	inferenceSvc := &contractinference.MockService{
		CompleteFunc: func(_ context.Context, req contractinference.Request) (contractinference.Response, error) {
			inferenceCalls++
			if req.APIKeyID != wantKey.APIKeyID || req.TenantID != wantKey.TenantID ||
				req.UserID != wantKey.UserID || req.ModelAlias != "chat-default" {
				t.Fatalf("inference request = %#v, want authenticated identity and model", req)
			}
			return contractinference.Response{
				HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-1"}`),
			}, nil
		},
	}
	handler := New(Deps{
		AdminRepository:  &contract.MockRepository{},
		AuthService:      authSvc,
		InferenceService: inferenceSvc,
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"chat-default","messages":[]}`))
	req.Header.Set("Authorization", "Bearer raw-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK || authCalls != 1 || inferenceCalls != 1 ||
		recorder.Body.String() != `{"id":"chatcmpl-1"}` {
		t.Fatalf("status=%d authCalls=%d inferenceCalls=%d body=%s, want 200/1/1/chatcmpl-1",
			recorder.Code, authCalls, inferenceCalls, recorder.Body.String())
	}
}

func TestChatUnknownAliasErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"no rows", errors.New("no rows")},
		{"database failure", errors.New("db unavailable")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			inferenceSvc := &contractinference.MockService{
				CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
					calls++
					return contractinference.Response{}, &contractinference.Error{
						Code: contractinference.CodeUnknownAlias, Cause: tc.err,
					}
				},
			}
			handler := New(Deps{
				AdminRepository: &contract.MockRepository{},
				AuthService: &contractauth.MockService{
					AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
						return contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}, nil
					},
				},
				InferenceService: inferenceSvc,
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"chat-default","messages":[]}`))
			req.Header.Set("Authorization", "Bearer raw-token")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)

			assertErrorResponse(t, recorder, http.StatusNotFound,
				"unknown model alias: chat-default", "gateway_error")
			if calls != 1 {
				t.Fatalf("Complete called %d times, want 1", calls)
			}
		})
	}
}

func TestChatRequiresKeyInfoContextAndInferenceService(t *testing.T) {
	t.Run("missing key info", func(t *testing.T) {
		handler := chatCompletions(Deps{
			InferenceService: &contractinference.MockService{
				CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
					t.Fatal("Complete must not be called without key info")
					return contractinference.Response{}, nil
				},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"chat-default","messages":[]}`))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)

		assertErrorResponse(t, recorder, http.StatusUnauthorized, "unauthorized", "gateway_error")
	})

	t.Run("nil inference service", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		chatCompletions(Deps{}).ServeHTTP(recorder, newNonStreamRequest(`{"model":"chat-default","messages":[]}`))

		assertErrorResponse(t, recorder, http.StatusInternalServerError,
			"alias lookup is not configured", "gateway_error")
	})
}

func TestBodyLimitOnlyAppliesToChat(t *testing.T) {
	clearProviderEnv(t)
	t.Setenv("MAX_REQUEST_BODY_BYTES", "64")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	cfg.AdminToken = "test-admin-token"

	chatCalls := 0
	handler := New(Deps{
		Cfg: cfg,
		AdminRepository: &contract.MockRepository{
			GetOverviewFunc: func(context.Context) (contract.Overview, error) {
				return contract.Overview{}, nil
			},
		},
		AuthService: &contractauth.MockService{
			AuthenticateFunc: func(context.Context, string) (contractauth.KeyInfo, error) {
				return contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}, nil
			},
		},
		InferenceService: &contractinference.MockService{
			CompleteFunc: func(context.Context, contractinference.Request) (contractinference.Response, error) {
				chatCalls++
				return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-1"}`)}, nil
			},
		},
	})

	oversized := strings.Repeat("x", 128)
	chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(oversized))
	chatReq.Header.Set("Authorization", "Bearer raw-token")
	chatRecorder := httptest.NewRecorder()
	handler.ServeHTTP(chatRecorder, chatReq)
	assertErrorResponse(t, chatRecorder, http.StatusRequestEntityTooLarge,
		"request body too large", "gateway_error")
	if chatCalls != 0 {
		t.Fatalf("inference called %d times on oversized chat body, want 0", chatCalls)
	}

	boundary := paddedChatBody(t, int(cfg.MaxRequestBodyBytes), false)
	boundaryReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(boundary))
	boundaryReq.Header.Set("Authorization", "Bearer raw-token")
	boundaryRecorder := httptest.NewRecorder()
	handler.ServeHTTP(boundaryRecorder, boundaryReq)
	if boundaryRecorder.Code != http.StatusOK || chatCalls != 1 {
		t.Fatalf("boundary chat status=%d calls=%d, want 200/1", boundaryRecorder.Code, chatCalls)
	}

	adminCookie := loginAdmin(t, handler, cfg.AdminToken)
	otherRoutes := []struct {
		name   string
		method string
		path   string
	}{
		{name: "healthz", method: http.MethodGet, path: "/healthz"},
		{name: "metrics", method: http.MethodGet, path: "/metrics"},
		{name: "admin", method: http.MethodGet, path: "/admin/overview"},
	}
	for _, tc := range otherRoutes {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(oversized))
			if tc.path == "/admin/overview" {
				req.AddCookie(adminCookie)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want 200; body=%s", tc.path, recorder.Code, recorder.Body.String())
			}
		})
	}
}
