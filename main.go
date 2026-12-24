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
	"time"

	"github.com/anttikivi/ratatoskr/internal/config"
	"github.com/anttikivi/ratatoskr/internal/server"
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

	slog.SetDefault(
		slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ //nolint:exhaustruct_v5 // use defaults
			AddSource: false,
			Level:     cfg.LogLevel,
		})),
	)

	srv, err := server.New(cfg)
	if err != nil {
		log.Fatal(err)
	}

	errCh := make(chan error, 1)

	go func() {
		slog.InfoContext(ctx, "running the server")

		errCh <- srv.Run()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		slog.InfoContext(ctx, "signal received", "signal", sig.String())
	case err = <-errCh:
		slog.ErrorContext(ctx, "server runner returned error", "error", err.Error())
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	err = srv.Shutdown(ctx)
	if err != nil {
		log.Fatal(err)
	}

	slog.InfoContext(ctx, "shutdown complete")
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
