// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

package config //nolint:testpackage // exercise configuration validation directly

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testUsername     = "user"
	testAddress      = "127.0.0.1:8080"
	testLoopback     = "127.0.0.1"
	testSMTPKey      = "smtp"
	testEndpointsKey = "endpoints"
	testSMTPHost     = "smtp.example.com"
	testEnv          = "RATATOSKR_TEST_SMTP_PASSWORD"
)

// fullConfig is a complete config file that uses every setting.
const fullConfig = `{
  "httpAddress": "127.0.0.1:8080",
  "trustedProxies": ["127.0.0.1", "::1", "10.0.0.0/8"],
  "logLevel": "debug",
  "bodyMaxBytes": 65536,
  "rateLimit": {"perIpPerEndpoint": 5, "window": "1m"},
  "smtp": {
    "host": "smtp.example.com",
    "heloName": "forms.example.com",
    "port": 587,
    "tlsMode": "starttls",
    "username": "user",
    "passwordEnv": "RATATOSKR_TEST_SMTP_PASSWORD",
    "timeout": "10s"
  },
  "endpoints": {
    "contact": {
      "token": "contact-token",
      "allowedOrigins": [
        "HTTPS://Example.COM:443", "http://localhost:80", "https://127.0.0.1:8443", "http://[::1]:8080"
      ],
      "from": "Example <noreply@example.com>",
      "to": ["info@example.com"],
      "replyToMember": "email",
      "subjectTemplate": "Message from {{ .name }}",
      "textTemplate": "templates/contact.txt",
      "members": {
        "name": {"type": "string", "required": true},
        "email": {"type": "string", "required": true},
        "message": {"type": "string", "required": true},
        "consent": {"type": "bool", "required": true},
        "website": {"type": "string", "honeypot": true}
      }
    },
    "rental": {
      "token": "rental-token",
      "allowedOrigins": ["https://rental.example.com"],
      "from": "noreply@example.com",
      "to": ["rental@example.com"],
      "replyToMember": "email",
      "subjectTemplate": "Rental request",
      "textTemplate": "templates/rental.txt",
      "htmlTemplate": "templates/rental.html",
      "bodyMaxBytes": 131072,
      "rateLimit": {"perIpPerEndpoint": 2, "window": "1m30s"},
      "members": {
        "email": {"type": "string", "required": true},
        "rentalItems": {
          "type": "objects",
          "members": {
            "count": {"type": "int", "required": true},
            "name": {"type": "string", "required": true}
          }
        }
      }
    }
  }
}`

//nolint:exhaustruct_v5 // test fixture uses defaults for unrelated settings
func validConfig() Config {
	return Config{
		HTTPAddress: testAddress, BodyMaxBytes: 1024,
		SMTP:      &SMTP{Host: testSMTPHost},
		RateLimit: RateLimit{PerIPPerEndpoint: 10, Window: 60000000000},
		Endpoints: map[string]Endpoint{
			"notify": {
				Token:           "test-token",
				SubjectTemplate: "Hello", TextTemplate: "message.txt",
				From: "Sender <sender@example.com>", To: []string{"recipient@example.com"},
				AllowedOrigins: []string{"https://example.com"},
			},
		},
	}
}

// writeConfig writes a config file with the given contents and returns its
// path.
func writeConfig(t *testing.T, data string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.json")

	err := os.WriteFile(path, []byte(data), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

// loadWith loads a valid config with the given top-level setting replaced. The
// value is raw JSON, and the setting is removed if the value is empty.
func loadWith(t *testing.T, key, value string, overrides Overrides) (*Config, error) {
	t.Helper()

	raw := map[string]jsontext.Value{
		"httpAddress":  jsontext.Value(`"127.0.0.1:8080"`),
		"bodyMaxBytes": jsontext.Value(`1024`),
		"rateLimit":    jsontext.Value(`{"perIpPerEndpoint": 10, "window": "1m"}`),
		testSMTPKey:    jsontext.Value(`{"host": "smtp.example.com"}`),
		testEndpointsKey: jsontext.Value(`{"notify": {
			"token": "test-token",
			"subjectTemplate": "Hello",
			"textTemplate": "message.txt",
			"from": "sender@example.com",
			"to": ["recipient@example.com"],
			"allowedOrigins": ["https://example.com"]
		}}`),
	}

	raw[key] = jsontext.Value(value)
	if value == "" {
		delete(raw, key)
	}

	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}

	return Load(writeConfig(t, string(data)), overrides)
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

func TestSMTPHost(t *testing.T) {
	t.Parallel()

	for host, valid := range map[string]bool{
		testSMTPHost:                    true,
		"localhost":                     true,
		testLoopback:                    true,
		"2001:db8::1":                   true,
		"smtp://example.com":            false,
		"smtp.example.com:587":          false,
		"[2001:db8::1]:465":             false,
		"h ost":                         false,
		" smtp.example.com":             false,
		"localhost\n":                   false,
		"256.0.0.1":                     false,
		strings.Repeat("a", 64):         false,
		strings.Repeat("a.", 127) + "b": false,
	} {
		cfg := validConfig()
		cfg.SMTP.Host = host

		err := cfg.validate()
		if (err == nil) != valid || (err != nil && !errors.Is(err, errSMTP)) {
			t.Errorf("SMTP host %q: valid = %t, got error: %v", host, valid, err)
		}
	}
}

func TestSMTPHeloName(t *testing.T) {
	t.Parallel()

	for name, valid := range map[string]bool{
		"":                               true,
		"forms.example.com":              true,
		"localhost":                      true,
		" ":                              false,
		"forms example.com":              false,
		"forms.example.com\r\nMAIL FROM": false,
		"forms.example.com:25":           false,
		"forms.example.com.":             false,
		"lähetys.example.com":            false,
		testLoopback:                     false,
		"[127.0.0.1]":                    false,
	} {
		cfg := validConfig()
		cfg.SMTP.HeloName = name

		err := cfg.validate()
		if (err == nil) != valid || (err != nil && !errors.Is(err, errSMTP)) {
			t.Errorf("HELO name %q: valid = %t, got error: %v", name, valid, err)
		}
	}
}

func TestEndpointToken(t *testing.T) {
	t.Parallel()

	for token, valid := range map[string]bool{
		"abc-123==": true,
		"abc def":   true,
		" abc":      false,
		"abc ":      false,
		"\tabc":     false,
		"abc\t":     false,
		"abc\rdef":  false,
		"abc\ndef":  false,
		"abc\x00":   false,
		"abc\x1f":   false,
		"abc\x7f":   false,
		"abc\tdef":  false,
		"abcé":      false,
		"abc\u00a0": false,
	} {
		cfg := validConfig()
		ep := cfg.Endpoints["notify"]
		ep.Token = token
		cfg.Endpoints["notify"] = ep

		err := cfg.validate()
		if (err == nil) != valid || (err != nil && !errors.Is(err, errEndpoint)) {
			t.Errorf("token %q: valid = %t, got error: %v", token, valid, err)
		}
	}
}

func TestInvalidOrigins(t *testing.T) {
	t.Parallel()

	for _, origin := range []string{
		"https://:443", "https://example.com:65536", "https://example.com:", "https://example.com:0",
		"https://example.com?", "https://example.com#", "https://example.com?q", "https://example.com#f",
		"https://example.com/", "https://user@example.com", "ftp://example.com",
		"https://*.example.com", "https://example..com", "https://[example.com]", "https://[fe80::1%25en0]",
	} {
		cfg := validConfig()
		ep := cfg.Endpoints["notify"]
		ep.AllowedOrigins = append(ep.AllowedOrigins, origin)
		cfg.Endpoints["notify"] = ep

		err := cfg.validate()
		if !errors.Is(err, errEndpoint) {
			t.Errorf("expected an endpoint error for origin %q, got: %v", origin, err)
		}
	}
}

func TestInvalidMailConfiguration(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*Config){
		"missing endpoints":   func(c *Config) { c.Endpoints = nil },
		"empty endpoints":     func(c *Config) { c.Endpoints = map[string]Endpoint{} },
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
		"missing token": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.Token = ""
			c.Endpoints["notify"] = ep
		},
		"blank token": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.Token = " "
			c.Endpoints["notify"] = ep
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
		"missing origins": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.AllowedOrigins = nil
			c.Endpoints["notify"] = ep
		},
		"empty origins": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.AllowedOrigins = []string{}
			c.Endpoints["notify"] = ep
		},
		"wildcard origin": func(c *Config) {
			ep := c.Endpoints["notify"]
			ep.AllowedOrigins = []string{"*"}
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
	raw["smtp"] = map[string]any{"host": testSMTPHost, "timeout": "5s"}

	data, err = json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "config.json")

	err = os.WriteFile(path, data, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	var overrides Overrides

	loaded, err := Load(path, overrides)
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

	_, err = Load(path, overrides)
	if err == nil {
		t.Fatal("accepted trailing JSON")
	}
}

func TestLoadFullConfig(t *testing.T) {
	t.Setenv(testEnv, "hunter2")

	var overrides Overrides

	cfg, err := Load(writeConfig(t, fullConfig), overrides)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.SMTP.Password != "hunter2" {
		t.Error("password was not resolved from the environment")
	}

	if cfg.SMTP.HeloName != "forms.example.com" {
		t.Errorf("unexpected HELO name: %q", cfg.SMTP.HeloName)
	}

	if cfg.LogLevel != slog.LevelDebug {
		t.Errorf("unexpected log level: %v", cfg.LogLevel)
	}

	if time.Duration(cfg.RateLimit.Window) != time.Minute || time.Duration(cfg.SMTP.Timeout) != 10*time.Second {
		t.Errorf("unexpected durations: %v, %v", cfg.RateLimit.Window, cfg.SMTP.Timeout)
	}

	want := []string{"https://example.com", "http://localhost", "https://127.0.0.1:8443", "http://[::1]:8080"}
	if got := cfg.Endpoints["contact"].AllowedOrigins; !slices.Equal(got, want) {
		t.Errorf("got origins %q, want %q", got, want)
	}

	rental := cfg.Endpoints["rental"]
	if time.Duration(rental.RateLimit.Window) != 90*time.Second {
		t.Errorf("unexpected endpoint window: %v", rental.RateLimit.Window)
	}

	items := rental.Members["rentalItems"]
	if items.Type != MemberTypeObjects || items.Members["count"].Type != MemberTypeInt ||
		items.Members["name"].Type != MemberTypeString {
		t.Errorf("unexpected rentalItems: %#v", items)
	}
}

func TestLoadInvalidJSON(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct{ data, want string }{
		"empty file":         {"", "unexpected EOF"},
		"not an object":      {`[]`, "JSON array"},
		"trailing value":     {`{} {}`, "after top-level value"},
		"unknown name":       {`{"unknown": 1}`, `"unknown"`},
		"wrong case":         {`{"HTTPAddress": ":8080"}`, `"HTTPAddress"`},
		"duplicate name":     {`{"httpAddress": ":8080", "httpAddress": ":9090"}`, "duplicate"},
		"duplicate endpoint": {`{"endpoints": {"notify": {}, "notify": {}}}`, "duplicate"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var overrides Overrides

			_, err := Load(writeConfig(t, test.data), overrides)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected an error containing %q, got: %v", test.want, err)
			}
		})
	}
}

func TestLoadInvalidDuration(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ value, want string }{
		"empty string":   {`""`, `invalid duration ""`},
		"missing unit":   {`"60"`, `invalid duration "60"`},
		"not a duration": {`"soon"`, `invalid duration "soon"`},
		"number":         {`60`, "/rateLimit/window"},
		"object":         {`{}`, "/rateLimit/window"},
		"zero":           {`"0s"`, "greater than zero"},
		"negative":       {`"-1m"`, "greater than zero"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var overrides Overrides

			_, err := loadWith(t, "rateLimit", `{"perIpPerEndpoint": 10, "window": `+test.value+`}`, overrides)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected an error containing %q, got: %v", test.want, err)
			}
		})
	}
}

func TestMembers(t *testing.T) {
	t.Parallel()

	const nested = `{"count": {"type": "int", "required": true}, "name": {"type": "string"}, "new": {"type": "bool"}}`

	const objects = `{"items": {"type": "objects", "members": ` + nested + `}}`

	tests := map[string]struct {
		members string
		replyTo string
		valid   bool
	}{
		"objects": {objects, "", true},
		"required objects": {
			`{"items": {"type": "objects", "required": true, "members": ` + nested + `}}`, "", true,
		},
		"string replyTo":          {`{"email": {"type": "string"}}`, "email", true},
		"objects without members": {`{"items": {"type": "objects"}}`, "", false},
		"objects, empty members":  {`{"items": {"type": "objects", "members": {}}}`, "", false},
		"objects as honeypot": {
			`{"items": {"type": "objects", "honeypot": true, "members": ` + nested + `}}`, "", false,
		},
		"members on string":       {`{"name": {"type": "string", "members": ` + nested + `}}`, "", false},
		"members on int":          {`{"name": {"type": "int", "members": ` + nested + `}}`, "", false},
		"members on bool":         {`{"name": {"type": "bool", "members": ` + nested + `}}`, "", false},
		"empty members on string": {`{"name": {"type": "string", "members": {}}}`, "", false},
		"nested objects": {
			`{"b": {"type": "objects", "members": {"a": {"type": "objects", "members": ` + nested + `}}}}`, "", false,
		},
		"nested members on string": {
			`{"b": {"type": "objects", "members": {"a": {"type": "string", "members": ` + nested + `}}}}`, "", false,
		},
		"nested honeypot": {
			`{"items": {"type": "objects", "members": {"a": {"type": "string", "honeypot": true}}}}`, "", false,
		},
		"nested missing type": {`{"items": {"type": "objects", "members": {"a": {}}}}`, "", false},
		"nested empty name":   {`{"items": {"type": "objects", "members": {"": {"type": "string"}}}}`, "", false},
		"unknown type":        {`{"name": {"type": "float"}}`, "", false},
		"objects replyTo":     {objects, "items", false},
		"nested replyTo":      {objects, "name", false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var overrides Overrides

			_, err := loadWith(t, testEndpointsKey, `{"notify": {
				"token": "test-token",
				"subjectTemplate": "Hello",
				"textTemplate": "message.txt",
				"from": "sender@example.com",
				"to": ["recipient@example.com"],
				"allowedOrigins": ["https://example.com"],
				"replyToMember": "`+test.replyTo+`",
				"members": `+test.members+`
			}}`, overrides)
			if test.valid && err != nil {
				t.Fatal(err)
			}

			if !test.valid && !errors.Is(err, errEndpoint) {
				t.Fatalf("expected an endpoint error, got: %v", err)
			}
		})
	}
}

func TestLoadHTTPAddress(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ file, override, want string }{
		"file":                 {`"127.0.0.1:8080"`, "", testAddress},
		"override":             {`"127.0.0.1:80"`, ":9090", ":9090"},
		"override only":        {"", "localhost:9090", "localhost:9090"},
		"override of invalid":  {`"invalid"`, "[::1]:9090", "[::1]:9090"},
		"missing":              {"", "", ""},
		"empty":                {`""`, "", ""},
		"invalid override":     {`"127.0.0.1:8080"`, "invalid", ""},
		"invalid file":         {`"invalid"`, "", ""},
		"missing port in file": {`"127.0.0.1:"`, "", ""},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := loadWith(t, "httpAddress", test.file, Overrides{HTTPAddress: test.override, LogLevel: nil})
			if test.want == "" {
				if !errors.Is(err, ErrHTTPAddress) {
					t.Fatalf("expected ErrHTTPAddress, got: %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if cfg.HTTPAddress != test.want {
				t.Fatalf("got %q, want %q", cfg.HTTPAddress, test.want)
			}
		})
	}
}

func TestValidateHTTPAddress(t *testing.T) {
	t.Parallel()

	for address, valid := range map[string]bool{
		":8080":                 true,
		"0.0.0.0:80":            true,
		"[::]:65535":            true,
		"[fe80::1%en0]:8080":    true,
		"web-1.example.com:80":  true,
		"":                      false,
		"8080":                  false,
		":0":                    false,
		":65536":                false,
		":-1":                   false,
		":http":                 false,
		"::1:8080":              false,
		"256.0.0.1:8080":        false,
		"*:8080":                false,
		"local host:8080":       false,
		"-host:8080":            false,
		"example..com:8080":     false,
		"http://localhost:8080": false,
	} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()

			err := validateHTTPAddress(address)
			if (err == nil) != valid {
				t.Fatalf("valid = %t, got error: %v", valid, err)
			}
		})
	}
}

func TestTrustedProxies(t *testing.T) {
	t.Parallel()

	var overrides Overrides

	cfg, err := loadWith(t, "trustedProxies", `["127.0.0.1", "::1", "10.0.0.0/8", "2001:db8::/32"]`, overrides)
	if err != nil {
		t.Fatal(err)
	}

	for address, want := range map[string]bool{
		testLoopback:       true,
		"::ffff:127.0.0.1": true,
		"127.0.0.2":        false,
		"::1":              true,
		"10.20.30.40":      true,
		"11.0.0.1":         false,
		"2001:db8::1":      true,
		"2001:db9::1":      false,
	} {
		if got := cfg.TrustedProxies.Contains(netip.MustParseAddr(address)); got != want {
			t.Errorf("Contains(%s) = %t, want %t", address, got, want)
		}
	}
}

func TestEmptyTrustedProxies(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{"missing": "", "null": "null", "empty": "[]"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var overrides Overrides

			cfg, err := loadWith(t, "trustedProxies", value, overrides)
			if err != nil {
				t.Fatal(err)
			}

			for _, address := range []string{testLoopback, "::1"} {
				if cfg.TrustedProxies.Contains(netip.MustParseAddr(address)) {
					t.Errorf("%s is trusted without configuration", address)
				}
			}
		})
	}
}

func TestInvalidTrustedProxies(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{
		"hostname":          `["localhost"]`,
		"empty entry":       `[""]`,
		"with port":         `["127.0.0.1:80"]`,
		"prefix too long":   `["10.0.0.0/33"]`,
		"host bits set":     `["10.0.0.1/8"]`,
		"zone":              `["fe80::1%en0"]`,
		"mapped address":    `["::ffff:127.0.0.1"]`,
		"mapped range":      `["::ffff:10.0.0.0/104"]`,
		"second is invalid": `["127.0.0.1", "invalid"]`,
		"not an array":      `"127.0.0.1"`,
		"not strings":       `[1]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var overrides Overrides

			_, err := loadWith(t, "trustedProxies", value, overrides)
			if !errors.Is(err, errTrustedProxies) {
				t.Fatalf("expected a trustedProxies error, got: %v", err)
			}
		})
	}
}

func TestLoadLogLevel(t *testing.T) {
	t.Parallel()

	info, warn := slog.LevelInfo, slog.LevelWarn

	tests := map[string]struct {
		override *slog.Level
		file     string
		want     slog.Level
	}{
		"default":          {nil, "", slog.LevelInfo},
		"file":             {nil, `"error"`, slog.LevelError},
		"override":         {&warn, `"error"`, slog.LevelWarn},
		"override to info": {&info, `"debug"`, slog.LevelInfo},
		"override only":    {&warn, "", slog.LevelWarn},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := loadWith(t, "logLevel", test.file, Overrides{LogLevel: test.override, HTTPAddress: ""})
			if err != nil {
				t.Fatal(err)
			}

			if cfg.LogLevel != test.want {
				t.Fatalf("got %v, want %v", cfg.LogLevel, test.want)
			}
		})
	}

	var overrides Overrides

	_, err := loadWith(t, "logLevel", `"loud"`, overrides)
	if err == nil || !strings.Contains(err.Error(), "loud") {
		t.Fatalf("expected an error naming the invalid level, got: %v", err)
	}
}

func TestMissingPasswordEnv(t *testing.T) {
	check := func(t *testing.T) {
		t.Helper()

		var overrides Overrides

		_, err := loadWith(t, testSMTPKey, `{"host": "h", "username": "user", "passwordEnv": "`+testEnv+`"}`, overrides)
		if !errors.Is(err, errSMTP) || !strings.Contains(err.Error(), testEnv) {
			t.Fatalf("expected an SMTP error naming the variable, got: %v", err)
		}
	}

	t.Run("empty", func(t *testing.T) {
		t.Setenv(testEnv, "")
		check(t)
	})
	t.Run("unset", func(t *testing.T) {
		// Setenv restores the original state of the variable after the test.
		t.Setenv(testEnv, "")

		err := os.Unsetenv(testEnv)
		if err != nil {
			t.Fatal(err)
		}

		check(t)
	})
}

func TestSyntaxErrorsDoNotContainSecrets(t *testing.T) {
	t.Parallel()

	const passwordPath = "/smtp/password"

	for _, test := range []struct{ path, data string }{
		{passwordPath, `{"smtp": {"password": "\ud80031337"}}`},
		{"/endpoints/notify/token", `{"endpoints": {"notify": {"token": "\ud80031337"}}}`},
		{passwordPath, `{"smtp": {"password": ["\ud80031337"]}}`},
		{passwordPath, `{"smtp": {"password": {"31337": {"password": "\q"}}}}`},
		{"/endpoints/notify/token", `{"endpoints": {"notify": {"token": {"31337": "\q"}}}}`},
		{"/endpoints/token/token", `{"endpoints": {"token": {"token": ["\ud80031337"]}}}`},
	} {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()

			var overrides Overrides

			_, err := Load(writeConfig(t, test.data), overrides)
			if err == nil || !strings.Contains(err.Error(), `"`+test.path+`"`) {
				t.Fatalf("expected an error naming %q, got: %v", test.path, err)
			}

			if strings.Contains(err.Error(), "313") {
				t.Fatalf("error contains a part of the secret: %v", err)
			}
		})
	}
}

//nolint:paralleltest // subtests cannot be parallel after setting an environment variable
func TestErrorsDoNotContainSecrets(t *testing.T) {
	const secret = "31337"

	t.Setenv(testEnv, secret)

	for name, test := range map[string]struct{ key, value string }{
		"conflicting passwords": {
			testSMTPKey, `{"host": "h", "username": "user", "password": "31337", "passwordEnv": "` + testEnv + `"}`,
		},
		"missing username": {testSMTPKey, `{"host": "h", "password": "31337"}`},
		"unencrypted password from environment": {
			testSMTPKey, `{"host": "h", "username": "user", "tlsMode": "none", "passwordEnv": "` + testEnv + `"}`,
		},
		"password of wrong type": {testSMTPKey, `{"host": "h", "username": "user", "password": 31337}`},
		"token of wrong type":    {testEndpointsKey, `{"notify": {"token": 31337}}`},
		"invalid endpoint":       {testEndpointsKey, `{"notify": {"token": "31337"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			var overrides Overrides

			_, err := loadWith(t, test.key, test.value, overrides)
			if err == nil {
				t.Fatal("accepted invalid config")
			}

			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error contains the secret: %v", err)
			}
		})
	}
}
