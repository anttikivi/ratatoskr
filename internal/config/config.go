// SPDX-FileCopyrightText: © 2026 Antti Kivi <antti@anttikivi.com>
//
// SPDX-License-Identifier: Apache-2.0

// Package config defines the Ratatoskr configuration and its related utilities.
package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Allowed types for the endpoint payload members.
const (
	MemberTypeBool MemberType = "bool"
	MemberTypeInt  MemberType = "int"
	// MemberTypeObjects is an array of objects. The members of the objects are
	// defined in EndpointMember.Members.
	MemberTypeObjects MemberType = "objects"
	MemberTypeString  MemberType = "string"
)

var (
	// ErrHTTPAddress marks invalid HTTP address found in the config file or
	// given on the command line.
	ErrHTTPAddress    = errors.New("invalid HTTP address")
	errConfig         = errors.New("invalid config")
	errDuration       = errors.New("invalid duration")
	errEndpoint       = errors.New("invalid endpoint configuration")
	errMember         = errors.New("invalid member")
	errRateLimit      = errors.New("invalid rate limit")
	errSMTP           = errors.New("invalid SMTP configuration")
	errTrustedProxies = errors.New("invalid trustedProxies")
)

// A Duration represents the elapsed time between two instants as a
// time.Duration. It can also be unmarshaled from JSON strings in the format
// accepted by time.ParseDuration, for example "1m" or "5s".
type Duration time.Duration

// A MemberType is the JSON type allowed to be in a EndpointMember in a payload.
type MemberType string

// TrustedProxies is a list of the IP address ranges of trusted reverse proxies.
// In JSON, it is an array of strings that are either single IP addresses or
// CIDR ranges.
type TrustedProxies []netip.Prefix //nolint:recvcheck // only unmarshaling needs a pointer receiver

// Overrides contains the settings from the command line that take precedence
// over the values in the config file.
type Overrides struct {
	// LogLevel overrides Config.LogLevel if it is not nil.
	LogLevel *slog.Level
	// HTTPAddress overrides Config.HTTPAddress if it is not empty.
	HTTPAddress string
}

// Config is the in-memory representation of the program configuration from
// the configuration file and from the command-line.
type Config struct {
	// Endpoints contains the endpoint configurations of this server. The keys
	// of the map are the names of the endpoints. They must be valid for use in
	// the server's paths. At least one endpoint is required.
	Endpoints map[string]Endpoint `json:"endpoints"`
	SMTP      *SMTP               `json:"smtp"`
	// HTTPAddress is the address that the HTTP server should be bound to. It
	// should include the host and the port to listen to. The host may be empty to
	// listen on all interfaces, as in ":8080".
	HTTPAddress string `json:"httpAddress"`
	// TrustedProxies lists the proxies whose X-Real-IP header may be trusted when
	// resolving the client IP address for rate limiting. When the list is empty,
	// the header is never trusted and the address of the connection must be used.
	TrustedProxies TrustedProxies `json:"trustedProxies"`
	// RateLimit is the global rate limit for all endpoints.
	RateLimit    RateLimit `json:"rateLimit"`
	BodyMaxBytes int64     `json:"bodyMaxBytes"`
	// LogLevel is the minimum level of the log messages to write. The default is
	// slog.LevelInfo.
	LogLevel slog.Level `json:"logLevel"`
}

// SMTP contains the global SMTP configuration for the server to use.
type SMTP struct {
	Host string `json:"host"`
	// HeloName is the hostname that the client introduces itself with to the
	// SMTP server. If it is empty, the hostname of the machine is used.
	HeloName string `json:"heloName"`
	Username string `json:"username"`
	// Password is the password to authenticate with. After loading the config, it
	// is set regardless of whether the password came from the config file or from
	// the environment.
	Password string `json:"password"`
	// PasswordEnv optionally names the environment variable that Load reads
	// Password from.
	PasswordEnv string   `json:"passwordEnv"`
	TLSMode     string   `json:"tlsMode"`
	Timeout     Duration `json:"timeout"`
	Port        int      `json:"port"`
}

// Endpoint is the configuration of a single endpoint on the server receiving
// requests.
type Endpoint struct {
	// Token is the required X-Ratatoskr-Token header value. It must be
	// non-empty printable ASCII without surrounding spaces so that it survives
	// being sent as an HTTP header unchanged.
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
	// to this endpoint. It must not be empty. Load normalizes the host, scheme,
	// and port.
	AllowedOrigins []string `json:"allowedOrigins"`
}

// EndpointMember is a JSON member allowed to be in the payload sent to the
// endpoint.
type EndpointMember struct {
	// Members contains the configuration for the members of each object in the
	// array if Type is MemberTypeObjects. It is not allowed for other types. The
	// nested members cannot be honeypots or contain further objects.
	Members  map[string]EndpointMember `json:"members"`
	Type     MemberType                `json:"type"`
	Required bool                      `json:"required"`
	Honeypot bool                      `json:"honeypot"`
}

// RateLimit contains the rate limiter configuration.
type RateLimit struct {
	PerIPPerEndpoint int      `json:"perIpPerEndpoint"`
	Window           Duration `json:"window"`
}

// Load reads the configuration struct from the config file at the given path
// and applies the given overrides to it. If the config names an environment
// variable for the SMTP password, the password is read from the environment.
func Load(path string, overrides Overrides) (*Config, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("failed to read config file at %q: %w", path, err)
	}

	var cfg Config

	err = json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true))
	if err != nil {
		return nil, fmt.Errorf("failed to decode the config file: %w", redactSyntaxError(err))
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

	if overrides.HTTPAddress != "" {
		cfg.HTTPAddress = overrides.HTTPAddress
	}

	if overrides.LogLevel != nil {
		cfg.LogLevel = *overrides.LogLevel
	}

	err = cfg.validate()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errConfig, err)
	}

	err = cfg.SMTP.resolvePassword()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errConfig, err)
	}

	return &cfg, nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("%w %q: expected a value such as \"5s\" or \"1m\"", errDuration, text)
	}

	*d = Duration(parsed)

	return nil
}

// Contains reports whether the given address belongs to a trusted proxy.
// IPv4-mapped IPv6 addresses, which are used for IPv4 clients on dual-stack
// listeners, match the corresponding IPv4 entries.
func (p TrustedProxies) Contains(addr netip.Addr) bool {
	addr = addr.Unmap()

	for _, prefix := range p {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}

// UnmarshalJSONFrom implements json.UnmarshalerFrom.
func (p *TrustedProxies) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var entries []string

	err := json.UnmarshalDecode(dec, &entries)
	if err != nil {
		return fmt.Errorf("%w: expected an array of strings: %w", errTrustedProxies, err)
	}

	proxies := make(TrustedProxies, 0, len(entries))

	for _, entry := range entries {
		prefix, err := parseProxy(entry)
		if err != nil {
			return err
		}

		proxies = append(proxies, prefix)
	}

	*p = proxies

	return nil
}

// redactSyntaxError removes the details of JSON syntax errors within secrets, as
// they can quote parts of the secret. Other errors are returned as they are.
func redactSyntaxError(err error) error {
	syntaxErr, ok := errors.AsType[*jsontext.SyntacticError](err)
	if !ok {
		return err
	}

	// A malformed array or object can also expose secret data in the pointer.
	for ptr := syntaxErr.JSONPointer; ptr != ""; ptr = ptr.Parent() {
		if ptr == "/smtp/password" || (ptr.Parent().Parent() == "/endpoints" && ptr.LastToken() == "token") {
			return fmt.Errorf("%w: invalid JSON within %q after offset %d", errConfig, ptr, syntaxErr.ByteOffset)
		}
	}

	return err
}

// parseProxy parses a single IP address or a CIDR range.
func parseProxy(entry string) (netip.Prefix, error) {
	var prefix netip.Prefix

	addr, err := netip.ParseAddr(entry)
	if err == nil {
		prefix = netip.PrefixFrom(addr, addr.BitLen())
	} else {
		prefix, err = netip.ParsePrefix(entry)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("%w: %q is not an IP address or a CIDR range", errTrustedProxies, entry)
		}
	}

	// The entries below would parse but never match, or match more than they seem
	// to.
	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("%w: %q must not have an IPv6 zone", errTrustedProxies, entry)
	}

	if prefix.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("%w: %q must be written in the IPv4 form", errTrustedProxies, entry)
	}

	if masked := prefix.Masked(); masked != prefix {
		return netip.Prefix{}, fmt.Errorf(
			"%w: %q has host bits set, use %q for the whole range",
			errTrustedProxies,
			entry,
			masked,
		)
	}

	return prefix, nil
}

// validateHTTPAddress checks that the address can be listened to without
// resolving the host.
func validateHTTPAddress(address string) error {
	if address == "" {
		return fmt.Errorf("%w: set httpAddress in the config file or use -http-address", ErrHTTPAddress)
	}

	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHTTPAddress, err)
	}

	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return fmt.Errorf("%w: %q: port must be between 1 and 65535", ErrHTTPAddress, address)
	}

	if host != "" && !isHost(host) {
		return fmt.Errorf("%w: %q: host must be an IP address or a hostname", ErrHTTPAddress, address)
	}

	return nil
}

func isHost(host string) bool {
	_, err := netip.ParseAddr(host)

	return err == nil || isHostname(host)
}

// isHostname reports whether the host is a syntactically valid hostname. Hosts
// ending in a numeric label are malformed IPv4 addresses, not hostnames.
func isHostname(host string) bool {
	const maxHostLength, maxLabelLength = 253, 63

	if len(host) > maxHostLength {
		return false
	}

	labels := strings.Split(host, ".")

	for _, label := range labels {
		if label == "" || len(label) > maxLabelLength || strings.HasPrefix(label, "-") ||
			strings.HasSuffix(label, "-") {
			return false
		}

		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}

	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// validToken reports whether the token can be matched against an HTTP header
// value. HTTP trims surrounding spaces, and browsers do not send non-ASCII
// characters as UTF-8.
func validToken(token string) bool {
	if token == "" || strings.Trim(token, " ") != token {
		return false
	}

	for _, r := range token {
		if r < ' ' || r > '~' {
			return false
		}
	}

	return true
}

func (c *Config) validate() error {
	err := validateHTTPAddress(c.HTTPAddress)
	if err != nil {
		return err
	}

	err = c.SMTP.validate()
	if err != nil {
		return fmt.Errorf("%w: %w", errConfig, err)
	}

	if c.BodyMaxBytes <= 0 {
		return fmt.Errorf("%w: bodyMaxBytes must be positive", errConfig)
	}

	if len(c.Endpoints) == 0 {
		return fmt.Errorf("%w: at least one endpoint is required", errEndpoint)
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

		if !validToken(ep.Token) {
			return fmt.Errorf(
				"%w: endpoint %q: token must be nonempty printable ASCII without leading or trailing spaces",
				errEndpoint,
				key,
			)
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

	if !isHost(s.Host) {
		return fmt.Errorf("%w: host must be an IP address or a hostname without a port", errSMTP)
	}

	if s.HeloName != "" && !isHostname(s.HeloName) {
		return fmt.Errorf("%w: heloName must be a hostname", errSMTP)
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

	return s.validateCredentials()
}

// validateCredentials checks the username and the source of the password. The
// TLS mode must already be set.
func (s *SMTP) validateCredentials() error {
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

// resolvePassword sets the password from the environment if PasswordEnv is set.
func (s *SMTP) resolvePassword() error {
	if s.PasswordEnv == "" {
		return nil
	}

	password := os.Getenv(s.PasswordEnv)
	if password == "" {
		return fmt.Errorf("%w: environment variable %q from passwordEnv is unset or empty", errSMTP, s.PasswordEnv)
	}

	s.Password = password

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
	if len(e.AllowedOrigins) == 0 {
		return fmt.Errorf("%w: allowedOrigins must contain at least one origin", errEndpoint)
	}

	for i, origin := range e.AllowedOrigins {
		normalized, ok := normalizeOrigin(origin)
		if !ok {
			return fmt.Errorf("%w: allowedOrigins[%d] must be an HTTP(S) origin without a path", errEndpoint, i)
		}

		e.AllowedOrigins[i] = normalized
	}

	return nil
}

// normalizeOrigin returns the form used by the browser's Origin header.
func normalizeOrigin(origin string) (string, bool) {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.Path != "" || strings.ContainsAny(origin, "?#") ||
		strings.HasSuffix(parsed.Host, ":") {
		return "", false
	}

	host, ok := normalizeOriginHost(parsed)
	if !ok {
		return "", false
	}

	normalized := parsed.Scheme + "://" + host
	if parsed.Port() == "" {
		return normalized, true
	}

	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", false
	}

	if (parsed.Scheme == "http" && port == 80) || (parsed.Scheme == "https" && port == 443) {
		return normalized, true
	}

	return normalized + ":" + strconv.FormatUint(port, 10), true
}

func normalizeOriginHost(parsed *url.URL) (string, bool) {
	host := parsed.Hostname()
	if !strings.HasPrefix(parsed.Host, "[") {
		return strings.ToLower(host), !strings.Contains(host, ":") && isHost(host)
	}

	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Is6() || addr.Zone() != "" {
		return "", false
	}

	return "[" + addr.String() + "]", true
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

		err := member.validate()
		if err != nil {
			return fmt.Errorf("%w: member %q: %w", errEndpoint, key, err)
		}
	}

	return nil
}

// validate checks a top-level member and its possible nested members.
func (m *EndpointMember) validate() error {
	switch m.Type {
	case MemberTypeBool, MemberTypeInt, MemberTypeString:
		if m.Members != nil {
			return fmt.Errorf("%w: members is only allowed for type %q", errMember, MemberTypeObjects)
		}
	case MemberTypeObjects:
		if len(m.Members) == 0 {
			return fmt.Errorf("%w: members is required for type %q", errMember, MemberTypeObjects)
		}
	default:
		return fmt.Errorf("%w: invalid type %q", errMember, m.Type)
	}

	if m.Honeypot && (m.Type != MemberTypeString || m.Required) {
		return fmt.Errorf("%w: honeypot must be an optional string", errMember)
	}

	for key, nested := range m.Members {
		if key == "" {
			return fmt.Errorf("%w: empty nested member name", errMember)
		}

		if nested.Type == MemberTypeObjects {
			return fmt.Errorf("%w: nested member %q cannot be of type %q", errMember, key, MemberTypeObjects)
		}

		if nested.Honeypot {
			return fmt.Errorf("%w: nested member %q cannot be a honeypot", errMember, key)
		}

		err := nested.validate()
		if err != nil {
			return fmt.Errorf("nested member %q: %w", key, err)
		}
	}

	return nil
}
