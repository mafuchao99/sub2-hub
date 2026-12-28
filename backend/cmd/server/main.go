package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sub2-hub/internal/api"
	"sub2-hub/internal/config"
	"sub2-hub/internal/crypto"
	"sub2-hub/internal/db"
	"sub2-hub/internal/probe"
	"sub2-hub/internal/service"
	"sub2-hub/internal/sub2"
	"sub2-hub/webdist"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	gdb, err := db.Open(cfg)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}

	cipher := crypto.NewCipher(cfg.EncryptionKey)
	sub2Reader := sub2.NewPGReader()
	defer sub2Reader.Close()

	openaiClient := probe.NewOpenAIClientWithOptions(probe.OpenAIClientOptions{
		Timeout:                   cfg.ProbeTimeout,
		AllowInsecureHTTP:         cfg.AllowInsecureUpstreamHTTP,
		AllowInternalGatewayProbe: cfg.AllowInternalGatewayProbe,
	})
	defer openaiClient.CloseIdleConnections()

	renderer := probe.NewResvgRenderer(cfg.ResvgBinary)
	visionJudge := probe.NewHTTPVisionJudge(cfg.AllowInsecureUpstreamHTTP)

	syncSvc := service.NewSyncService(gdb, cipher, sub2Reader)
	aggregator := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, sub2Reader, openaiClient, renderer, visionJudge, cfg.WorkerConcurrency)
	runner.SetAggregator(aggregator)
	scheduler := service.NewScheduler(gdb, runner, syncSvc, cfg.Location, cfg.WorkerConcurrency, cfg.RetentionDays)

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	scheduler.Start(rootCtx)
	go scheduler.SyncEnabledSources(rootCtx)

	publicHandler := api.NewPublicHandler(aggregator)
	adminHandler := api.NewAdminHandler(cfg, gdb, cipher, sub2Reader, syncSvc, runner, aggregator)
	router := api.NewRouter(cfg, publicHandler, adminHandler, webdist.FS())

	writeTimeout := cfg.ProbeTimeout + 60*time.Second
	if writeTimeout < 240*time.Second {
		writeTimeout = 240 * time.Second
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout, // covers worst-case streaming probe + resvg + vision judge
		IdleTimeout:       60 * time.Second,
		BaseContext: func(_ net.Listener) context.Context {
			return rootCtx
		},
	}

	go func() {
		log.Printf("sub2-hub listening on %s (driver=%s, workers=%d, probeTimeout=%s, tz=%s, requireEmbedToken=%v)",
			cfg.ListenAddr(), cfg.DatabaseDriver, cfg.WorkerConcurrency, cfg.ProbeTimeout, cfg.Timezone, cfg.RequireEmbedToken)
		if cfg.ProbeTimeout < 180*time.Second {
			log.Printf("WARNING: PROBE_TIMEOUT_SECONDS=%ds is low for high-reasoning Panda SVG streaming probes; recommend 240-360s in .env",
				int(cfg.ProbeTimeout.Seconds()))
		}
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server error: %v", err)
		}
	}()

	<-rootCtx.Done()
	log.Println("shutting down sub2-hub gracefully...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("http shutdown error: %v", err)
	}
	scheduler.Wait()
	log.Println("sub2-hub stopped cleanly")
}
