// Command screenshare runs screen-sharing sessions on a LiveKit server. The
// admin creates a session with an expiry (4 hours by default) and hands out
// its link or QR code; everyone who opens it joins the same room, sees every
// shared screen, and can share their own.
//
// It serves two ports: the public one (the join page, the join API, and
// LiveKit's /rtc signalling) and the admin one (create and end sessions),
// which must stay on the internal network.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no zoneinfo; TZ still works
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("screenshare stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}
	a, err := newApp(cfg, log, time.Now)
	if err != nil {
		return err
	}
	if len(livekitClientJS) == 0 {
		log.Warn("this build has no LiveKit client (web/vendor/livekit-client.umd.js); the join page won't work")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go a.runJanitor(ctx)

	servers := []*http.Server{
		newServer(cfg.PublicAddr, a.publicHandler(), log),
		newServer(cfg.AdminAddr, a.adminHandler(), log),
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	log.Info("screenshare started", "version", version, "public", cfg.PublicAddr, "admin", cfg.AdminAddr,
		"livekit", cfg.LiveKitURL, "siteName", cfg.SiteName, "branding", a.brand.Names())

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err = <-errc:
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(sctx)
	}
	return err
}
