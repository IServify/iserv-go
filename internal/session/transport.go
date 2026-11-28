// Package session manages tuned HTTP transport, strict host-boundary redirect
// validation, IServ form/OIDC authentication handoffs, and authenticated requests.
package session

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultTimeout is the default per-request HTTP timeout.
	DefaultTimeout = 20 * time.Second
	// DefaultMaxBodyBytes is the default maximum buffered response size (10 MiB).
	DefaultMaxBodyBytes int64 = 10 * 1024 * 1024
	// DefaultUserAgent is the default User-Agent header sent by the SDK.
	DefaultUserAgent = "iserv-go/0.2"
	maxRedirects     = 10
	drainLimitBytes  = 4096
)

// ErrorKind categorizes upstream transport and protocol errors without coupling
// internal packages to the root package.
type ErrorKind int

// Canonical [ErrorKind] classifications returned by [UpstreamError].
const (
	KindUnknown ErrorKind = iota
	KindValidation
	KindUnauthorized
	KindInvalidCredentials
	KindForbidden
	KindNotFound
	KindUnavailable
	KindProtocol
	KindTooLarge
)

// UpstreamError captures structured upstream HTTP, protocol, or auth failures.
type UpstreamError struct {
	Kind       ErrorKind
	Code       string
	Message    string
	StatusCode int
	URL        string
	Details    map[string]string
	Cause      error
}

// Error implements the error interface.
func (e *UpstreamError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		if e.Message != "" {
			return fmt.Sprintf("%s: %v", e.Message, e.Cause)
		}
		return e.Cause.Error()
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// Unwrap returns the underlying cause when present.
func (e *UpstreamError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// HasKind reports whether err contains an [*UpstreamError] matching any of kinds.
func HasKind(err error, kinds ...ErrorKind) bool {
	ue, ok := errors.AsType[*UpstreamError](err)
	if !ok || ue == nil {
		return false
	}
	return slices.Contains(kinds, ue.Kind)
}

// IsUnauthorized reports whether err represents a session-expired / unauthorized condition.
func IsUnauthorized(err error) bool { return HasKind(err, KindUnauthorized) }

// IsNotFound reports whether err represents an HTTP 404 resource not found error.
func IsNotFound(err error) bool { return HasKind(err, KindNotFound) }

// IsForbidden reports whether err represents an HTTP 403 forbidden error.
func IsForbidden(err error) bool { return HasKind(err, KindForbidden) }

// IsProtocolOrValidation reports whether err represents an upstream protocol or validation rejection.
func IsProtocolOrValidation(err error) bool { return HasKind(err, KindProtocol, KindValidation) }

// NewDefaultTransport constructs a production-tuned HTTP transport with TLS 1.2+,
// elevated per-host idle connections, and bounded handshake/header timeouts.
func NewDefaultTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		MaxConnsPerHost:       32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
}

// NewRedirectPolicy enforces same-host redirect boundaries, prevents HTTPS-to-HTTP
// downgrades, caps redirect depth, and strips Authorization headers across origin changes.
func NewRedirectPolicy(allowedHost string, allowInsecureHTTP bool) func(req *http.Request, via []*http.Request) error {
	targetHost := strings.ToLower(strings.TrimSpace(allowedHost))
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return &UpstreamError{
				Kind:    KindProtocol,
				Code:    "too_many_redirects",
				Message: "stopped after 10 redirects",
				URL:     safeURLString(req.URL),
			}
		}

		nextHost := strings.ToLower(req.URL.Hostname())
		if targetHost != "" && nextHost != targetHost {
			return &UpstreamError{
				Kind:    KindProtocol,
				Code:    "cross_host_redirect_blocked",
				Message: fmt.Sprintf("blocked redirect to external host %q", nextHost),
				URL:     safeURLString(req.URL),
			}
		}

		if strings.EqualFold(req.URL.Scheme, "http") && !allowInsecureHTTP {
			return &UpstreamError{
				Kind:    KindProtocol,
				Code:    "insecure_redirect_blocked",
				Message: "blocked redirect downgrade to insecure http",
				URL:     safeURLString(req.URL),
			}
		}

		if len(via) > 0 {
			prev := via[len(via)-1].URL
			if prev != nil && (!strings.EqualFold(prev.Host, req.URL.Host) || !strings.EqualFold(prev.Scheme, req.URL.Scheme)) {
				req.Header.Del("Authorization")
			}
		}
		return nil
	}
}

// ReadLimited reads at most limit bytes from r, returning KindTooLarge on overflow.
func ReadLimited(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = DefaultMaxBodyBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &UpstreamError{
			Kind:    KindTooLarge,
			Code:    "upstream_response_too_large",
			Message: "iserv response exceeded maximum allowed size",
		}
	}
	return data, nil
}

// DrainBody drains a bounded remainder of body so HTTP/1.1 keep-alive
// connections remain reusable before the caller closes the body.
func DrainBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, drainLimitBytes))
}

// DrainAndClose drains a bounded remainder of body and closes it so HTTP/1.1
// keep-alive connections remain reusable.
func DrainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	DrainBody(body)
	_ = body.Close()
}

// MapStatus translates an upstream HTTP status code into nil or an *UpstreamError.
func MapStatus(code int, targetURL string) error {
	if code >= 200 && code < 400 {
		return nil
	}
	var details map[string]string
	if targetURL != "" {
		details = map[string]string{
			"url":    targetURL,
			"status": strconv.Itoa(code),
		}
	}
	var kind ErrorKind
	var errCode, msg string
	switch {
	case code == http.StatusUnauthorized:
		kind, errCode, msg = KindUnauthorized, "upstream_unauthorized", "iserv rejected session authentication"
	case code == http.StatusForbidden:
		kind, errCode, msg = KindForbidden, "upstream_forbidden", "access denied by iserv"
	case code == http.StatusNotFound:
		kind, errCode, msg = KindNotFound, "upstream_not_found", "requested iserv resource was not found"
	case code >= 500:
		kind, errCode, msg = KindUnavailable, "upstream_unavailable", "iserv server returned an error"
	default:
		kind, errCode, msg = KindProtocol, "upstream_unexpected_status", "unexpected response status from iserv"
	}
	return &UpstreamError{
		Kind:       kind,
		Code:       errCode,
		Message:    msg,
		StatusCode: code,
		URL:        targetURL,
		Details:    details,
	}
}

// BuildTargetURL resolves relPath against baseURL while avoiding duplicate
// subpath mount prefixes (e.g., baseURL "https://host/school" + "/school/iserv/...").
func BuildTargetURL(baseURL, relPath string) string {
	if strings.HasPrefix(relPath, "http://") || strings.HasPrefix(relPath, "https://") {
		return relPath
	}
	if !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}
	if u, err := url.Parse(baseURL); err == nil {
		basePath := strings.TrimRight(u.Path, "/")
		if basePath != "" && (relPath == basePath || strings.HasPrefix(relPath, basePath+"/")) {
			return u.Scheme + "://" + u.Host + relPath
		}
	}
	return strings.TrimRight(baseURL, "/") + relPath
}

func safeURLString(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.String()
}

func safeURLPath(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.Path
}
