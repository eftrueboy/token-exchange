package httpapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	contractinference "token-exchange/gateway/internal/contracts/inference"
	ratelimitmodule "token-exchange/gateway/internal/modules/ratelimit"
)

const (
	redisProxyDialTimeout = 300 * time.Millisecond
	redisProxyIoTimeout   = 300 * time.Millisecond
	redisFaultWindow      = 5 * time.Minute
)

// redisFaultProxy forwards TCP traffic from a local loopback port to a real
// Redis server. Stopping and restarting it on the same port simulates a Redis
// outage and recovery without restarting the gateway or its Redis client.
type redisFaultProxy struct {
	upstream string
	addr     string
	mu       sync.Mutex
	listener net.Listener
	conns    []net.Conn
	stopped  bool
	wg       sync.WaitGroup
}

func startRedisFaultProxy(t *testing.T, upstream string) *redisFaultProxy {
	t.Helper()
	p := &redisFaultProxy{upstream: upstream, addr: "127.0.0.1:0"}
	p.start(t)
	t.Cleanup(p.stop)
	return p
}

func (p *redisFaultProxy) start(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	addr := p.addr
	p.mu.Unlock()

	var listener net.Listener
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		listener, err = net.Listen("tcp", addr)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("listen proxy %q: %v", addr, err)
	}

	p.mu.Lock()
	p.listener = listener
	p.addr = listener.Addr().String()
	p.conns = nil
	p.stopped = false
	p.mu.Unlock()
	p.wg.Add(1)
	go p.serve(listener)
}

func (p *redisFaultProxy) serve(listener net.Listener) {
	defer p.wg.Done()
	for {
		clientConn, err := listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.stopped {
			p.mu.Unlock()
			_ = clientConn.Close()
			return
		}
		p.conns = append(p.conns, clientConn)
		p.mu.Unlock()
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer clientConn.Close()
			upstreamConn, err := net.DialTimeout("tcp", p.upstream, redisProxyDialTimeout)
			if err != nil {
				return
			}
			defer upstreamConn.Close()

			var copyWG sync.WaitGroup
			copyWG.Add(2)
			go func() {
				defer copyWG.Done()
				_, _ = io.Copy(upstreamConn, clientConn)
				_ = clientConn.Close()
				_ = upstreamConn.Close()
			}()
			go func() {
				defer copyWG.Done()
				_, _ = io.Copy(clientConn, upstreamConn)
				_ = upstreamConn.Close()
				_ = clientConn.Close()
			}()
			copyWG.Wait()
		}()
	}
}

func (p *redisFaultProxy) stop() {
	p.mu.Lock()
	p.stopped = true
	listener := p.listener
	p.listener = nil
	conns := p.conns
	p.conns = nil
	p.mu.Unlock()
	if listener != nil {
		_ = listener.Close()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
	p.wg.Wait()
}

func (p *redisFaultProxy) restart(t *testing.T) {
	t.Helper()
	p.stop()
	p.start(t)
}

func (p *redisFaultProxy) address() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.addr
}

func assertRetryAfterSeconds(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	seconds, err := strconv.Atoi(recorder.Header().Get("Retry-After"))
	if err != nil || seconds < 1 {
		t.Fatalf("Retry-After = %q, want positive integer seconds", recorder.Header().Get("Retry-After"))
	}
}

func TestRateLimitRealRedisFaultInjectionFailOpenAndRecovery(t *testing.T) {
	upstream := os.Getenv("TEST_REDIS_ADDR")
	if upstream == "" {
		t.Skip("TEST_REDIS_ADDR is not set")
	}
	proxy := startRedisFaultProxy(t, upstream)

	client := redis.NewClient(&redis.Options{
		Addr:         proxy.address(),
		Password:     os.Getenv("TEST_REDIS_PASSWORD"),
		DialTimeout:  redisProxyIoTimeout,
		ReadTimeout:  redisProxyIoTimeout,
		WriteTimeout: redisProxyIoTimeout,
		MaxRetries:   -1,
	})
	defer client.Close()
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("ping proxied Redis: %v", err)
	}

	limiter, err := ratelimitmodule.NewRedisLimiter(client, ratelimitmodule.Config{
		Window:    redisFaultWindow,
		Limit:     1,
		KeyPrefix: "test:rl:fault:" + uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}

	inferenceCalls := 0
	inferenceSvc := &contractinference.MockService{
		CompleteFunc: func(_ context.Context, req contractinference.Request) (contractinference.Response, error) {
			inferenceCalls++
			if req.APIKeyID != "key-1" {
				t.Fatalf("inference APIKeyID = %q, want key-1", req.APIKeyID)
			}
			return contractinference.Response{HTTPStatus: http.StatusOK, Body: []byte(`{"id":"chatcmpl-ok"}`)}, nil
		},
	}
	handler := newRateLimitTestHandler(t, limiter, inferenceSvc)
	body := `{"model":"chat-default","messages":[]}`

	beforeAllowed := rateLimitMetric(t, "allowed")
	beforeLimited := rateLimitMetric(t, "limited")
	beforeError := rateLimitMetric(t, "error")

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(body))
	if recorder.Code != http.StatusOK || inferenceCalls != 1 {
		t.Fatalf("initial request status=%d inferenceCalls=%d, want 200/1", recorder.Code, inferenceCalls)
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(body))
	assertErrorResponse(t, recorder, http.StatusTooManyRequests,
		"rate limit exceeded", "rate_limit_error")
	assertRetryAfterSeconds(t, recorder)
	if inferenceCalls != 1 {
		t.Fatalf("inferenceCalls = %d, want 1", inferenceCalls)
	}

	// Simulate Redis outage: limiter returns an error, middleware must fail open.
	proxy.stop()
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(body))
	if recorder.Code != http.StatusOK || inferenceCalls != 2 ||
		recorder.Header().Get("Retry-After") != "" {
		t.Fatalf("outage request status=%d inferenceCalls=%d retryAfter=%q, want 200/2/empty (fail-open)",
			recorder.Code, inferenceCalls, recorder.Header().Get("Retry-After"))
	}
	if got := rateLimitMetric(t, "error") - beforeError; got != 1 {
		t.Fatalf("error metric delta = %v, want 1 immediately after outage", got)
	}

	// Restore Redis on the same port: the existing client and limiter must
	// resume enforcing the same counter without a gateway restart.
	proxy.restart(t)
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRateLimitChatRequest(body))
	assertErrorResponse(t, recorder, http.StatusTooManyRequests,
		"rate limit exceeded", "rate_limit_error")
	assertRetryAfterSeconds(t, recorder)
	if inferenceCalls != 2 {
		t.Fatalf("inferenceCalls = %d, want 2", inferenceCalls)
	}

	if got := rateLimitMetric(t, "allowed") - beforeAllowed; got != 1 {
		t.Fatalf("allowed metric delta = %v, want 1", got)
	}
	if got := rateLimitMetric(t, "limited") - beforeLimited; got != 2 {
		t.Fatalf("limited metric delta = %v, want 2", got)
	}
	if got := rateLimitMetric(t, "error") - beforeError; got != 1 {
		t.Fatalf("error metric delta = %v, want 1", got)
	}
}
