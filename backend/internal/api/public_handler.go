package api

import (
	"errors"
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
		if errors.Is(err, service.ErrPublicCacheContended) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "public line summary is refreshing, please retry shortly"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to build public line summaries"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"lines": lines,
	})
}

func (h *PublicHandler) GetPublicArtwork(c *gin.Context) {
	slug := c.Param("slug")
	uid := c.Param("uid")
	artwork, err := h.aggregator.GetPublicArtwork(c.Request.Context(), slug, uid)
	if err != nil {
		if errors.Is(err, service.ErrPublicArtworkNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "artwork not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load public artwork"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"artwork": artwork,
	})
}
