package main

import (
	"context"
	"log"
	"net/http"
	"token-exchange/gateway/internal/httpapi"
	"token-exchange/gateway/internal/provider"
	"token-exchange/gateway/internal/store"
)
import "token-exchange/gateway/internal/config"

func main() {
	cfg := config.Load()
	ctx := context.Background()

	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer st.Close()

	prov := provider.NewTokenHub(cfg.ProviderABaseURL, cfg.ProviderAAPIKey)

	srv := &http.Server{
		Addr:    ":" + cfg.Port,
		Handler: httpapi.New(httpapi.Deps{Cfg: cfg, Store: st, Provider: prov}),
	}
	log.Printf("gateway listening on :%s", cfg.Port)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
