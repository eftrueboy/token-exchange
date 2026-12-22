package ratelimit

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestRedisLimiterRealRedisWindowAndRecovery(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR is not set")
	}
	client := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     os.Getenv("TEST_REDIS_PASSWORD"),
		DialTimeout:  time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
		MaxRetries:   -1,
	})
	defer client.Close()
	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping Redis: %v", err)
	}

	limiter, err := NewRedisLimiter(client, Config{
		Window:    2 * time.Second,
		Limit:     2,
		KeyPrefix: "test:rl:" + uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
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

	time.Sleep(2200 * time.Millisecond)
	decision, err = limiter.Allow(ctx, "key-1")
	if err != nil || !decision.Allowed {
		t.Fatalf("Allow after window = (%+v, %v), want recovered", decision, err)
	}
}

func TestRedisLimiterRealRedisConcurrentAtomicity(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR is not set")
	}
	client := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     os.Getenv("TEST_REDIS_PASSWORD"),
		DialTimeout:  time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
		MaxRetries:   -1,
	})
	defer client.Close()
	limiter, err := NewRedisLimiter(client, Config{
		Window:    10 * time.Second,
		Limit:     5,
		KeyPrefix: "test:rl:" + uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 32
	start := make(chan struct{})
	errs := make(chan error, workers)
	allowed := make(chan bool, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			decision, err := limiter.Allow(context.Background(), "key-1")
			allowed <- decision.Allowed
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(allowed)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for ok := range allowed {
		if ok {
			count++
		}
	}
	if count != 5 {
		t.Fatalf("allowed = %d, want exactly 5", count)
	}
}

func TestRedisLimiterRealRedisSharedAcrossInstances(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("TEST_REDIS_ADDR is not set")
	}
	newClient := func() *redis.Client {
		return redis.NewClient(&redis.Options{
			Addr:         addr,
			Password:     os.Getenv("TEST_REDIS_PASSWORD"),
			DialTimeout:  time.Second,
			ReadTimeout:  time.Second,
			WriteTimeout: time.Second,
			MaxRetries:   -1,
		})
	}
	clientA := newClient()
	defer clientA.Close()
	clientB := newClient()
	defer clientB.Close()

	prefix := "test:rl:" + uuid.NewString()
	newLimiter := func(client redis.Cmdable) *RedisLimiter {
		limiter, err := NewRedisLimiter(client, Config{Window: 10 * time.Second, Limit: 3, KeyPrefix: prefix})
		if err != nil {
			t.Fatal(err)
		}
		return limiter
	}
	limiterA := newLimiter(clientA)
	limiterB := newLimiter(clientB)
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		limiter := limiterA
		if i%2 == 1 {
			limiter = limiterB
		}
		decision, err := limiter.Allow(ctx, "shared-key")
		if err != nil {
			t.Fatal(err)
		}
		wantAllowed := i < 3
		if decision.Allowed != wantAllowed {
			t.Fatalf("Allow #%d = %+v, want allowed=%v", i, decision, wantAllowed)
		}
	}
}
