package main

import (
	"log"
	"net/http"
	"token-exchange/gateway/internal/httpapi"
)
import "token-exchange/gateway/internal/config"

func main() {
	cfg := config.Load()
	log.Printf("gateway listening on :%s", cfg.Port)
	if err := http.ListenAndServe(":"+cfg.Port, httpapi.New()); err != nil {
		log.Fatal(err)
	}
}
