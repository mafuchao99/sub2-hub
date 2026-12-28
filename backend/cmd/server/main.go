package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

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
	if !cfg.DevMode {
		gin.SetMode(gin.ReleaseMode)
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
		HostConcurrency:           cfg.HostConcurrency,
		ProxyConcurrency:          cfg.ProxyConcurrency,
		StartGap:                  cfg.ProbeStartGap,
	})
	defer openaiClient.CloseIdleConnections()

	renderer := probe.NewResvgRenderer(cfg.ResvgBinary)
	visionJudge := probe.NewHTTPVisionJudgeWithOptions(probe.HTTPVisionJudgeOptions{
		AllowInsecureHTTP:    cfg.AllowInsecureUpstreamHTTP,
		AllowInternalGateway: cfg.AllowInternalGatewayProbe,
		MaxConcurrency:       cfg.VisionJudgeConcurrency,
		StartGap:             cfg.VisionJudgeStartGap,
	})

	syncSvc := service.NewSyncService(gdb, cipher, sub2Reader)
	aggregator := service.NewAggregatorService(gdb, cfg.Location)
	runner := service.NewProbeRunner(gdb, cipher, sub2Reader, openaiClient, renderer, visionJudge, cfg.WorkerConcurrency)
	runner.SetAggregator(aggregator)
	scheduler := service.NewScheduler(gdb, runner, syncSvc, cfg.Location, cfg.WorkerConcurrency, cfg.RetentionDays)
	scheduler.Configure(service.SchedulerOptions{
		GroupSpreadWindow: cfg.GroupSpreadWindow,
		StartGap:          cfg.ProbeStartGap,
		Aggregator:        aggregator,
	})

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// P1-20: Track startup sync and async manual probe goroutines in unified lifecycle WaitGroup.
	var bgWG sync.WaitGroup
	scheduler.Start(rootCtx)
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		scheduler.SyncEnabledSources(rootCtx)
	}()

	publicHandler := api.NewPublicHandler(aggregator)
	adminHandler := api.NewAdminHandler(cfg, gdb, cipher, sub2Reader, syncSvc, runner, aggregator)
	adminHandler.SetLifecycle(rootCtx, &bgWG)
	router := api.NewRouter(cfg, publicHandler, adminHandler, webdist.FS())

	writeTimeout := cfg.ProbeTimeout + 150*time.Second
	if writeTimeout < 300*time.Second {
		writeTimeout = 300 * time.Second
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout, // covers worst-case streaming probe + resvg + vision judge (up to 120s)
		IdleTimeout:       60 * time.Second,
		BaseContext: func(_ net.Listener) context.Context {
			return rootCtx
		},
	}

	go func() {
		log.Printf("sub2-hub listening on %s (driver=%s, workers=%d, startGap=%s, groupSpread=%s, hostConc=%d, proxyConc=%d, judgeConc=%d, probeTimeout=%s, tz=%s, requireEmbedToken=%v)",
			cfg.ListenAddr(), cfg.DatabaseDriver, cfg.WorkerConcurrency, cfg.ProbeStartGap, cfg.GroupSpreadWindow,
			cfg.HostConcurrency, cfg.ProxyConcurrency, cfg.VisionJudgeConcurrency, cfg.ProbeTimeout, cfg.Timezone, cfg.RequireEmbedToken)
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

	// R2-M05: Close background admission BEFORE launching bgWG.Wait() so no in-flight HTTP handler
	// can ever race bgWG.Add(1) against bgWG.Wait().
	adminHandler.StopBackgroundAdmission()

	// R1-H08: Unified absolute 25s shutdown deadline (strictly within Compose's 30s stop_grace_period)
	// running HTTP shutdown and background task / paid-result persistence drain concurrently.
	shutdownDeadline := time.Now().Add(25 * time.Second)
	shutdownCtx, cancel := context.WithDeadline(context.Background(), shutdownDeadline)
	defer cancel()

	var shutdownWG sync.WaitGroup
	shutdownWG.Add(2)
	go func() {
		defer shutdownWG.Done()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("http shutdown error: %v", err)
		}
	}()
	go func() {
		defer shutdownWG.Done()
		scheduler.Wait()
		bgWG.Wait()
	}()

	done := make(chan struct{})
	go func() {
		shutdownWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		log.Println("sub2-hub stopped cleanly")
	case <-shutdownCtx.Done():
		log.Println("sub2-hub shutdown reached 25s deadline; exiting")
	}
}
