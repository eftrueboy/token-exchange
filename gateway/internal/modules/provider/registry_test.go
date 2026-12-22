package provider_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractprovider "token-exchange/gateway/internal/contracts/provider"
	moduleprovider "token-exchange/gateway/internal/modules/provider"
)

// Compile-time checks that Registry satisfies the public resolver contract.
var (
	_ contractinference.ProviderResolver = (*moduleprovider.Registry)(nil)
	_ contractinference.ProviderResolver = moduleprovider.NewRegistry()
)

func newNamedMock(name string) *contractprovider.MockProvider {
	return &contractprovider.MockProvider{NameFunc: func() string { return name }}
}

func assertErrorContains(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %q, want it to contain %q", err.Error(), part)
		}
	}
}

func TestRegistryRegisterResolveEmpty(t *testing.T) {
	r := moduleprovider.NewRegistry()
	if got := r.Names(); len(got) != 0 {
		t.Fatalf("Names() = %v, want empty", got)
	}
	if p, ok := r.Resolve("tokenhub"); ok || p != nil {
		t.Fatalf("Resolve(tokenhub) = (%v, %v), want (nil, false)", p, ok)
	}
}

func TestRegistryRegisterRejectsInvalidInput(t *testing.T) {
	r := moduleprovider.NewRegistry()
	p := newNamedMock("tokenhub")

	assertErrorContains(t, r.Register("", p), "name", "empty")
	assertErrorContains(t, r.Register("tokenhub", nil), "tokenhub", "nil")
	assertErrorContains(t, r.Register("", nil), "name", "empty")

	if got := r.Names(); len(got) != 0 {
		t.Fatalf("Names() = %v, want empty after rejected registrations", got)
	}
	if got, ok := r.Resolve(""); ok || got != nil {
		t.Fatalf("Resolve(\"\") = (%v, %v), want (nil, false)", got, ok)
	}
}

func TestRegistryRegisterRejectsDuplicateWithoutOverwrite(t *testing.T) {
	r := moduleprovider.NewRegistry()
	first := newNamedMock("first")
	second := newNamedMock("second")
	if err := r.Register("tokenhub", first); err != nil {
		t.Fatalf("Register(first): %v", err)
	}

	assertErrorContains(t, r.Register("tokenhub", second), "tokenhub", "already registered")

	got, ok := r.Resolve("tokenhub")
	if !ok {
		t.Fatal("Resolve(tokenhub) ok=false, want true")
	}
	if got != first {
		t.Fatalf("Resolve(tokenhub) = %v, want original instance %v", got, first)
	}
	if names := r.Names(); !reflect.DeepEqual(names, []string{"tokenhub"}) {
		t.Fatalf("Names() = %v, want [tokenhub]", names)
	}
}

func TestRegistryNamesSortedSnapshot(t *testing.T) {
	r := moduleprovider.NewRegistry()
	for _, name := range []string{"zebra", "alpha", "middle"} {
		if err := r.Register(name, newNamedMock(name)); err != nil {
			t.Fatalf("Register(%q): %v", name, err)
		}
	}

	snapshot := r.Names()
	want := []string{"alpha", "middle", "zebra"}
	if !reflect.DeepEqual(snapshot, want) {
		t.Fatalf("Names() = %v, want sorted %v", snapshot, want)
	}
	snapshot[0] = "mutated"
	if err := r.Register("beta", newNamedMock("beta")); err != nil {
		t.Fatalf("Register(beta): %v", err)
	}
	if got := r.Names(); !reflect.DeepEqual(got, []string{"alpha", "beta", "middle", "zebra"}) {
		t.Fatalf("Names() = %v, want [alpha beta middle zebra]", got)
	}
	if snapshot[0] != "mutated" || len(snapshot) != 3 {
		t.Fatalf("snapshot was modified by registry: %v", snapshot)
	}
}

func TestRegistryImplementsProviderResolver(t *testing.T) {
	const responseBody = `{"id":"from-tokenhub"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseBody))
	}))
	defer server.Close()

	var resolver contractinference.ProviderResolver = moduleprovider.NewRegistry()
	reg := resolver.(*moduleprovider.Registry)
	if err := reg.Register("tokenhub", moduleprovider.NewTokenHub(server.URL, "test-key")); err != nil {
		t.Fatalf("Register(tokenhub): %v", err)
	}

	p, ok := resolver.Resolve("tokenhub")
	if !ok || p == nil {
		t.Fatalf("Resolve(tokenhub) = (%v, %v), want registered provider", p, ok)
	}
	if got := p.Name(); got != "tokenhub" {
		t.Fatalf("Name() = %q, want tokenhub", got)
	}
	resp, err := p.ChatCompletions(context.Background(), contractprovider.ChatRequest{Body: []byte(`{}`)})
	if err != nil {
		t.Fatalf("ChatCompletions: %v", err)
	}
	if resp.HTTPStatus != http.StatusOK || string(resp.Body) != responseBody {
		t.Fatalf("ChatCompletions = (%+v, %v), want 200 and %q", resp, err, responseBody)
	}
	if p, ok := resolver.Resolve("unknown"); ok || p != nil {
		t.Fatalf("Resolve(unknown) = (%v, %v), want (nil, false)", p, ok)
	}
}

func TestRegistryZeroValueUsable(t *testing.T) {
	var r moduleprovider.Registry
	p := newNamedMock("tokenhub")
	if got, ok := r.Resolve("tokenhub"); ok || got != nil {
		t.Fatalf("zero-value Resolve = (%v, %v), want (nil, false)", got, ok)
	}
	if got := r.Names(); len(got) != 0 {
		t.Fatalf("zero-value Names() = %v, want empty", got)
	}
	if err := r.Register("tokenhub", p); err != nil {
		t.Fatalf("zero-value Register: %v", err)
	}
	if got, ok := r.Resolve("tokenhub"); !ok || got != p {
		t.Fatalf("zero-value Resolve = (%v, %v), want %v", got, ok, p)
	}
}

func TestRegistryConcurrentRegisterResolveNames(t *testing.T) {
	const (
		writers = 32
		readers = 16
		loops   = 200
	)
	r := moduleprovider.NewRegistry()
	known := newNamedMock("known")
	if err := r.Register("known", known); err != nil {
		t.Fatalf("Register(known): %v", err)
	}

	providers := make([]*contractprovider.MockProvider, writers)
	for i := range providers {
		providers[i] = newNamedMock(fmt.Sprintf("p-%02d", i))
	}

	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errCh <- r.Register(fmt.Sprintf("p-%02d", i), providers[i])
		}(i)
	}
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < loops; j++ {
				if p, ok := r.Resolve("known"); !ok || p != known {
					t.Errorf("Resolve(known) = (%v, %v), want original instance", p, ok)
				}
				if p, ok := r.Resolve("missing"); ok || p != nil {
					t.Errorf("Resolve(missing) = (%v, %v), want (nil, false)", p, ok)
				}
				names := r.Names()
				if !sort.StringsAreSorted(names) {
					t.Errorf("Names() not sorted: %v", names)
				}
				names[0] = "mutated"
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent Register: %v", err)
		}
	}

	want := make([]string, 0, writers+1)
	want = append(want, "known")
	for i := 0; i < writers; i++ {
		want = append(want, fmt.Sprintf("p-%02d", i))
	}
	sort.Strings(want)
	if got := r.Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	for i, p := range providers {
		got, ok := r.Resolve(fmt.Sprintf("p-%02d", i))
		if !ok || got != p {
			t.Fatalf("Resolve(p-%02d) = (%v, %v), want %v", i, got, ok, p)
		}
	}
}

func TestRegistryConcurrentDuplicateRegistration(t *testing.T) {
	const contenders = 32
	r := moduleprovider.NewRegistry()
	providers := make([]*contractprovider.MockProvider, contenders)
	for i := range providers {
		providers[i] = newNamedMock("shared")
	}

	var wg sync.WaitGroup
	errs := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- r.Register("shared", providers[i])
		}(i)
	}
	wg.Wait()
	close(errs)

	var successes int
	for err := range errs {
		if err == nil {
			successes++
			continue
		}
		assertErrorContains(t, err, "shared", "already registered")
	}
	if successes != 1 {
		t.Fatalf("successful registrations = %d, want 1", successes)
	}
	got, ok := r.Resolve("shared")
	if !ok {
		t.Fatal("Resolve(shared) ok=false, want true")
	}
	found := false
	for _, p := range providers {
		if got == p {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("Resolve(shared) = %v, want one of the registered contenders", got)
	}
	if names := r.Names(); !reflect.DeepEqual(names, []string{"shared"}) {
		t.Fatalf("Names() = %v, want [shared]", names)
	}
}
