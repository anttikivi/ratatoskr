// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

/*
 * Ratatoskr is a request-to-action backend for static websites for sending data
 * as emails via SMTP.
 */
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/mailer"
	"github.com/anttikivi/ratatoskr/internal/server"
	"github.com/anttikivi/ratatoskr/internal/submission"
	"github.com/anttikivi/ratatoskr/internal/version"
)

var errUnexpectedArgument = errors.New("unexpected positional argument")

func main() {
	ctx := context.Background()

	if len(os.Args) > 1 {
		if os.Args[1] == "version" {
			_, err := fmt.Fprintf(os.Stdout, "ratatoskr version %s\n", version.Version)
			if err != nil {
				log.Fatal(err)
			}

			return
		}
	}

	path, overrides, err := parseFlags(flag.CommandLine, os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}

	cfg, err := config.Load(path, overrides)
	if err != nil {
		log.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ //nolint:exhaustruct_v5 // use defaults
		AddSource: false,
		Level:     cfg.LogLevel,
	}))
	slog.SetDefault(logger)

	srv, err := newServer(cfg, logger)
	if err != nil {
		slog.ErrorContext(ctx, "failed to start", "error", err)
		os.Exit(1)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	err = run(ctx, srv, sigCh)
	if err != nil {
		os.Exit(1)
	}
}

// newServer creates the server with everything that it needs for handling the
// submissions.
func newServer(cfg *config.Config, logger *slog.Logger) (*server.Server, error) {
	sender, err := mailer.New(cfg.SMTP)
	if err != nil {
		return nil, fmt.Errorf("failed to create the mailer: %w", err)
	}

	submitter, err := submission.New(cfg, sender, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to load the templates: %w", err)
	}

	return server.New(cfg, submitter, logger), nil
}

// run runs the server until it fails or a signal is received and then shuts it
// down. It logs and returns an error only if the server failed, not if requests
// were still in progress when the shutdown timed out.
func run(ctx context.Context, srv *server.Server, sigCh <-chan os.Signal) error {
	errCh := make(chan error, 1)

	go func() {
		errCh <- srv.Run(ctx)
	}()

	var runErr error

	select {
	case sig := <-sigCh:
		slog.InfoContext(ctx, "signal received", "signal", sig.String())
	case runErr = <-errCh:
		if runErr != nil {
			slog.ErrorContext(ctx, "server failed", "error", runErr)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(ctx, srv.ShutdownTimeout())
	defer cancel()

	err := srv.Shutdown(shutdownCtx)
	if err != nil {
		slog.ErrorContext(ctx, "shutdown incomplete", "error", err)
	} else {
		slog.InfoContext(ctx, "shutdown complete")
	}

	return runErr
}

// parseFlags defines the command-line flags in the given flag set and parses
// them from args. It returns the path to the config file and the settings that
// override the values from the file.
func parseFlags(flags *flag.FlagSet, args []string) (string, config.Overrides, error) {
	var overrides config.Overrides

	path := flags.String("config", "/etc/ratatoskr.json", "path to the config file")

	flags.StringVar(
		&overrides.HTTPAddress,
		"http-address",
		"",
		"listen to HTTP on the given `address`, overrides the config file",
	)
	flags.Func(
		"log-level",
		"minimum `level` of log messages: debug, info, warn, or error, overrides the config file",
		func(value string) error {
			var level slog.Level

			err := level.UnmarshalText([]byte(value))
			if err != nil {
				return fmt.Errorf("failed to parse the log level: %w", err)
			}

			overrides.LogLevel = &level

			return nil
		},
	)

	err := flags.Parse(args)
	if err != nil {
		return "", config.Overrides{}, fmt.Errorf("failed to parse the command-line flags: %w", err)
	}

	if flags.NArg() != 0 {
		return "", config.Overrides{}, fmt.Errorf("%w: %q", errUnexpectedArgument, flags.Arg(0))
	}

	return *path, overrides, nil
}
