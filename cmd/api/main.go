package main

import (
	"log"

	"github.com/wiredmartian/secure-statement-delivery/internal/config"
	"github.com/wiredmartian/secure-statement-delivery/internal/server"
)

func main() {
	cfg := config.Load()
	if err := server.New().Run(cfg.HTTPAddr); err != nil {
		log.Fatal(err)
	}
}
