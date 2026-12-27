package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"sub2-hub/internal/service"
)

type PublicHandler struct {
	aggregator *service.AggregatorService
}

func NewPublicHandler(aggregator *service.AggregatorService) *PublicHandler {
	return &PublicHandler{aggregator: aggregator}
}

func (h *PublicHandler) ListPublicLines(c *gin.Context) {
	lines, err := h.aggregator.BuildPublicLines(c.Request.Context(), false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to build public line summaries"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"lines": lines,
	})
}
