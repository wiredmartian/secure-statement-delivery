// Package server builds the Gin engine and wires dependencies.
package server

import (
	"github.com/gin-gonic/gin"
)

// New returns a configured Gin engine with all routes registered.
func New() *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery())
	registerRoutes(r)
	return r
}
