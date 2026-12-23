package httpapi

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"token-exchange/gateway/internal/config"
	contract "token-exchange/gateway/internal/contracts/adminapi"
)

const testAdminToken = "test-admin-token"

func newAdminSessionTestHandler(adminToken string, ttl time.Duration, secure bool) http.Handler {
	return New(Deps{
		Cfg: config.Config{
			AdminToken:        adminToken,
			AdminSessionTTL:   ttl,
			AdminCookieSecure: secure,
		},
		AdminRepository: &contract.MockRepository{
			GetOverviewFunc: func(context.Context) (contract.Overview, error) {
				return contract.Overview{TotalRequests: 7}, nil
			},
		},
	})
}

func adminLoginRecorder(handler http.Handler, body, contentType, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func assertUnauthorized(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	assertErrorResponse(t, recorder, http.StatusUnauthorized, "unauthorized", "gateway_error")
}

func TestAdminSessionLoginFailure(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 0, false)
	validBody := `{"token":"` + testAdminToken + `"}`

	cases := []struct {
		name        string
		body        string
		contentType string
	}{
		{"wrong token", `{"token":"wrong-token"}`, "application/json"},
		{"empty token", `{"token":""}`, "application/json"},
		{"missing token field", `{}`, "application/json"},
		{"invalid json", `{not-json`, "application/json"},
		{"form content type", "token=" + testAdminToken, "application/x-www-form-urlencoded"},
		{"missing content type", validBody, ""},
		{"oversized body", `{"token":"` + strings.Repeat("x", 5000) + `"}`, "application/json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := adminLoginRecorder(handler, tc.body, tc.contentType, "")
			assertUnauthorized(t, recorder)
			if got := recorder.Header().Get("Set-Cookie"); got != "" {
				t.Fatalf("failed login issued Set-Cookie: %q", got)
			}
			if strings.Contains(recorder.Body.String(), testAdminToken) {
				t.Fatalf("failed login echoed admin token: %s", recorder.Body.String())
			}
		})
	}

	t.Run("empty configured token", func(t *testing.T) {
		emptyHandler := newAdminSessionTestHandler("", 0, false)
		recorder := adminLoginRecorder(emptyHandler, `{"token":""}`, "application/json", "")
		assertUnauthorized(t, recorder)
	})
}

func TestAdminSessionLoginCookieAttributes(t *testing.T) {
	for _, secure := range []bool{false, true} {
		name := fmt.Sprintf("secure=%v", secure)
		t.Run(name, func(t *testing.T) {
			handler := newAdminSessionTestHandler(testAdminToken, 15*time.Minute, secure)
			recorder := adminLoginRecorder(handler, `{"token":"`+testAdminToken+`"}`, "application/json; charset=utf-8", "")
			if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != `{"status":"ok"}` {
				t.Fatalf("login status=%d body=%q, want 200 ok", recorder.Code, recorder.Body.String())
			}
			if got := recorder.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			cookies := recorder.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookies = %d, want 1", len(cookies))
			}
			cookie := cookies[0]
			if cookie.Name != adminSessionCookieName {
				t.Fatalf("cookie name = %q, want %q", cookie.Name, adminSessionCookieName)
			}
			raw, err := hex.DecodeString(cookie.Value)
			if err != nil || len(raw) != 32 {
				t.Fatalf("session id is not 32 random bytes hex: len=%d err=%v", len(raw), err)
			}
			if cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode ||
				cookie.MaxAge != 900 || cookie.Secure != secure {
				t.Fatalf("unexpected cookie attributes: %+v", cookie)
			}
			if strings.Contains(recorder.Header().Get("Set-Cookie"), testAdminToken) {
				t.Fatal("Set-Cookie contained admin token")
			}

			second := adminLoginRecorder(handler, `{"token":"`+testAdminToken+`"}`, "application/json", "")
			secondCookie := second.Result().Cookies()[0]
			if secondCookie.Value == cookie.Value {
				t.Fatal("two logins issued identical session IDs")
			}
		})
	}
}

func TestAdminSessionDefaultTTLAndCookieSecureFalse(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 0, false)
	recorder := adminLoginRecorder(handler, `{"token":"`+testAdminToken+`"}`, "application/json", "")
	cookie := recorder.Result().Cookies()[0]
	if cookie.MaxAge != int(config.DefaultAdminSessionTTL/time.Second) {
		t.Fatalf("Max-Age = %d, want %d", cookie.MaxAge, int(config.DefaultAdminSessionTTL/time.Second))
	}
	if cookie.Secure {
		t.Fatal("Secure = true, want false")
	}
}

func TestAdminSessionProtectedRoutes(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 0, false)
	cookie := loginAdmin(t, handler, testAdminToken)

	statusReq := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
	statusReq.AddCookie(cookie)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK || strings.TrimSpace(statusRec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("GET /admin/session status=%d body=%q", statusRec.Code, statusRec.Body.String())
	}

	overviewReq := httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
	overviewReq.AddCookie(cookie)
	overviewRec := httptest.NewRecorder()
	handler.ServeHTTP(overviewRec, overviewReq)
	if overviewRec.Code != http.StatusOK || !strings.Contains(overviewRec.Body.String(), `"total_requests":7`) {
		t.Fatalf("GET /admin/overview status=%d body=%s", overviewRec.Code, overviewRec.Body.String())
	}
}

func TestAdminSessionRejectsMissingForgedExpiredAndHeader(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 500*time.Millisecond, false)
	cookie := loginAdmin(t, handler, testAdminToken)

	paths := []string{"/admin/session", "/admin/overview"}
	cases := []struct {
		name  string
		setup func(*http.Request)
	}{
		{"missing cookie", func(*http.Request) {}},
		{"forged cookie", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: adminSessionCookieName, Value: strings.Repeat("a", 64)})
		}},
		{"legacy static header", func(r *http.Request) {
			r.Header.Set("X-Admin-Token", testAdminToken)
		}},
		{"legacy header with forged cookie", func(r *http.Request) {
			r.Header.Set("X-Admin-Token", testAdminToken)
			r.AddCookie(&http.Cookie{Name: adminSessionCookieName, Value: "forged"})
		}},
	}
	for _, path := range paths {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				tc.setup(req)
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, req)
				assertUnauthorized(t, recorder)
				if strings.Contains(recorder.Body.String(), testAdminToken) ||
					strings.Contains(recorder.Body.String(), cookie.Value) {
					t.Fatalf("unauthorized response leaked credentials: %s", recorder.Body.String())
				}
			})
		}
	}

	t.Run("expired session", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
		req.AddCookie(cookie)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("unexpired session status = %d", recorder.Code)
		}
		time.Sleep(600 * time.Millisecond)
		for _, path := range paths {
			expiredReq := httptest.NewRequest(http.MethodGet, path, nil)
			expiredReq.AddCookie(cookie)
			expiredRec := httptest.NewRecorder()
			handler.ServeHTTP(expiredRec, expiredReq)
			assertUnauthorized(t, expiredRec)
		}
	})

	t.Run("GET /admin/login does not bypass auth", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
		req.Header.Set("X-Admin-Token", testAdminToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		assertUnauthorized(t, recorder)
	})
}

func TestAdminSessionLogout(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 0, false)
	cookie := loginAdmin(t, handler, testAdminToken)

	logout := func(c *http.Cookie, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
		if c != nil {
			req.AddCookie(c)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	recorder := logout(cookie, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("logout status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	cleared := recorder.Result().Cookies()[0]
	if cleared.Name != adminSessionCookieName || cleared.MaxAge != -1 ||
		!cleared.HttpOnly || cleared.Path != "/" || cleared.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected clear cookie: %+v", cleared)
	}
	if strings.Contains(recorder.Body.String(), cookie.Value) {
		t.Fatal("logout response leaked session ID")
	}

	for _, path := range []string{"/admin/session", "/admin/overview"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assertUnauthorized(t, rec)
	}

	// Idempotent: repeated logout without a cookie still returns 200.
	if again := logout(nil, ""); again.Code != http.StatusOK {
		t.Fatalf("second logout status = %d, want 200", again.Code)
	}
}

func TestAdminSessionCSRFOriginCheck(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 0, false)
	cookie := loginAdmin(t, handler, testAdminToken)
	loginBody := `{"token":"` + testAdminToken + `"}`

	t.Run("login origin mismatch", func(t *testing.T) {
		recorder := adminLoginRecorder(handler, loginBody, "application/json", "https://evil.example")
		assertErrorResponse(t, recorder, http.StatusForbidden, "forbidden", "gateway_error")
		if recorder.Header().Get("Set-Cookie") != "" {
			t.Fatal("rejected login issued Set-Cookie")
		}
		if strings.Contains(recorder.Body.String(), testAdminToken) {
			t.Fatal("403 response leaked admin token")
		}
	})

	t.Run("login malformed origin", func(t *testing.T) {
		recorder := adminLoginRecorder(handler, loginBody, "application/json", "not-a-url")
		assertErrorResponse(t, recorder, http.StatusForbidden, "forbidden", "gateway_error")
	})

	t.Run("login matching origin", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(loginBody))
		req.Host = "admin.example:8080"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://admin.example:8080")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("matching origin login status = %d, body=%s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("logout origin mismatch", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
		req.AddCookie(cookie)
		req.Header.Set("Origin", "https://evil.example")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		assertErrorResponse(t, recorder, http.StatusForbidden, "forbidden", "gateway_error")
		if got := recorder.Header().Get("Set-Cookie"); got != "" {
			t.Fatalf("rejected logout cleared cookie: %q", got)
		}
		// Session must remain valid after rejected logout.
		statusReq := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
		statusReq.AddCookie(cookie)
		statusRec := httptest.NewRecorder()
		handler.ServeHTTP(statusRec, statusReq)
		if statusRec.Code != http.StatusOK {
			t.Fatalf("session invalidated by rejected logout: status=%d", statusRec.Code)
		}
	})

	t.Run("logout matching origin", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
		req.Host = "admin.example:8080"
		req.Header.Set("Origin", "https://admin.example:8080")
		req.AddCookie(cookie)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("matching origin logout status = %d", recorder.Code)
		}
	})
}

func TestAdminSessionConcurrentSessions(t *testing.T) {
	handler := newAdminSessionTestHandler(testAdminToken, 0, false)
	const workers = 16
	ids := make([]string, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			login := adminLoginRecorder(handler, `{"token":"`+testAdminToken+`"}`, "application/json", "")
			if login.Code != http.StatusOK {
				t.Errorf("worker %d login status = %d", idx, login.Code)
				return
			}
			cookies := login.Result().Cookies()
			if len(cookies) != 1 {
				t.Errorf("worker %d got %d cookies, want 1", idx, len(cookies))
				return
			}
			cookie := cookies[0]
			ids[idx] = cookie.Value

			req := httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
			req.AddCookie(cookie)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			if recorder.Code != http.StatusOK {
				t.Errorf("worker %d overview status = %d", idx, recorder.Code)
			}
		}(i)
	}
	wg.Wait()

	seen := make(map[string]struct{}, workers)
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			t.Fatal("duplicate session ID issued under concurrency")
		}
		seen[id] = struct{}{}
	}

	// Logout of one session must not affect the others.
	var first *http.Cookie
	for _, id := range ids {
		first = &http.Cookie{Name: adminSessionCookieName, Value: id}
		break
	}
	logoutReq := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	logoutReq.AddCookie(first)
	handler.ServeHTTP(httptest.NewRecorder(), logoutReq)

	for _, id := range ids {
		req := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
		req.AddCookie(&http.Cookie{Name: adminSessionCookieName, Value: id})
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		want := http.StatusOK
		if id == first.Value {
			want = http.StatusUnauthorized
		}
		if recorder.Code != want {
			t.Fatalf("session status = %d, want %d", recorder.Code, want)
		}
	}
}

func TestAdminSessionNoCredentialLeakage(t *testing.T) {
	const secretToken = "super-secret-admin-token-value"
	handler := newAdminSessionTestHandler(secretToken, 0, false)
	cookie := loginAdmin(t, handler, secretToken)

	login := adminLoginRecorder(handler, `{"token":"wrong-secret"}`, "application/json", "")
	responses := []*httptest.ResponseRecorder{login}
	requests := []*http.Request{
		func() *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/admin/session", nil)
			req.Header.Set("X-Admin-Token", secretToken)
			return req
		}(),
		func() *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
			req.AddCookie(&http.Cookie{Name: adminSessionCookieName, Value: "forged-session-id"})
			return req
		}(),
		func() *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
			req.AddCookie(cookie)
			req.Header.Set("Origin", "https://evil.example")
			return req
		}(),
	}
	for _, req := range requests {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		responses = append(responses, recorder)
	}

	for i, recorder := range responses {
		output := recorder.Body.String()
		for _, headerValues := range recorder.Header() {
			output += "\n" + strings.Join(headerValues, "\n")
		}
		if strings.Contains(output, secretToken) || strings.Contains(output, cookie.Value) {
			t.Fatalf("response %d leaked admin token or session ID: %s", i, output)
		}
	}
}
