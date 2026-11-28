package session

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/IServify/iserv-go/internal/credentials"
)

const (
	acceptHTML = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	acceptJSON = "application/json, */*;q=0.8"
)

// Factory constructs per-session HTTP clients sharing a tuned transport and
// performs form + OIDC authentication against IServ portals.
type Factory struct {
	transport    http.RoundTripper
	timeout      time.Duration
	maxBodyBytes int64
	userAgent    string
	logger       *slog.Logger
}

// FactoryConfig configures a [Factory].
type FactoryConfig struct {
	Transport    http.RoundTripper
	Timeout      time.Duration
	MaxBodyBytes int64
	UserAgent    string
	Logger       *slog.Logger
}

// NewFactory creates a Factory with secure TLS, connection pooling, and silent
// default logging via [slog.DiscardHandler].
func NewFactory(cfg FactoryConfig) *Factory {
	transport := cfg.Transport
	if transport == nil {
		transport = NewDefaultTransport()
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Factory{
		transport:    transport,
		timeout:      timeout,
		maxBodyBytes: maxBody,
		userAgent:    cmp.Or(strings.TrimSpace(cfg.UserAgent), DefaultUserAgent),
		logger:       logger,
	}
}

// Session represents an authenticated IServ upstream session with its own
// isolated cookie jar and HTTP client.
type Session struct {
	ID           string
	Credentials  credentials.Credentials
	HTTPClient   *http.Client
	MaxBodyBytes int64
	UserAgent    string
	Logger       *slog.Logger
	CreatedAt    time.Time
}

// Authenticate signs into IServ using the web form flow (plus any OIDC handoff
// steps) and returns a live [Session].
func (f *Factory) Authenticate(ctx context.Context, creds credentials.Credentials) (*Session, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, &UpstreamError{
			Kind:    KindUnavailable,
			Code:    "cookie_jar_error",
			Message: "failed to initialize cookie jar",
			Cause:   err,
		}
	}

	httpClient := &http.Client{
		Jar:           jar,
		Transport:     f.transport,
		Timeout:       f.timeout,
		CheckRedirect: NewRedirectPolicy(creds.Host(), creds.AllowInsecureHTTP),
	}

	loginPageURL, loginStatus, loginBody, err := f.fetchLoginPage(ctx, httpClient, creds)
	if err != nil {
		return nil, err
	}

	form := extractLoginForm(loginPageURL, loginBody)
	form.values.Set(form.usernameField, creds.Username)
	form.values.Set(form.passwordField, creds.Password)
	if !form.values.Has("_remember_me") {
		form.values.Set("_remember_me", "on")
	}

	f.logger.DebugContext(ctx, "iserv_login_get",
		"final_url", safeURLString(loginPageURL),
		"status", loginStatus,
		"action_url", form.actionURL,
		"username_field", form.usernameField,
		"password_field", form.passwordField,
		"form_fields", formFieldNames(form.values),
	)

	postURL, postStatus, postBody, err := f.doAuthRequest(
		ctx,
		httpClient,
		http.MethodPost,
		form.actionURL,
		loginPageURL,
		form.values,
	)
	if err != nil {
		return nil, err
	}

	cookieNames := collectCookieNames(
		jar,
		creds.BaseURL()+"/iserv/",
		creds.BaseURL()+"/",
		safeURLString(postURL),
		safeURLString(loginPageURL),
	)
	f.logger.DebugContext(ctx, "iserv_login_post",
		"action_url", form.actionURL,
		"final_url", safeURLString(postURL),
		"status", postStatus,
		"cookie_names", cookieNames,
	)

	if err := validateLoginResponse(postURL, postStatus, postBody, cookieNames); err != nil {
		return nil, err
	}
	if err := f.completeAuthHandoff(ctx, httpClient, jar, creds, postURL, postBody); err != nil {
		return nil, err
	}

	return &Session{
		ID:           randomSessionID(),
		Credentials:  creds,
		HTTPClient:   httpClient,
		MaxBodyBytes: f.maxBodyBytes,
		UserAgent:    f.userAgent,
		Logger:       f.logger,
		CreatedAt:    time.Now().UTC(),
	}, nil
}

func validateLoginResponse(postURL *url.URL, status int, body []byte, cookies []string) error {
	switch {
	case status >= 500:
		return &UpstreamError{
			Kind:       KindUnavailable,
			Code:       "upstream_error",
			Message:    "iserv server returned an error during login",
			StatusCode: status,
			Details:    map[string]string{"status": strconv.Itoa(status)},
		}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &UpstreamError{
			Kind:       KindInvalidCredentials,
			Code:       "invalid_credentials",
			Message:    "invalid iserv username or password",
			StatusCode: status,
			Details:    map[string]string{"status": strconv.Itoa(status), "final_url": safeURLString(postURL)},
		}
	case isFailedLoginResponse(postURL, body):
		return &UpstreamError{
			Kind:    KindInvalidCredentials,
			Code:    "invalid_credentials",
			Message: "invalid iserv username or password",
			Details: map[string]string{"final_url": safeURLString(postURL)},
		}
	case len(cookies) == 0:
		return &UpstreamError{
			Kind:       KindInvalidCredentials,
			Code:       "no_session_cookie",
			Message:    "iserv login did not establish a session cookie",
			StatusCode: status,
			Details:    map[string]string{"status": strconv.Itoa(status), "final_url": safeURLString(postURL)},
		}
	}
	return nil
}

func (f *Factory) fetchLoginPage(
	ctx context.Context,
	httpClient *http.Client,
	creds credentials.Credentials,
) (*url.URL, int, []byte, error) {
	candidates := []string{
		creds.BaseURL() + "/iserv/app/login",
		creds.BaseURL() + "/iserv/auth/login",
		creds.BaseURL() + "/",
	}
	for idx, loginURL := range candidates {
		finalURL, status, body, err := f.doAuthRequest(ctx, httpClient, http.MethodGet, loginURL, nil, nil)
		if err != nil {
			return nil, 0, nil, err
		}
		if status == http.StatusNotFound && idx < len(candidates)-1 {
			continue
		}
		if status >= 500 {
			return nil, 0, nil, &UpstreamError{
				Kind:       KindUnavailable,
				Code:       "upstream_error",
				Message:    "iserv server returned an internal error on login page",
				StatusCode: status,
				URL:        loginURL,
			}
		}
		return finalURL, status, body, nil
	}
	return nil, 0, nil, &UpstreamError{
		Kind:    KindNotFound,
		Code:    "login_page_not_found",
		Message: "iserv login page was not found",
	}
}

func (f *Factory) doAuthRequest(
	ctx context.Context,
	httpClient *http.Client,
	method string,
	targetURL string,
	referer *url.URL,
	values url.Values,
) (*url.URL, int, []byte, error) {
	var bodyReader io.Reader
	if method == http.MethodPost {
		bodyReader = strings.NewReader(values.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, 0, nil, &UpstreamError{
			Kind:    KindProtocol,
			Code:    "request_build_error",
			Message: "failed to build auth request",
			Cause:   err,
		}
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", acceptHTML)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if referer != nil {
			req.Header.Set("Referer", referer.String())
			req.Header.Set("Origin", referer.Scheme+"://"+referer.Host)
		}
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, nil, &UpstreamError{
			Kind:    KindUnavailable,
			Code:    "upstream_unreachable",
			Message: "could not connect to school iserv server",
			URL:     targetURL,
			Cause:   err,
		}
	}
	defer func() {
		DrainBody(resp.Body)
		_ = resp.Body.Close()
	}()

	body, err := ReadLimited(resp.Body, f.maxBodyBytes)
	if err != nil {
		return nil, 0, nil, wrapReadErr("auth_response_read_error", "failed to read auth response", err)
	}
	var finalURL *url.URL
	if resp.Request != nil {
		finalURL = resp.Request.URL
	}
	return finalURL, resp.StatusCode, body, nil
}

// Logout terminates the upstream IServ session on a best-effort basis.
func (f *Factory) Logout(ctx context.Context, sess *Session) error {
	if sess == nil || sess.HTTPClient == nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sess.Credentials.BaseURL()+"/iserv/app/logout", http.NoBody)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", sess.userAgent())
	resp, err := sess.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	DrainBody(resp.Body)
	_ = resp.Body.Close()
	return nil
}

// Get sends an authenticated GET request for HTML or binary resources.
// Callers must close resp.Body when finished.
func (s *Session) Get(ctx context.Context, relPath string) (*http.Response, error) {
	return s.doRequest(ctx, http.MethodGet, relPath, nil, false)
}

func (s *Session) doRequest(ctx context.Context, method, relPath string, payload []byte, ajax bool) (*http.Response, error) {
	if s == nil || s.HTTPClient == nil {
		return nil, &UpstreamError{
			Kind:    KindUnauthorized,
			Code:    "unauthorized",
			Message: "session is not initialized",
		}
	}

	targetURL := BuildTargetURL(s.Credentials.BaseURL(), relPath)
	var bodyReader io.Reader
	if len(payload) > 0 {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, &UpstreamError{
			Kind:    KindProtocol,
			Code:    "invalid_upstream_url",
			Message: "invalid upstream url",
			URL:     targetURL,
			Cause:   err,
		}
	}
	req.Header.Set("User-Agent", s.userAgent())
	if ajax {
		req.Header.Set("Accept", acceptJSON)
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		req.Header.Set("Accept", acceptHTML)
	}

	resp, err := s.HTTPClient.Do(req)
	if err != nil {
		return nil, &UpstreamError{
			Kind:    KindUnavailable,
			Code:    "upstream_request_failed",
			Message: "failed to reach iserv server",
			URL:     targetURL,
			Cause:   err,
		}
	}

	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	s.log().DebugContext(ctx, "iserv_http",
		"method", method,
		"target_url", targetURL,
		"final_url", finalURL,
		"status", resp.StatusCode,
		"content_type", resp.Header.Get("Content-Type"),
	)

	if resp.Request != nil && resp.Request.URL != nil &&
		(isLoginPath(resp.Request.URL.Path) || isAuthEndpointPath(resp.Request.URL.Path)) {
		DrainAndClose(resp.Body)
		return nil, &UpstreamError{
			Kind:    KindUnauthorized,
			Code:    "session_expired",
			Message: "iserv session expired or requires re-authentication",
			URL:     targetURL,
			Details: map[string]string{"target_url": targetURL, "final_url": finalURL},
		}
	}

	if err := MapStatus(resp.StatusCode, targetURL); err != nil {
		DrainAndClose(resp.Body)
		return nil, err
	}
	return resp, nil
}

// GetBytes performs an authenticated GET and reads up to limitBytes (or MaxBodyBytes).
func (s *Session) GetBytes(ctx context.Context, relPath string, limitBytes int64) ([]byte, string, error) {
	return s.doRead(ctx, http.MethodGet, relPath, nil, limitBytes, false)
}

// GetJSONBytes performs an authenticated AJAX GET (Accept: application/json + X-Requested-With).
func (s *Session) GetJSONBytes(ctx context.Context, relPath string) ([]byte, string, error) {
	return s.doRead(ctx, http.MethodGet, relPath, nil, s.MaxBody(), true)
}

// GetJSON performs an authenticated AJAX GET and decodes JSON into dst.
func (s *Session) GetJSON(ctx context.Context, relPath string, dst any) error {
	data, _, err := s.GetJSONBytes(ctx, relPath)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return &UpstreamError{
			Kind:    KindProtocol,
			Code:    "invalid_upstream_json",
			Message: "iserv returned unexpected json payload",
			Cause:   err,
		}
	}
	return nil
}

// PostJSON performs an authenticated AJAX POST against relPath.
func (s *Session) PostJSON(ctx context.Context, relPath string, payload []byte) ([]byte, string, error) {
	return s.doRead(ctx, http.MethodPost, relPath, payload, s.MaxBody(), true)
}

func (s *Session) doRead(
	ctx context.Context,
	method string,
	relPath string,
	payload []byte,
	limitBytes int64,
	ajax bool,
) ([]byte, string, error) {
	resp, err := s.doRequest(ctx, method, relPath, payload, ajax)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		DrainBody(resp.Body)
		_ = resp.Body.Close()
	}()

	if limitBytes <= 0 {
		limitBytes = s.MaxBody()
	}
	data, err := ReadLimited(resp.Body, limitBytes)
	if err != nil {
		return nil, "", wrapReadErr("upstream_read_error", "failed to read upstream response", err)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// GetHTML performs an authenticated GET and parses the HTML response body into a goquery document.
func (s *Session) GetHTML(ctx context.Context, relPath string) (*goquery.Document, error) {
	data, _, err := s.GetBytes(ctx, relPath, s.MaxBody())
	if err != nil {
		return nil, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(data))
	if err != nil {
		return nil, &UpstreamError{
			Kind:    KindProtocol,
			Code:    "html_parse_error",
			Message: "failed to parse upstream html",
			Cause:   err,
		}
	}
	return doc, nil
}

// MaxBody returns the effective maximum response body size in bytes.
func (s *Session) MaxBody() int64 {
	if s != nil && s.MaxBodyBytes > 0 {
		return s.MaxBodyBytes
	}
	return DefaultMaxBodyBytes
}

// Log returns the session's structured logger (never nil).
func (s *Session) Log() *slog.Logger { return s.log() }

func (s *Session) log() *slog.Logger {
	if s != nil && s.Logger != nil {
		return s.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func (s *Session) userAgent() string {
	if s != nil && s.UserAgent != "" {
		return s.UserAgent
	}
	return DefaultUserAgent
}

func wrapReadErr(code, msg string, err error) error {
	if HasKind(err, KindTooLarge) {
		return err
	}
	return &UpstreamError{
		Kind:    KindProtocol,
		Code:    code,
		Message: msg,
		Cause:   err,
	}
}

type parsedLoginForm struct {
	actionURL     string
	usernameField string
	passwordField string
	values        url.Values
}

func extractLoginForm(pageURL *url.URL, body []byte) parsedLoginForm {
	res := parsedLoginForm{
		actionURL:     safeURLString(pageURL),
		usernameField: "_username",
		passwordField: "_password",
		values:        url.Values{},
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return res
	}

	target := doc.Find("form").FilterFunction(func(_ int, s *goquery.Selection) bool {
		return s.Find(`input[name="_username"], input[type="password"]`).Length() > 0
	}).First()
	if target.Length() == 0 {
		target = doc.Find("form").First()
	}
	if target.Length() == 0 {
		return res
	}

	if action, ok := target.Attr("action"); ok && strings.TrimSpace(action) != "" && pageURL != nil {
		if ref, parseErr := url.Parse(strings.TrimSpace(action)); parseErr == nil {
			res.actionURL = pageURL.ResolveReference(ref).String()
		}
	}

	var detectedUser, detectedPass string
	target.Find("input[name]").Each(func(_ int, inp *goquery.Selection) {
		name, _ := inp.Attr("name")
		if name == "" {
			return
		}
		typ := strings.ToLower(strings.TrimSpace(inp.AttrOr("type", "")))
		switch typ {
		case "hidden":
			res.values.Set(name, inp.AttrOr("value", ""))
		case "password":
			if detectedPass == "" {
				detectedPass = name
			}
		case "text", "email", "":
			if detectedUser == "" {
				detectedUser = name
			}
		case "submit":
			if val, ok := inp.Attr("value"); ok {
				res.values.Set(name, val)
			}
		}
	})

	target.Find("button[name]").Each(func(_ int, btn *goquery.Selection) {
		typ := strings.TrimSpace(btn.AttrOr("type", ""))
		if typ != "" && !strings.EqualFold(typ, "submit") {
			return
		}
		if name := btn.AttrOr("name", ""); name != "" {
			res.values.Set(name, btn.AttrOr("value", ""))
		}
	})

	if target.Find(`input[name="_username"]`).Length() == 0 && detectedUser != "" {
		res.usernameField = detectedUser
	}
	if target.Find(`input[name="_password"]`).Length() == 0 && detectedPass != "" {
		res.passwordField = detectedPass
	}
	return res
}

func isFailedLoginResponse(finalURL *url.URL, body []byte) bool {
	if finalURL != nil && isLoginPath(finalURL.Path) {
		return true
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return false
	}
	hasPassword := doc.Find(`input[type="password"]`).Length() > 0
	if !hasPassword {
		return false
	}
	return doc.Find(`input[name="_username"]`).Length() > 0 || doc.Find(".alert-danger").Length() > 0
}

func isLoginPath(p string) bool {
	lower := strings.ToLower(strings.TrimRight(p, "/"))
	return strings.HasSuffix(lower, "/iserv/app/login") ||
		strings.HasSuffix(lower, "/iserv/auth/login") ||
		strings.HasSuffix(lower, "/login")
}

func isAuthEndpointPath(p string) bool {
	lower := strings.ToLower(strings.TrimRight(p, "/"))
	return strings.HasSuffix(lower, "/iserv/auth/auth") ||
		strings.HasSuffix(lower, "/auth/auth")
}

func (f *Factory) completeAuthHandoff(
	ctx context.Context,
	httpClient *http.Client,
	jar http.CookieJar,
	creds credentials.Credentials,
	curURL *url.URL,
	curBody []byte,
) error {
	appCookies := collectCookieNames(jar, creds.BaseURL()+"/iserv/")
	if !isAuthEndpointPath(safeURLPath(curURL)) && len(appCookies) > 0 {
		return nil
	}

	for step := 1; step <= 5; step++ {
		if curURL == nil || (!isAuthEndpointPath(curURL.Path) && len(appCookies) > 0) {
			break
		}
		doc, err := goquery.NewDocumentFromReader(bytes.NewReader(curBody))
		if err != nil {
			break
		}
		method, targetURL, values, ok := nextHandoffAction(curURL, doc)
		if !ok {
			break
		}

		nextURL, nextStatus, nextBody, err := f.doAuthRequest(ctx, httpClient, method, targetURL, curURL, values)
		if err != nil {
			return err
		}
		curURL, curBody = nextURL, nextBody
		appCookies = collectCookieNames(jar, creds.BaseURL()+"/iserv/")

		f.logger.DebugContext(ctx, "iserv_auth_handoff",
			"step", step,
			"method", method,
			"target_url", targetURL,
			"final_url", safeURLString(curURL),
			"status", nextStatus,
			"app_cookies", appCookies,
		)
		if nextStatus >= 500 {
			return &UpstreamError{
				Kind:       KindUnavailable,
				Code:       "auth_handoff_upstream_error",
				Message:    "iserv server returned an error during oidc handoff",
				StatusCode: nextStatus,
				Details:    map[string]string{"status": strconv.Itoa(nextStatus)},
			}
		}
	}

	if len(appCookies) == 0 && isAuthEndpointPath(safeURLPath(curURL)) {
		return &UpstreamError{
			Kind:    KindUnauthorized,
			Code:    "auth_handoff_incomplete",
			Message: "iserv oidc authentication handoff did not establish an application session",
			Details: map[string]string{"final_url": safeURLString(curURL)},
		}
	}
	return nil
}

func nextHandoffAction(baseURL *url.URL, doc *goquery.Document) (string, string, url.Values, bool) {
	// 1. Check <meta http-equiv="refresh" content="0;url=...">
	var metaTarget string
	doc.Find("meta[http-equiv]").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if !strings.EqualFold(strings.TrimSpace(s.AttrOr("http-equiv", "")), "refresh") {
			return true
		}
		if ref := parseMetaRefreshURL(s.AttrOr("content", "")); ref != "" {
			if parsed, err := url.Parse(ref); err == nil {
				metaTarget = baseURL.ResolveReference(parsed).String()
				return false
			}
		}
		return true
	})
	if metaTarget != "" {
		return http.MethodGet, metaTarget, nil, true
	}

	// 2. Check non-password <form> (OIDC auto-post or consent form)
	var formMethod, actionURL string
	var vals url.Values
	foundForm := false
	doc.Find("form").EachWithBreak(func(_ int, form *goquery.Selection) bool {
		if form.Find(`input[type="password"]`).Length() > 0 {
			return true
		}
		actionURL = baseURL.String()
		if action := strings.TrimSpace(form.AttrOr("action", "")); action != "" {
			if ref, err := url.Parse(action); err == nil {
				actionURL = baseURL.ResolveReference(ref).String()
			}
		}
		formMethod = http.MethodGet
		if strings.EqualFold(strings.TrimSpace(form.AttrOr("method", "")), http.MethodPost) {
			formMethod = http.MethodPost
		}

		vals = url.Values{}
		form.Find("input[name]").Each(func(_ int, inp *goquery.Selection) {
			name := inp.AttrOr("name", "")
			if name == "" {
				return
			}
			switch strings.ToLower(strings.TrimSpace(inp.AttrOr("type", ""))) {
			case "hidden", "text", "":
				vals.Set(name, inp.AttrOr("value", ""))
			case "checkbox", "radio":
				if _, checked := inp.Attr("checked"); checked {
					vals.Set(name, cmp.Or(inp.AttrOr("value", ""), "on"))
				}
			}
		})
		if name, val, ok := pickApproveSubmit(form); ok {
			vals.Set(name, val)
		}
		if formMethod == http.MethodGet {
			if u, err := url.Parse(actionURL); err == nil {
				q := u.Query()
				for k, vs := range vals {
					for _, v := range vs {
						q.Set(k, v)
					}
				}
				u.RawQuery = q.Encode()
				actionURL = u.String()
			}
		}
		foundForm = true
		return false
	})
	if foundForm {
		return formMethod, actionURL, vals, true
	}

	// 3. Fallback: direct redirect link to /iserv/app/authentication/redirect
	var linkTarget string
	doc.Find("a[href]").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if strings.Contains(href, "/iserv/app/authentication/redirect") ||
			(strings.Contains(href, "code=") && strings.Contains(href, "state=")) {
			if ref, err := url.Parse(href); err == nil {
				linkTarget = baseURL.ResolveReference(ref).String()
				return false
			}
		}
		return true
	})
	if linkTarget != "" {
		return http.MethodGet, linkTarget, nil, true
	}
	return "", "", nil, false
}

func pickApproveSubmit(form *goquery.Selection) (string, string, bool) {
	bestName, bestVal, bestScore := "", "", 0
	consider := func(name, val string) {
		if name == "" {
			return
		}
		combined := strings.ToLower(name + " " + val)
		score := 1
		switch {
		case strings.Contains(combined, "deny") ||
			strings.Contains(combined, "cancel") ||
			strings.Contains(combined, "abort") ||
			strings.Contains(combined, "reject"):
			score = 0
		case strings.Contains(combined, "allow") ||
			strings.Contains(combined, "accept") ||
			strings.Contains(combined, "confirm") ||
			strings.Contains(combined, "yes") ||
			strings.Contains(combined, "authorize") ||
			strings.Contains(combined, "continue"):
			score = 2
		}
		if score > bestScore {
			bestName, bestVal, bestScore = name, val, score
		}
	}

	form.Find(`button[name], input[type="submit"][name]`).Each(func(_ int, s *goquery.Selection) {
		if goquery.NodeName(s) == "button" {
			if typ := strings.TrimSpace(s.AttrOr("type", "")); typ != "" && !strings.EqualFold(typ, "submit") {
				return
			}
		}
		consider(s.AttrOr("name", ""), s.AttrOr("value", ""))
	})
	return bestName, bestVal, bestScore > 0
}

func parseMetaRefreshURL(content string) string {
	idx := strings.Index(strings.ToLower(content), "url=")
	if idx < 0 {
		return ""
	}
	return strings.Trim(strings.TrimSpace(content[idx+4:]), `"'`)
}

func randomSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().UTC().Format("20060102150405.000")))
	}
	return hex.EncodeToString(b[:])
}

func formFieldNames(v url.Values) []string {
	names := make([]string, 0, len(v))
	for k := range v {
		names = append(names, k)
	}
	return names
}

func collectCookieNames(jar http.CookieJar, rawURLs ...string) []string {
	if jar == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var names []string
	for _, raw := range rawURLs {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		for _, c := range jar.Cookies(u) {
			if _, ok := seen[c.Name]; !ok {
				seen[c.Name] = struct{}{}
				names = append(names, c.Name)
			}
		}
	}
	return names
}
