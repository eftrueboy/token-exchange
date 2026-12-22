package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"token-exchange/gateway/internal/config"
	contractfacts "token-exchange/gateway/internal/contracts/facts"
	contractinference "token-exchange/gateway/internal/contracts/inference"
	contractrouting "token-exchange/gateway/internal/contracts/routing"
	inferencemodule "token-exchange/gateway/internal/modules/inference"
)

func TestStaticRoutingSelectsDifferentRegisteredProviders(t *testing.T) {
	var hitsA, hitsB atomic.Int32
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"provider":"a","usage":{"prompt_tokens":1}}`))
	}))
	defer serverA.Close()
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"provider":"b","usage":{"prompt_tokens":2}}`))
	}))
	defer serverB.Close()

	registry, err := newProviderRegistry([]config.ProviderConfig{
		{Name: "provider-a", BaseURL: serverA.URL, APIKey: "key-a"},
		{Name: "provider-b", BaseURL: serverB.URL, APIKey: "key-b"},
	})
	if err != nil {
		t.Fatal(err)
	}

	routing := &contractrouting.MockService{
		LookupAliasFunc: func(_ context.Context, alias string) (contractrouting.Alias, error) {
			switch alias {
			case "alias-a":
				return contractrouting.Alias{Provider: "provider-a", UpstreamModel: "model-a"}, nil
			case "alias-b":
				return contractrouting.Alias{Provider: "provider-b", UpstreamModel: "model-b"}, nil
			default:
				return contractrouting.Alias{}, errors.New("unknown alias")
			}
		},
	}
	var finalizedProviders []string
	facts := &contractfacts.MockService{
		NormalizeUsageFunc: func(raw json.RawMessage) contractfacts.Usage {
			return contractfacts.Usage{Details: raw, Source: "unknown"}
		},
		FinalizeNonStreamFunc: func(_ context.Context, req contractfacts.Request, _ contractfacts.Result) error {
			finalizedProviders = append(finalizedProviders, req.Provider)
			return nil
		},
	}

	svc := inferencemodule.NewService(routing, registry, facts, nil)
	for _, alias := range []string{"alias-a", "alias-b"} {
		resp, err := svc.Complete(context.Background(), contractinferenceRequest(alias))
		if err != nil {
			t.Fatalf("Complete(%s): %v", alias, err)
		}
		if resp.HTTPStatus != http.StatusOK {
			t.Fatalf("Complete(%s) status = %d", alias, resp.HTTPStatus)
		}
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("upstream hits = (%d,%d), want (1,1)", hitsA.Load(), hitsB.Load())
	}
	if len(finalizedProviders) != 2 || finalizedProviders[0] != "provider-a" || finalizedProviders[1] != "provider-b" {
		t.Fatalf("finalized providers = %v, want [provider-a provider-b]", finalizedProviders)
	}
}

func contractinferenceRequest(alias string) contractinference.Request {
	return contractinference.Request{
		TenantID:   "tenant",
		UserID:     "user",
		APIKeyID:   "key",
		ModelAlias: alias,
		Body:       []byte(`{"model":"` + alias + `","messages":[]}`),
		StartedAt:  time.Now(),
	}
}
