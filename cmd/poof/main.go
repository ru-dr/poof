// poof: private one-off finder. one binary serves the web ui and the streaming answer api.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"poof/internal/bench"
	"poof/internal/config"
	"poof/internal/server"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 1 && os.Args[1] == "bench" { // rank the answer models: poof bench -runs 2
		if err := bench.Main(cfg, os.Args[2:], os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	srv, err := server.New(cfg)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.Background(ctx)

	hs := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      120 * time.Second, // answers stream for well under this
		IdleTimeout:       60 * time.Second,
	}
	// on restart (a deploy), stop taking new requests but let answers that are streaming finish (up to the
	// answer limit), so nobody sees "can't reach poof" halfway through. main waits for this before exiting.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()

	log.Printf("%s listening on %s · config: %s · providers: %s · bot check: %v", cfg.Site.Name, cfg.Server.Addr, cfg.Source, srv.ProviderNames(), cfg.BotCheck.Secret != "")
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-stopped
}
