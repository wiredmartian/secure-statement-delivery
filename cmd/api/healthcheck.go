package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"
)

// healthcheck implements `api healthcheck`: it calls the local liveness
// endpoint and returns the process exit code. The runtime image has no shell
// or curl, so Docker's HEALTHCHECK and the ECS container health check run the
// binary itself.
func healthcheck() int {
	port := "8080"
	if addr := os.Getenv("HTTP_ADDR"); addr != "" {
		if i := strings.LastIndex(addr, ":"); i >= 0 && i < len(addr)-1 {
			port = addr[i+1:]
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/health", nil)
	if err != nil {
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
