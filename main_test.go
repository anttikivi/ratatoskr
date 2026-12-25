// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runMainEnv makes the test binary behave as the program itself, so that the
// tests can check the exit status.
const runMainEnv = "RATATOSKR_TEST_RUN_MAIN"

const configName = "config.json"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" {
		main()

		return
	}

	m.Run()
}

// newProgram returns a command that runs the program with a valid config that
// listens on the address.
func newProgram(t *testing.T, address string) *exec.Cmd {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, configName)

	err := os.WriteFile(filepath.Join(dir, "message.txt"), []byte("Hello"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, fmt.Appendf(nil, `{
  "httpAddress": %q,
  "logLevel": "error",
  "bodyMaxBytes": 1024,
  "rateLimit": {"perIpPerEndpoint": 5, "window": "1m"},
  "smtp": {"host": "smtp.example.com"},
  "endpoints": {
    "contact": {
      "token": "test-token",
      "allowedOrigins": ["https://example.com"],
      "from": "sender@example.com",
      "to": ["recipient@example.com"],
      "subjectTemplate": "Hello",
      "textTemplate": "message.txt"
    }
  }
}`, address), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// The timeout only stops a program that hangs.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, executable, "-config", path) //nolint:gosec // runs the test binary itself

	cmd.Env = append(os.Environ(), runMainEnv+"=1")

	return cmd
}

// listen returns a listener on a free local port.
func listen(t *testing.T) net.Listener {
	t.Helper()

	var listenConfig net.ListenConfig

	listener, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	return listener
}

func TestProgramFailsIfPortIsTaken(t *testing.T) {
	t.Parallel()

	listener := listen(t)
	defer listener.Close()

	output, err := newProgram(t, listener.Addr().String()).CombinedOutput()

	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 1 {
		t.Errorf("expected exit status 1, got: %v", err)
	}

	// The failure must be logged even with the log level "error".
	if !strings.Contains(string(output), "address already in use") {
		t.Errorf("the failure was not logged: %s", output)
	}
}

func TestProgramFailsIfTemplateIsMissing(t *testing.T) {
	t.Parallel()

	cmd := newProgram(t, "127.0.0.1:1")

	err := os.Remove(filepath.Join(filepath.Dir(cmd.Args[2]), "message.txt"))
	if err != nil {
		t.Fatal(err)
	}

	output, err := cmd.CombinedOutput()

	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 1 {
		t.Errorf("expected exit status 1, got: %v", err)
	}

	for _, want := range []string{`endpoint \"contact\"`, "message.txt"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("expected %q in the output: %s", want, output)
		}
	}
}

func TestProgramExitsCleanlyOnSignal(t *testing.T) {
	t.Parallel()

	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()

			// The config does not allow port 0, so reserve a port and free it.
			listener := listen(t)
			address := listener.Addr().String()

			err := listener.Close()
			if err != nil {
				t.Fatal(err)
			}

			cmd := newProgram(t, address)
			cmd.Args = append(cmd.Args, "-log-level", "info")

			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}

			err = cmd.Start()
			if err != nil {
				t.Fatal(err)
			}

			var output strings.Builder

			lines := bufio.NewScanner(stdout)
			for lines.Scan() {
				output.WriteString(lines.Text() + "\n")

				if strings.Contains(lines.Text(), "listening for HTTP") {
					err = cmd.Process.Signal(sig)
					if err != nil {
						t.Error(err)
					}
				}
			}

			err = cmd.Wait()
			if err != nil {
				t.Errorf("expected exit status 0, got: %v", err)
			}

			if !strings.Contains(output.String(), "shutdown complete") {
				t.Errorf("the shutdown was not logged: %s", &output)
			}
		})
	}
}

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
		{configName},
		{"-config", configName, "oops", "-http-address", ":8080"},
		{"--", "-log-level=debug"},
	} {
		_, _, err := parseFlags(newFlagSet(), args)
		if !errors.Is(err, errUnexpectedArgument) {
			t.Errorf("expected a positional argument error for %q, got: %v", args, err)
		}
	}
}
