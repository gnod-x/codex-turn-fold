package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gnod-x/codex-turn-fold/internal/buildinfo"
	"github.com/gnod-x/codex-turn-fold/internal/proxy"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "codex-turn-fold:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("codex-turn-fold", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configPath := flags.String("config", "", "YAML configuration file (optional)")
	listen := flags.String("listen", "", "listen address; default 127.0.0.1:8186")
	upstream := flags.String("upstream", "", "upstream API base URL, including its API prefix")
	upstreamKey := flags.String("upstream-key-env", "", "environment variable holding an upstream API key")
	clientKey := flags.String("client-key-env", "", "environment variable holding a local access key")
	check := flags.Bool("check", false, "validate configuration and credential presence, then exit")
	version := flags.Bool("version", false, "print version and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stderr)
			fmt.Fprintln(stderr, "Usage: codex-turn-fold [flags]")
			flags.PrintDefaults()
			return nil
		}
		return errors.New("invalid command-line flags; see -help")
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments; see -help")
	}
	if *version {
		fmt.Fprintln(stdout, "codex-turn-fold", buildinfo.Version)
		return nil
	}
	cfg := proxy.DefaultConfig()
	if *configPath != "" {
		raw, err := os.ReadFile(*configPath)
		if err != nil {
			return errors.New("could not read configuration file")
		}
		cfg, err = proxy.ParseConfig(raw)
		if err != nil {
			return err
		}
	}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "listen":
			cfg.Listen = *listen
		case "upstream":
			cfg.Upstream = *upstream
		case "upstream-key-env":
			cfg.UpstreamKeyEnv = *upstreamKey
		case "client-key-env":
			cfg.ClientKeyEnv = *clientKey
		}
	})
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	handler, err := proxy.New(cfg, logger)
	if err != nil {
		return err
	}
	defer handler.CloseIdleConnections()
	if *check {
		fmt.Fprintln(stdout, "configuration valid")
		return nil
	}
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return errors.New("could not bind listen address")
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.ReadTimeout,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
		ErrorLog:          log.New(io.Discard, "", 0),
		// No WriteTimeout: Responses SSE streams can outlive header timeouts.
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	logger.Info("proxy listening", "address", cfg.Listen, "version", buildinfo.Version)
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.New("HTTP server stopped unexpectedly")
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
		<-served
		return nil
	}
}
