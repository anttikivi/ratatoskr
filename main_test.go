// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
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
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runMainEnv makes the test binary behave as the program itself, so that the
// tests can check the exit status.
const runMainEnv = "RATATOSKR_TEST_RUN_MAIN"

const (
	configName   = "config.json"
	templateName = "message.txt"
	// invalidTemplateName is a template that uses the unknown member "missing".
	invalidTemplateName = "invalid.txt"
	testPassword        = "test-secret"
)

// testConfig is the format of a valid config that listens on the given address.
const testConfig = `{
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
}`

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

	return newCommand(t, "-config", writeConfig(t, fmt.Sprintf(testConfig, address)))
}

// writeConfig writes the config to a new directory, with a valid template and
// one that uses an unknown member, and returns its path.
func writeConfig(t *testing.T, config string) string {
	t.Helper()

	dir := t.TempDir()

	for name, content := range map[string]string{
		configName:          config,
		templateName:        "Hello",
		invalidTemplateName: "{{.missing}}",
	} {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	return filepath.Join(dir, configName)
}

// newCommand returns a command that runs the program with the arguments.
func newCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// The timeout only stops a program that hangs.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, executable, args...) //nolint:gosec // runs the test binary itself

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

	err := os.Remove(filepath.Join(filepath.Dir(cmd.Args[2]), templateName))
	if err != nil {
		t.Fatal(err)
	}

	output, err := cmd.CombinedOutput()

	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() != 1 {
		t.Errorf("expected exit status 1, got: %v", err)
	}

	for _, want := range []string{`endpoint \"contact\"`, templateName} {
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

// checkCommand runs a command that is expected to finish by itself. If wantErr
// is empty, the command must succeed and print one line to the standard output.
// Otherwise, it must fail and print only an error that contains wantErr.
func checkCommand(t *testing.T, cmd *exec.Cmd, wantErr string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	if strings.Contains(stdout.String()+stderr.String(), testPassword) {
		t.Errorf("the output contains the password: %s%s", &stdout, &stderr)
	}

	if wantErr == "" {
		if err != nil {
			t.Errorf("expected exit status 0, got: %v", err)
		}

		if stdout.String() != "the config and the templates are valid\n" || stderr.Len() != 0 {
			t.Errorf("unexpected output %q and error output %q", &stdout, &stderr)
		}

		return
	}

	// The status is negative if the program was still running at the timeout.
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exitErr.ExitCode() <= 0 {
		t.Errorf("expected a nonzero exit status, got: %v", err)
	}

	if stdout.Len() != 0 || !strings.Contains(stderr.String(), wantErr) {
		t.Errorf("expected only an error with %q, got output %q and error output %q", wantErr, &stdout, &stderr)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()

	const (
		configFlag   = "-config"
		host         = `"host": "smtp.example.com"`
		addressFlag  = "-http-address"
		logLevelFlag = "-log-level"
	)

	listener := listen(t)
	t.Cleanup(func() {
		_ = listener.Close()
	})

	// Each test replaces a part of the valid config and adds arguments. It is
	// expected to succeed if there is no wanted error.
	tests := map[string]struct {
		oldConfig string
		newConfig string
		wantErr   string
		args      []string
	}{
		"valid":         {"", "", "", nil},
		"occupied port": {"", "", "", []string{addressFlag, listener.Addr().String()}},
		"address only in flags": {
			`"httpAddress": "127.0.0.1:1",`, "", "", []string{addressFlag, ":8080", logLevelFlag, "debug"},
		},
		"password variable": {host, host + `, "username": "user", "passwordEnv": "TEST_PASSWORD"`, "", nil},
		"missing password variable": {
			host, host + `, "username": "user", "passwordEnv": "TEST_MISSING"`, "TEST_MISSING", nil,
		},
		"password without username": {
			host, host + `, "password": "` + testPassword + `"`, "invalid SMTP configuration", nil,
		},
		"invalid config": {
			`"bodyMaxBytes": 1024`, `"bodyMaxBytes": 0`, "bodyMaxBytes must be positive", nil,
		},
		"missing template": {templateName, "other.txt", "other.txt", nil},
		"unknown member":   {templateName, invalidTemplateName, `no entry for key "missing"`, nil},
		// A start would not log the error with this level.
		"high log level": {
			templateName, invalidTemplateName, `no entry for key "missing"`, []string{logLevelFlag, "error+4"},
		},
		"invalid address":  {"", "", "invalid HTTP address", []string{addressFlag, "localhost"}},
		"invalid level":    {"", "", "failed to parse the log level", []string{logLevelFlag, "loud"}},
		"unknown flag":     {"", "", "flag provided but not defined: -oops", []string{"-oops"}},
		"extra argument":   {"", "", `unexpected positional argument: "oops"`, []string{"oops"}},
		"repeated command": {"", "", `unexpected positional argument: "check"`, []string{commandCheck}},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			config := strings.Replace(fmt.Sprintf(testConfig, "127.0.0.1:1"), test.oldConfig, test.newConfig, 1)
			cmd := newCommand(t, append([]string{commandCheck, configFlag, writeConfig(t, config)}, test.args...)...)
			cmd.Env = append(cmd.Env, "TEST_PASSWORD="+testPassword)

			checkCommand(t, cmd, test.wantErr)
		})
	}
}

func TestUnknownCommand(t *testing.T) {
	t.Parallel()

	for _, command := range []string{"chekc", "", "Check"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			// The config is valid, so that a server would start.
			listener := listen(t)
			address := listener.Addr().String()

			err := listener.Close()
			if err != nil {
				t.Fatal(err)
			}

			cmd := newProgram(t, address)
			cmd.Args = slices.Insert(cmd.Args, 1, command)

			checkCommand(t, cmd, fmt.Sprintf("unknown command: %q", command))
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

	if path != "/etc/ratatoskr/config.json" || overrides.HTTPAddress != "" || overrides.LogLevel != nil {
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
