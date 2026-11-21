// Package health exposes liveness and readiness checks.
package health

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// Liveness reports that the process is up.
func Liveness(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
