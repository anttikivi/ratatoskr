// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package config defines the Ratatoskr configuration and its related utilities.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Allowed types for the endpoint payload members.
const (
	MemberTypeBool   MemberType = "bool"
	MemberTypeInt    MemberType = "int"
	MemberTypeString MemberType = "string"
)

var (
	// ErrHTTPAddress marks invalid HTTP address found in the config file.
	ErrHTTPAddress = errors.New("invalid HTTP address")
	errConfig      = errors.New("invalid config")
	errEndpoint    = errors.New("invalid endpoint configuration")
	errRateLimit   = errors.New("invalid rate limit")
	errSMTP        = errors.New("invalid SMTP configuration")
)

// A Duration represents the elapsed time between two instants as a
// time.Duration. It can also be unmarshaled from JSON.
type Duration time.Duration

// A MemberType is the JSON type allowed to be in a EndpointMember in a payload.
type MemberType string

// Config is the in-memory representation of the program configuration from
// the configuration file and from the command-line.
type Config struct {
	// Endpoints contains the endpoint configurations of this server. The keys
	// of the map are the names of the endpoints. They must be valid for use in
	// the server's paths.
	Endpoints map[string]Endpoint `json:"endpoints"`
	SMTP      *SMTP               `json:"smtp"`
	// HTTPAddress is the address that the HTTP server should be bound to. It
	// should include the host and the port to listen to.
	HTTPAddress string `json:"httpAddress"`
	// RateLimit is the global rate limit for all endpoints.
	RateLimit    RateLimit `json:"rateLimit"`
	BodyMaxBytes int64     `json:"bodyMaxBytes"`
}

// SMTP contains the global SMTP configuration for the server to use.
type SMTP struct {
	Host        string   `json:"host"`
	Username    string   `json:"username"`
	Password    string   `json:"password"`
	PasswordEnv string   `json:"passwordEnv"`
	TLSMode     string   `json:"tlsMode"`
	Timeout     Duration `json:"timeout"`
	Port        int      `json:"port"`
}

// Endpoint is the configuration of a single endpoint on the server receiving
// requests.
type Endpoint struct {
	// Token is the value in header X-Ratatoskr-Token header that must be
	// matching.
	Token string `json:"token"`
	// SubjectTemplate is a Go text template string that is used to create the
	// subject line of the emails from this endpoint.
	SubjectTemplate string `json:"subjectTemplate"`
	// HTMLTemplate is the path to the file containing the HTML Go template for
	// the emails that this endpoint will send.
	HTMLTemplate string `json:"htmlTemplate"`
	// TextTemplate is the path to the file containing the text Go template for
	// the emails that this endpoint will send.
	TextTemplate string   `json:"textTemplate"`
	From         string   `json:"from"`
	To           []string `json:"to"`
	// ReplyToMember optionally names a string member containing a Reply-To
	// address.
	ReplyToMember string `json:"replyToMember"`
	// RateLimit is the optional rate limit configuration for this endpoint.
	RateLimit *RateLimit `json:"rateLimit"`
	// BodyMaxBytes is the optional maximum bytes for request body.
	BodyMaxBytes *int64 `json:"bodyMaxBytes"`
	// Members contains the configuration for the expected JSON members in
	// requests to this endpoint.
	Members map[string]EndpointMember `json:"members"`
	// AllowedOrigins is the list of origins that are allowed to send requests
	// to this endpoint.
	AllowedOrigins []string `json:"allowedOrigins"`
}

// EndpointMember is a JSON member allowed to be in the payload sent to the
// endpoint.
type EndpointMember struct {
	Type     MemberType `json:"type"`
	Required bool       `json:"required"`
	Honeypot bool       `json:"honeypot"`
}

// RateLimit contains the rate limiter configuration.
type RateLimit struct {
	PerIPPerEndpoint int      `json:"perIpPerEndpoint"`
	Window           Duration `json:"window"`
}

// Load reads the configuration struct from the config file at the given path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("failed to read config file at %q: %w", path, err)
	}

	var cfg Config

	dec := json.NewDecoder(bytes.NewReader(data))

	dec.DisallowUnknownFields()

	err = dec.Decode(&cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to decode the config file: %w", err)
	}

	err = dec.Decode(new(any))
	if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: expected exactly one JSON object", errConfig)
	}

	for name := range cfg.Endpoints {
		ep := cfg.Endpoints[name]
		if ep.TextTemplate != "" && !filepath.IsAbs(ep.TextTemplate) {
			ep.TextTemplate = filepath.Join(filepath.Dir(path), ep.TextTemplate)
		}

		if ep.HTMLTemplate != "" && !filepath.IsAbs(ep.HTMLTemplate) {
			ep.HTMLTemplate = filepath.Join(filepath.Dir(path), ep.HTMLTemplate)
		}

		cfg.Endpoints[name] = ep
	}

	err = cfg.validate()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errConfig, err)
	}

	return &cfg, nil
}

func (c *Config) validate() error {
	if c.HTTPAddress == "" {
		return fmt.Errorf("%w: %q", ErrHTTPAddress, c.HTTPAddress)
	}

	err := c.SMTP.validate()
	if err != nil {
		return fmt.Errorf("%w: %w", errConfig, err)
	}

	if c.BodyMaxBytes <= 0 {
		return fmt.Errorf("%w: bodyMaxBytes must be positive", errConfig)
	}

	for key := range c.Endpoints {
		ep := c.Endpoints[key]

		if key == "" {
			return fmt.Errorf("%w: empty endpoint name", errEndpoint)
		}

		if key != url.PathEscape(key) {
			return fmt.Errorf("%w: endpoint name %q cannot be used in URIs", errEndpoint, key)
		}

		if key == "." || key == ".." {
			return fmt.Errorf("%w: invalid endpoint name %q", errEndpoint, key)
		}

		err := ep.validateMail()
		if err != nil {
			return fmt.Errorf("%w: endpoint %q: %w", errEndpoint, key, err)
		}

		err = ep.validateMembers()
		if err != nil {
			return fmt.Errorf("endpoint %q: %w", key, err)
		}
	}

	if c.RateLimit.PerIPPerEndpoint <= 0 {
		return fmt.Errorf(
			"%w: the global number of connections per IP per window per endpoint should be greater than zero",
			errRateLimit,
		)
	}

	if c.RateLimit.Window <= 0 {
		return fmt.Errorf("%w: the global rate limit window should be greater than zero", errRateLimit)
	}

	return nil
}

// validate checks SMTP settings and supplies secure defaults. It does not connect.
func (s *SMTP) validate() error {
	if s == nil || strings.TrimSpace(s.Host) == "" {
		return fmt.Errorf("%w: host is required", errSMTP)
	}

	if s.TLSMode == "" {
		s.TLSMode = "starttls"
	}

	switch s.TLSMode {
	case "starttls", "implicit", "none":
	default:
		return fmt.Errorf("%w: tlsMode must be starttls, implicit, or none", errSMTP)
	}

	if s.Port == 0 {
		s.Port = 587
		if s.TLSMode == "implicit" {
			s.Port = 465
		}
	}

	if s.Port < 1 || s.Port > 65535 {
		return fmt.Errorf("%w: port must be between 1 and 65535", errSMTP)
	}

	if s.Timeout == 0 {
		s.Timeout = Duration(5 * time.Second) //nolint:mnd // default SMTP submission budget
	}

	if s.Timeout < 0 {
		return fmt.Errorf("%w: timeout must be positive", errSMTP)
	}

	if s.Password != "" && s.PasswordEnv != "" {
		return fmt.Errorf("%w: password and passwordEnv are mutually exclusive", errSMTP)
	}

	hasPassword := s.Password != "" || s.PasswordEnv != ""
	if (s.Username != "") != hasPassword {
		return fmt.Errorf("%w: username and password (or passwordEnv) must be provided together", errSMTP)
	}

	if s.TLSMode == "none" && hasPassword {
		return fmt.Errorf("%w: authentication requires TLS", errSMTP)
	}

	return nil
}

func (e *Endpoint) validateMail() error {
	if e.SubjectTemplate == "" || strings.ContainsAny(e.SubjectTemplate, "\r\n") {
		return fmt.Errorf("%w: subjectTemplate must be nonempty and contain no newlines", errEndpoint)
	}

	if e.TextTemplate == "" && e.HTMLTemplate == "" {
		return fmt.Errorf("%w: at least one of textTemplate and htmlTemplate is required", errEndpoint)
	}

	if len(e.To) == 0 {
		return fmt.Errorf("%w: at least one recipient is required", errEndpoint)
	}

	for _, address := range append([]string{e.From}, e.To...) {
		if strings.ContainsAny(address, "\r\n") {
			return fmt.Errorf("%w: email addresses must not contain newlines", errEndpoint)
		}

		_, err := mail.ParseAddress(address)
		if err != nil {
			return fmt.Errorf("invalid email address: %w", err)
		}
	}

	if e.ReplyToMember != "" {
		member, ok := e.Members[e.ReplyToMember]
		if !ok || member.Type != MemberTypeString || member.Honeypot {
			return fmt.Errorf("%w: replyToMember must name a non-honeypot string member", errEndpoint)
		}
	}

	return e.validateOrigins()
}

func (e *Endpoint) validateOrigins() error {
	for _, origin := range e.AllowedOrigins {
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
			parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("%w: allowedOrigins must contain HTTP(S) origins without paths", errEndpoint)
		}
	}

	return nil
}

func (e *Endpoint) validateMembers() error {
	if e.BodyMaxBytes != nil && *e.BodyMaxBytes <= 0 {
		return fmt.Errorf("%w: bodyMaxBytes must be positive", errEndpoint)
	}

	if e.RateLimit != nil && (e.RateLimit.PerIPPerEndpoint <= 0 || e.RateLimit.Window <= 0) {
		return fmt.Errorf("%w: endpoint limits must be positive", errRateLimit)
	}

	for key, member := range e.Members {
		if key == "" {
			return fmt.Errorf("%w: empty member name", errEndpoint)
		}

		if member.Type != MemberTypeBool && member.Type != MemberTypeInt && member.Type != MemberTypeString {
			return fmt.Errorf("%w: invalid type for member %q: %q", errEndpoint, key, member.Type)
		}

		if member.Honeypot && (member.Type != MemberTypeString || member.Required) {
			return fmt.Errorf("%w: honeypot %q must be an optional string", errEndpoint, key)
		}
	}

	return nil
}
