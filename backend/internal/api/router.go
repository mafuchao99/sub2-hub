package api

import (
	"context"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"sub2-hub/internal/config"
)

func NewRouter(
	cfg *config.Config,
	publicHandler *PublicHandler,
	adminHandler *AdminHandler,
	staticFS fs.FS,
) *gin.Engine {
	r := gin.New()
	r.Use(SafeAccessLogger(), gin.Recovery())
	r.Use(SecurityHeadersMiddleware(cfg))
	r.Use(CORSMiddleware(cfg.CORSAllowedOrigins))

	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	// P1-22: Readiness check verifies sub2-hub's own database with a bounded 2s timeout
	// (never touches sub2api-postgres or external upstreams).
	r.GET("/readyz", func(c *gin.Context) {
		if adminHandler != nil {
			checkCtx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
			defer cancel()
			if err := adminHandler.PingOwnDB(checkCtx); err != nil {
				c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not_ready", "error": "database unavailable"})
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})

	// Public desensitized API for new-api embed iframe
	pub := r.Group("/api/public")
	pub.Use(EmbedTokenMiddleware(cfg.EmbedSecret, cfg.RequireEmbedToken))
	{
		pub.GET("/lines", publicHandler.ListPublicLines)
		pub.GET("/lines/:slug/artworks/:uid", publicHandler.GetPublicArtwork)
	}

	// Admin management API
	admin := r.Group("/api/admin")
	admin.Use(AdminAuthMiddleware(cfg.AdminToken))
	{
		admin.GET("/overview", adminHandler.GetOverview)
		admin.POST("/sources", adminHandler.UpsertSource)
		admin.POST("/sources/:id/test", adminHandler.TestSource)
		admin.POST("/sources/:id/sync", adminHandler.SyncSource)
		admin.PUT("/groups/:id/policy", adminHandler.UpdateGroupPolicy)
		admin.PATCH("/channels/:id", adminHandler.UpdateChannel)
		admin.POST("/channels/:id/probe", adminHandler.TriggerChannelProbe)
		admin.GET("/probe-jobs/:jobId", adminHandler.GetProbeJob)
		admin.POST("/virtual-lines", adminHandler.UpsertVirtualLine)
		admin.PATCH("/virtual-lines/:id", adminHandler.PatchVirtualLine)
		admin.GET("/vision-judge", adminHandler.GetVisionJudge)
		admin.PUT("/vision-judge", adminHandler.UpdateVisionJudge)
		admin.GET("/svg-prompts", adminHandler.GetSVGPrompts)
		admin.POST("/svg-prompts", adminHandler.CreateSVGPrompt)
		admin.PUT("/svg-prompts/config", adminHandler.UpdateSVGPromptConfig)
		admin.POST("/svg-prompts/reorder", adminHandler.ReorderSVGPrompts)
		admin.POST("/svg-prompts/reset-defaults", adminHandler.ResetDefaultSVGPrompts)
		admin.PUT("/svg-prompts/:id", adminHandler.UpdateSVGPrompt)
		admin.DELETE("/svg-prompts/:id", adminHandler.DeleteSVGPrompt)
		admin.GET("/svg-reviews", adminHandler.ListSVGReviews)
		admin.POST("/svg-reviews/:uid/decision", adminHandler.DecideSVGReview)
		admin.POST("/svg-reviews/groups/:groupId/reject-all", adminHandler.RejectSVGReviewGroup)
		admin.GET("/runs/:uid/artwork", adminHandler.GetRunArtwork)
		admin.DELETE("/runs/:uid", adminHandler.DeleteProbeRun)
		admin.POST("/runs/batch-delete", adminHandler.BatchDeleteProbeRuns)
		admin.POST("/embed-token", adminHandler.IssueEmbedToken)
	}

	// Serve embedded React SPA
	if staticFS != nil {
		fileServer := http.FileServer(http.FS(staticFS))
		r.NoRoute(func(c *gin.Context) {
			reqPath := strings.TrimPrefix(path.Clean(c.Request.URL.Path), "/")
			if strings.HasPrefix(reqPath, "api/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "api route not found"})
				return
			}
			if reqPath != "" && reqPath != "." {
				if f, err := staticFS.Open(reqPath); err == nil {
					_ = f.Close()
					fileServer.ServeHTTP(c.Writer, c.Request)
					return
				}
			}
			indexBytes, err := fs.ReadFile(staticFS, "index.html")
			if err != nil {
				c.String(http.StatusNotFound, "frontend bundle not built yet")
				return
			}
			c.Data(http.StatusOK, "text/html; charset=utf-8", indexBytes)
		})
	}

	return r
}
