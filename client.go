package iserv

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TallSmaN/pnmd"
	"golang.org/x/sync/singleflight"

	"github.com/IServify/iserv-go/internal/credentials"
	"github.com/IServify/iserv-go/internal/session"
)

type noCopy struct{}

// Lock is a no-op marker for go vet copylocks.
func (*noCopy) Lock() {}

// Unlock is a no-op marker for go vet copylocks.
func (*noCopy) Unlock() {}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// NewLogger creates a concurrency-safe structured [*slog.Logger] backed by
// [github.com/TallSmaN/pnmd]. Pass it to [WithLogger] to enable formatted SDK logs.
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	if w == nil {
		return slog.New(slog.DiscardHandler)
	}
	opts := pnmd.DefaultOptions()
	opts.Level = level
	return slog.New(pnmd.NewHandler(&syncWriter{w: w}, opts))
}

type clientConfig struct {
	timeout           time.Duration
	maxBodyBytes      int64
	transport         http.RoundTripper
	logger            *slog.Logger
	userAgent         string
	allowInsecureHTTP bool
	autoReauth        bool
}

// Option customizes a [Client] constructed by [New] or [NewUnauthenticated].
type Option func(*clientConfig) error

// WithTimeout configures the upstream HTTP timeout per request.
func WithTimeout(d time.Duration) Option {
	return func(cfg *clientConfig) error {
		if d <= 0 {
			return newValidationError("client.option", "invalid_timeout", "timeout must be positive", "timeout")
		}
		cfg.timeout = d
		return nil
	}
}

// WithMaxBodyBytes configures the maximum buffered response size read from IServ endpoints.
func WithMaxBodyBytes(n int64) Option {
	return func(cfg *clientConfig) error {
		if n <= 0 {
			return newValidationError("client.option", "invalid_max_body_bytes", "max body bytes must be positive", "max_body_bytes")
		}
		cfg.maxBodyBytes = n
		return nil
	}
}

// WithHTTPTransport injects a custom [http.RoundTripper] (proxy, custom TLS, instrumentation, or test mock).
func WithHTTPTransport(rt http.RoundTripper) Option {
	return func(cfg *clientConfig) error {
		if rt == nil {
			return newValidationError("client.option", "nil_transport", "http transport must not be nil", "transport")
		}
		cfg.transport = rt
		return nil
	}
}

// WithLogger attaches a structured [*slog.Logger] (for example, built via [NewLogger]).
// Passwords and cookie values are never logged. Passing nil resets to [slog.DiscardHandler].
func WithLogger(logger *slog.Logger) Option {
	return func(cfg *clientConfig) error {
		cfg.logger = logger
		return nil
	}
}

// WithUserAgent overrides the User-Agent header sent to IServ endpoints.
func WithUserAgent(ua string) Option {
	return func(cfg *clientConfig) error {
		trimmed := strings.TrimSpace(ua)
		if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
			return newValidationError("client.option", "invalid_user_agent", "user agent must be non-empty without control characters", "user_agent")
		}
		cfg.userAgent = trimmed
		return nil
	}
}

// WithAllowInsecureHTTP enables http:// and localhost/IP school domains for development and testing.
func WithAllowInsecureHTTP(allow bool) Option {
	return func(cfg *clientConfig) error {
		cfg.allowInsecureHTTP = allow
		return nil
	}
}

// WithAutoReauth controls whether the client automatically re-authenticates once when a session expires.
func WithAutoReauth(enabled bool) Option {
	return func(cfg *clientConfig) error {
		cfg.autoReauth = enabled
		return nil
	}
}

// Client is a concurrency-safe IServ SDK client exposing eight domain services.
// A Client must not be copied after creation.
type Client struct {
	_ noCopy

	Profile       *ProfileService
	Email         *EmailService
	Files         *FilesService
	Groups        *GroupsService
	Calendar      *CalendarService
	Tasks         *TasksService
	Notifications *NotificationsService
	Directory     *DirectoryService

	creds      credentials.Credentials
	factory    *session.Factory
	autoReauth bool

	mu        sync.RWMutex
	sess      *session.Session
	authGroup singleflight.Group
}

// New validates credentials, constructs a [Client], and authenticates immediately.
func New(ctx context.Context, schoolDomain, username, password string, opts ...Option) (*Client, error) {
	if ctx == nil {
		return nil, newValidationError("auth.login", "nil_context", "context must not be nil", "ctx")
	}
	c, err := NewUnauthenticated(schoolDomain, username, password, opts...)
	if err != nil {
		return nil, err
	}
	if err := c.Login(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// NewUnauthenticated validates credentials and initializes all services without performing a network login.
func NewUnauthenticated(schoolDomain, username, password string, opts ...Option) (*Client, error) {
	cfg := clientConfig{
		timeout:      session.DefaultTimeout,
		maxBodyBytes: session.DefaultMaxBodyBytes,
		userAgent:    session.DefaultUserAgent,
		autoReauth:   true,
	}

	var optErrs []error
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&cfg); err != nil {
			optErrs = append(optErrs, err)
		}
	}
	if len(optErrs) > 0 {
		return nil, errors.Join(optErrs...)
	}

	creds, err := credentials.New(schoolDomain, username, password, cfg.allowInsecureHTTP)
	if err != nil {
		return nil, mapInternalError("client.new", err)
	}

	c := &Client{
		creds: creds,
		factory: session.NewFactory(session.FactoryConfig{
			Transport:    cfg.transport,
			Timeout:      cfg.timeout,
			MaxBodyBytes: cfg.maxBodyBytes,
			UserAgent:    cfg.userAgent,
			Logger:       cfg.logger,
		}),
		autoReauth: cfg.autoReauth,
	}
	c.Profile = &ProfileService{client: c}
	c.Email = &EmailService{client: c}
	c.Files = &FilesService{client: c}
	c.Groups = &GroupsService{client: c}
	c.Calendar = &CalendarService{client: c}
	c.Tasks = &TasksService{client: c}
	c.Notifications = &NotificationsService{client: c}
	c.Directory = &DirectoryService{client: c}
	return c, nil
}

// Domain returns the normalized school domain hostname.
func (c *Client) Domain() string { return c.creds.Domain }

// BaseURL returns the normalized school base URL including any subpath mount prefix.
func (c *Client) BaseURL() string { return c.creds.BaseURL() }

// Username returns the normalized IServ username.
func (c *Client) Username() string { return c.creds.Username }

// Login authenticates against IServ and replaces the active session.
func (c *Client) Login(ctx context.Context) error {
	if ctx == nil {
		return newValidationError("auth.login", "nil_context", "context must not be nil", "ctx")
	}
	sess, err := c.factory.Authenticate(ctx, c.creds)
	if err != nil {
		return mapInternalError("auth.login", err)
	}
	c.mu.Lock()
	c.sess = sess
	c.mu.Unlock()
	return nil
}

// Logout terminates the active IServ session on a best-effort basis and clears local cookies.
func (c *Client) Logout(ctx context.Context) error {
	if ctx == nil {
		return newValidationError("auth.logout", "nil_context", "context must not be nil", "ctx")
	}
	c.mu.Lock()
	sess := c.sess
	c.sess = nil
	c.mu.Unlock()

	if sess == nil {
		return nil
	}
	if err := c.factory.Logout(ctx, sess); err != nil {
		return wrapError(ErrUpstreamUnavailable, "auth.logout", "logout_failed", "failed to terminate iserv session", err)
	}
	return nil
}

// Close terminates the active IServ session by calling [Client.Logout].
func (c *Client) Close(ctx context.Context) error { return c.Logout(ctx) }

func (c *Client) authenticateCoalesced(ctx context.Context, stale *session.Session) (*session.Session, error) {
	c.mu.RLock()
	cur := c.sess
	c.mu.RUnlock()
	if cur != nil && cur != stale {
		return cur, nil
	}

	ch := c.authGroup.DoChan("auth", func() (any, error) {
		c.mu.RLock()
		latest := c.sess
		c.mu.RUnlock()
		if latest != nil && latest != stale {
			return latest, nil
		}

		sess, err := c.factory.Authenticate(ctx, c.creds)
		if err != nil {
			mapped := mapInternalError("auth.login", err)
			c.mu.Lock()
			if stale != nil && c.sess == stale {
				c.sess = nil
			}
			c.mu.Unlock()
			return nil, mapped
		}
		c.mu.Lock()
		c.sess = sess
		c.mu.Unlock()
		return sess, nil
	})

	select {
	case <-ctx.Done():
		return nil, wrapError(ErrUpstreamUnavailable, "auth.login", "context_canceled", "authentication canceled", ctx.Err())
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		sess, ok := res.Val.(*session.Session)
		if !ok || sess == nil {
			return nil, wrapError(ErrUpstreamProtocol, "auth.login", "invalid_session", "unexpected authentication result", nil)
		}
		return sess, nil
	}
}

func (c *Client) do(ctx context.Context, op string, fn func(*session.Session) error) error {
	if ctx == nil {
		return newValidationError(op, "nil_context", "context must not be nil", "ctx")
	}
	if err := ctx.Err(); err != nil {
		return wrapError(ErrUpstreamUnavailable, op, "context_canceled", "request context canceled", err)
	}

	sess, err := c.authenticateCoalesced(ctx, nil)
	if err != nil {
		return err
	}

	err = fn(sess)
	if err == nil {
		return nil
	}
	mapped := mapInternalError(op, err)
	if !c.autoReauth || !errors.Is(mapped, ErrUnauthorized) || errors.Is(mapped, ErrInvalidCredentials) {
		return mapped
	}

	fresh, refreshErr := c.authenticateCoalesced(ctx, sess)
	if refreshErr != nil {
		return refreshErr
	}
	if retryErr := fn(fresh); retryErr != nil {
		return mapInternalError(op, retryErr)
	}
	return nil
}

func mapInternalError(op string, err error) error {
	if err == nil {
		return nil
	}
	if existing, ok := errors.AsType[*Error](err); ok && existing != nil {
		return err
	}
	if credErr, ok := errors.AsType[*credentials.ValidationError](err); ok && credErr != nil {
		sentinel := ErrValidation
		if credErr.IsDomain {
			sentinel = ErrInvalidDomain
		}
		var details map[string]string
		if credErr.Field != "" {
			details = map[string]string{"field": credErr.Field}
		}
		return newError(sentinel, op, credErr.Code, credErr.Message, details)
	}
	if upErr, ok := errors.AsType[*session.UpstreamError](err); ok && upErr != nil {
		msg := upErr.Message
		if upErr.Cause != nil && msg != "" {
			msg += ": " + upErr.Cause.Error()
		}
		return &Error{
			Err:        sentinelForKind(upErr.Kind),
			Cause:      upErr.Cause,
			Op:         op,
			Code:       upErr.Code,
			Message:    msg,
			StatusCode: upErr.StatusCode,
			Details:    maps.Clone(upErr.Details),
		}
	}
	return wrapError(ErrUpstreamUnavailable, op, "unexpected_error", "upstream operation failed", err)
}

func sentinelForKind(kind session.ErrorKind) error {
	switch kind {
	case session.KindValidation:
		return ErrValidation
	case session.KindUnauthorized:
		return ErrUnauthorized
	case session.KindInvalidCredentials:
		return ErrInvalidCredentials
	case session.KindForbidden:
		return ErrForbidden
	case session.KindNotFound:
		return ErrNotFound
	case session.KindProtocol:
		return ErrUpstreamProtocol
	case session.KindTooLarge:
		return ErrResponseTooLarge
	default:
		return ErrUpstreamUnavailable
	}
}
