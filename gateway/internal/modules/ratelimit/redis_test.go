package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"

	contractratelimit "token-exchange/gateway/internal/contracts/ratelimit"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisLimiterAllowsWithinLimitAndRejectsWithRetry(t *testing.T) {
	limiter, _ := newTestLimiter(t, 2)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		decision, err := limiter.Allow(ctx, "key-1")
		if err != nil || !decision.Allowed {
			t.Fatalf("Allow #%d = (%+v, %v), want allowed", i, decision, err)
		}
	}
	decision, err := limiter.Allow(ctx, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Allowed || decision.RetryAfter <= 0 {
		t.Fatalf("third Allow = %+v, want limited with retry", decision)
	}
	if got := decision.RetryAfterSeconds(); got < 1 {
		t.Fatalf("RetryAfterSeconds = %d, want >=1", got)
	}
}

func TestRedisLimiterSubjectsAreIndependent(t *testing.T) {
	limiter, _ := newTestLimiter(t, 1)
	ctx := context.Background()
	if decision, err := limiter.Allow(ctx, "key-1"); err != nil || !decision.Allowed {
		t.Fatalf("key-1 = (%+v, %v)", decision, err)
	}
	if decision, err := limiter.Allow(ctx, "key-2"); err != nil || !decision.Allowed {
		t.Fatalf("key-2 = (%+v, %v)", decision, err)
	}
	if decision, err := limiter.Allow(ctx, "key-1"); err != nil || decision.Allowed {
		t.Fatalf("key-1 repeat = (%+v, %v), want limited", decision, err)
	}
}

func TestRedisLimiterWindowDecay(t *testing.T) {
	limiter, _ := newTestLimiter(t, 2)
	ctx := context.Background()
	base := int64(1_700_000_000_000) / 60_000 * 60_000
	for i := 0; i < 2; i++ {
		if _, err := limiter.allowAt(ctx, "key-1", base); err != nil {
			t.Fatal(err)
		}
	}
	decision, err := limiter.allowAt(ctx, "key-1", base+60_000)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Allowed {
		t.Fatalf("Allow at new window start = %+v, want previous bucket weight to reject", decision)
	}
	decision, err = limiter.allowAt(ctx, "key-1", base+90_000)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.Allowed {
		t.Fatalf("Allow after decay = %+v, want weighted decay to allow", decision)
	}
}

func TestRedisLimiterConcurrentAtomicity(t *testing.T) {
	limiter, _ := newTestLimiter(t, 5)
	ctx := context.Background()
	base := int64(1_700_000_000_000) / 60_000 * 60_000
	const workers = 32
	results := make(chan bool, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			decision, err := limiter.allowAt(ctx, "key-1", base)
			results <- decision.Allowed
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	allowed := 0
	for result := range results {
		if result {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("allowed = %d, want exactly 5", allowed)
	}
}

func TestRedisLimiterReturnsRedisError(t *testing.T) {
	limiter, mr := newTestLimiter(t, 1)
	mr.Close()
	decision, err := limiter.Allow(context.Background(), "key-1")
	if err == nil || decision.Allowed {
		t.Fatalf("Allow after redis close = (%+v, %v), want error", decision, err)
	}
}

func TestRedisLimiterRejectsEmptySubject(t *testing.T) {
	limiter, _ := newTestLimiter(t, 1)
	if _, err := limiter.Allow(context.Background(), " "); err == nil {
		t.Fatal("Allow(empty subject) succeeded, want error")
	}
}

func TestNewRedisLimiterConfig(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()

	if _, err := NewRedisLimiter(nil, Config{}); err == nil {
		t.Fatal("NewRedisLimiter(nil) succeeded, want error")
	}
	limiter, err := NewRedisLimiter(client, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if limiter.windowMs != 60000 || limiter.limit != 60 || limiter.keyPrefix != defaultKeyPrefix {
		t.Fatalf("defaults = %+v", limiter)
	}
	if _, err := NewRedisLimiter(client, Config{Window: time.Nanosecond}); err == nil {
		t.Fatal("sub-millisecond window succeeded, want error")
	}
}

func TestRedisLimiterImplementsContract(t *testing.T) {
	var _ contractratelimit.Limiter = (*RedisLimiter)(nil)
	var _ contractratelimit.Limiter = (*contractratelimit.MockLimiter)(nil)
}

func newTestLimiter(t *testing.T, limit int) (*RedisLimiter, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	limiter, err := NewRedisLimiter(client, Config{Window: 60 * time.Second, Limit: limit})
	if err != nil {
		t.Fatal(err)
	}
	return limiter, mr
}
