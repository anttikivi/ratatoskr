// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package config //nolint:testpackage // exercise configuration validation directly

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const testUsername = "user"

//nolint:exhaustruct_v5 // test fixture uses defaults for unrelated settings
func validConfig() Config {
	return Config{
		HTTPAddress: "127.0.0.1:8080", BodyMaxBytes: 1024,
		SMTP:      &SMTP{Host: "smtp.example.com"},
		RateLimit: RateLimit{PerIPPerEndpoint: 10, Window: 60000000000},
		Endpoints: map[string]Endpoint{
			"notify": {
				SubjectTemplate: "Hello", TextTemplate: "message.txt",
				From: "Sender <sender@example.com>", To: []string{"recipient@example.com"},
			},
		},
	}
}

func TestSMTPDefaults(t *testing.T) {
	t.Parallel()

	cfg := validConfig()

	err := cfg.validate()
	if err != nil {
		t.Fatal(err)
	}

	if cfg.SMTP.TLSMode != "starttls" || cfg.SMTP.Port != 587 || cfg.SMTP.Timeout <= 0 {
		t.Fatalf("unexpected defaults: %#v", cfg.SMTP)
	}
}

func TestInvalidMailConfiguration(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*Config){
		"missing SMTP":        func(c *Config) { c.SMTP = nil },
		"missing host":        func(c *Config) { c.SMTP.Host = "" },
		"invalid TLS":         func(c *Config) { c.SMTP.TLSMode = "optional" },
		"invalid port":        func(c *Config) { c.SMTP.Port = -1 },
		"negative timeout":    func(c *Config) { c.SMTP.Timeout = -1 },
		"partial credentials": func(c *Config) { c.SMTP.Username = testUsername },
		"conflicting credentials": func(c *Config) {
			c.SMTP.Username, c.SMTP.Password, c.SMTP.PasswordEnv = testUsername, "secret", "SECRET"
		},
		"unencrypted credentials": func(c *Config) {
			c.SMTP.TLSMode, c.SMTP.Username, c.SMTP.Password = "none", testUsername, "secret"
		},
		"missing sender": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.From = ""
			c.Endpoints["notify"] = ep
		},
		"missing recipients": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.To = nil
			c.Endpoints["notify"] = ep
		},
		"header injection": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.From = "sender@example.com\r\nBcc: victim@example.com"
			c.Endpoints["notify"] = ep
		},
		"missing body": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.TextTemplate = ""
			c.Endpoints["notify"] = ep
		},
		"invalid reply member": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.ReplyToMember = "absent"
			c.Endpoints["notify"] = ep
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := validConfig()
			change(&cfg)

			err := cfg.validate()
			if err == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
}

func TestLoadResolvesTemplatePaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := validConfig()

	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Duration is represented as a string in configuration files.
	var raw map[string]any

	err = json.Unmarshal(data, &raw)
	if err != nil {
		t.Fatal(err)
	}

	raw["rateLimit"] = map[string]any{"perIpPerEndpoint": 10, "window": "1m"}
	raw["smtp"] = map[string]any{"host": "smtp.example.com", "timeout": "5s"}

	data, err = json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "config.json")

	err = os.WriteFile(path, data, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if loaded.Endpoints["notify"].TextTemplate != filepath.Join(dir, "message.txt") {
		t.Fatal("template path was not resolved relative to the config")
	}

	err = os.WriteFile(path, append(data, []byte(" {}")...), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, err = Load(path)
	if err == nil {
		t.Fatal("accepted trailing JSON")
	}
}
