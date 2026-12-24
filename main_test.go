// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"flag"
	"io"
	"log/slog"
	"testing"
)

func newFlagSet() *flag.FlagSet {
	flags := flag.NewFlagSet("ratatoskr", flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	return flags
}

func TestParseFlags(t *testing.T) {
	t.Parallel()

	path, overrides, err := parseFlags(
		newFlagSet(),
		[]string{"-config", "test.json", "-http-address", ":9090", "-log-level", "info"},
	)
	if err != nil {
		t.Fatal(err)
	}

	if path != "test.json" || overrides.HTTPAddress != ":9090" {
		t.Errorf("unexpected values: path %q, overrides %+v", path, overrides)
	}

	if overrides.LogLevel == nil || *overrides.LogLevel != slog.LevelInfo {
		t.Errorf("unexpected log level: %v", overrides.LogLevel)
	}
}

func TestParseFlagsDefaults(t *testing.T) {
	t.Parallel()

	path, overrides, err := parseFlags(newFlagSet(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if path != "/etc/ratatoskr.json" || overrides.HTTPAddress != "" || overrides.LogLevel != nil {
		t.Errorf("unexpected defaults: path %q, overrides %+v", path, overrides)
	}
}

func TestParseFlagsInvalidLogLevel(t *testing.T) {
	t.Parallel()

	for _, level := range []string{"", "loud"} {
		_, _, err := parseFlags(newFlagSet(), []string{"-log-level", level})
		if err == nil {
			t.Errorf("accepted invalid log level %q", level)
		}
	}
}

func TestParseFlagsRejectsPositionalArguments(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"config.json"},
		{"-config", "config.json", "oops", "-http-address", ":8080"},
		{"--", "-log-level=debug"},
	} {
		_, _, err := parseFlags(newFlagSet(), args)
		if !errors.Is(err, errUnexpectedArgument) {
			t.Errorf("expected a positional argument error for %q, got: %v", args, err)
		}
	}
}
