// Package credentials validates and normalizes IServ school connection details
// with SSRF hostname guards and secret redaction for formatting and logging.
package credentials

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"path"
	"strings"
)

// ValidationError describes a credentials validation failure along with whether
// it is a domain/SSRF rejection or a general field validation error.
type ValidationError struct {
	IsDomain bool
	Code     string
	Field    string
	Message  string
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// ErrInvalid is the sentinel error wrapped by [ValidationError].
var ErrInvalid = errors.New("invalid credentials input")

// Unwrap links ValidationError to ErrInvalid.
func (e *ValidationError) Unwrap() error {
	return ErrInvalid
}

// Credentials is an immutable value object holding validated IServ connection
// details. Its formatting and logging methods always redact Password.
type Credentials struct {
	Domain            string
	Scheme            string
	BasePath          string
	Username          string
	Password          string
	AllowInsecureHTTP bool
}

// New validates and normalizes an IServ school domain or URL, username, and password.
// When allowInsecureHTTP is false, only HTTPS public FQDNs on default port 443 are accepted.
func New(rawDomain, rawUsername, password string, allowInsecureHTTP bool) (Credentials, error) {
	scheme, normalizedDomain, basePath, err := parseAndValidateDomain(rawDomain, allowInsecureHTTP)
	if err != nil {
		return Credentials{}, err
	}

	username := strings.TrimSpace(rawUsername)
	if username == "" {
		return Credentials{}, &ValidationError{
			Code:    "missing_username",
			Field:   "username",
			Message: "username is required",
		}
	}
	if strings.ContainsAny(username, "\r\n\x00") {
		return Credentials{}, &ValidationError{
			Code:    "invalid_username",
			Field:   "username",
			Message: "username contains invalid control characters",
		}
	}

	if password == "" {
		return Credentials{}, &ValidationError{
			Code:    "missing_password",
			Field:   "password",
			Message: "password is required",
		}
	}
	if strings.ContainsRune(password, '\x00') {
		return Credentials{}, &ValidationError{
			Code:    "invalid_password",
			Field:   "password",
			Message: "password contains null byte",
		}
	}

	return Credentials{
		Domain:            normalizedDomain,
		Scheme:            scheme,
		BasePath:          basePath,
		Username:          username,
		Password:          password,
		AllowInsecureHTTP: allowInsecureHTTP,
	}, nil
}

// BaseURL returns the normalized scheme://host plus any subpath mount prefix
// without a trailing slash.
func (c Credentials) BaseURL() string {
	return c.Scheme + "://" + c.Domain + c.BasePath
}

// Host returns the hostname (without port) of the normalized Domain.
func (c Credentials) Host() string {
	if h, _, err := net.SplitHostPort(c.Domain); err == nil {
		return strings.ToLower(h)
	}
	return strings.ToLower(c.Domain)
}

// MailAccount returns the inferred user email address (username@domain) used by
// modern IServ Mail v2 endpoints, or "" when a non-mail host:port is configured.
func (c Credentials) MailAccount() string {
	if c.Username == "" || c.Domain == "" {
		return ""
	}
	if strings.Contains(c.Username, "@") {
		return c.Username
	}
	if strings.Contains(c.Domain, ":") {
		return ""
	}
	return c.Username + "@" + c.Domain
}

// Fingerprint returns a deterministic SHA-256 hex digest identifying these exact credentials.
func (c Credentials) Fingerprint() string {
	h := sha256.New()
	_, _ = h.Write([]byte(c.Scheme))
	_, _ = h.Write([]byte{'|'})
	_, _ = h.Write([]byte(c.Domain))
	_, _ = h.Write([]byte{'|'})
	_, _ = h.Write([]byte(c.BasePath))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(c.Username))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(c.Password))
	return hex.EncodeToString(h.Sum(nil))
}

// String redacts the password to prevent accidental leakage in fmt output.
func (c Credentials) String() string {
	return fmt.Sprintf(
		"Credentials{Scheme:%s Domain:%s BasePath:%s Username:%s Password:[REDACTED]}",
		c.Scheme,
		c.Domain,
		c.BasePath,
		c.Username,
	)
}

// GoString redacts the password for %#v formatting.
func (c Credentials) GoString() string {
	return c.String()
}

// LogValue implements [slog.LogValuer] so structured logs never expose the password.
func (c Credentials) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("scheme", c.Scheme),
		slog.String("domain", c.Domain),
		slog.String("base_path", c.BasePath),
		slog.String("username", c.Username),
		slog.String("password", "[REDACTED]"),
	)
}

func domainErr(code, msg string) error {
	return &ValidationError{
		IsDomain: true,
		Code:     code,
		Field:    "domain",
		Message:  msg,
	}
}

func parseAndValidateDomain(raw string, allowInsecureLocal bool) (string, string, string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", "", "", domainErr("missing_domain", "school domain is required")
	}
	if strings.ContainsAny(trimmed, " \t\r\n\x00\\") {
		return "", "", "", domainErr("invalid_domain", "school domain contains invalid characters")
	}
	if strings.ContainsAny(trimmed, "?#@") {
		return "", "", "", domainErr("invalid_domain", "school domain must not contain userinfo, query, or fragment")
	}

	target := trimmed
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}

	u, err := url.Parse(target)
	if err != nil {
		return "", "", "", domainErr("invalid_domain", "school domain could not be parsed")
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !allowInsecureLocal {
			return "", "", "", domainErr("insecure_scheme", "http scheme is not allowed; use https")
		}
	default:
		return "", "", "", domainErr("unsupported_scheme", "only https scheme is supported")
	}

	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", domainErr("invalid_domain", "school domain must not contain userinfo, query, or fragment")
	}

	basePath, err := normalizeBasePath(u.Path)
	if err != nil {
		return "", "", "", err
	}

	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	port := u.Port()
	if host == "" {
		return "", "", "", domainErr("invalid_domain", "school domain host is empty")
	}

	if allowInsecureLocal {
		if port != "" {
			return scheme, net.JoinHostPort(host, port), basePath, nil
		}
		return scheme, host, basePath, nil
	}

	if port != "" {
		return "", "", "", domainErr("port_not_allowed", "custom ports are not allowed in school domain")
	}
	if err := validatePublicHostname(host); err != nil {
		return "", "", "", err
	}
	return scheme, host, basePath, nil
}

func normalizeBasePath(rawPath string) (string, error) {
	if rawPath == "" || rawPath == "/" {
		return "", nil
	}
	for seg := range strings.SplitSeq(rawPath, "/") {
		if seg == ".." {
			return "", domainErr("invalid_path", "school url path must not contain '..'")
		}
	}
	cleaned := path.Clean("/" + rawPath)
	if cleaned == "/" || cleaned == "." {
		return "", nil
	}
	segs := strings.Split(strings.Trim(cleaned, "/"), "/")
	for i, seg := range segs {
		if strings.EqualFold(seg, "iserv") {
			segs = segs[:i]
			break
		}
	}
	if len(segs) == 0 {
		return "", nil
	}
	return "/" + strings.Join(segs, "/"), nil
}

func validatePublicHostname(host string) error {
	if net.ParseIP(host) != nil {
		return domainErr("ip_not_allowed", "raw ip addresses are not allowed as school domain")
	}
	if host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return domainErr("internal_domain_not_allowed", "local or internal domains are not allowed")
	}
	if len(host) > 253 {
		return domainErr("invalid_domain", "school domain exceeds maximum hostname length")
	}

	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return domainErr("invalid_domain", "school domain must be a valid fully qualified domain name")
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return domainErr("invalid_domain", "invalid dns label in school domain")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return domainErr("invalid_domain", "dns label cannot start or end with a hyphen")
		}
		for i := range len(label) {
			ch := label[i]
			isLower := ch >= 'a' && ch <= 'z'
			isDigit := ch >= '0' && ch <= '9'
			if !isLower && !isDigit && ch != '-' {
				return domainErr("invalid_domain", "school domain contains unsupported hostname characters")
			}
		}
	}

	tld := labels[len(labels)-1]
	allDigits := true
	for i := range len(tld) {
		if tld[i] < '0' || tld[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return domainErr("invalid_domain", "top-level domain cannot be all numeric")
	}

	return nil
}
