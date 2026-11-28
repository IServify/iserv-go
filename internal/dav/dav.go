// Package dav integrates IServ RFC 4918 WebDAV, RFC 4791 CalDAV/iCal, and
// RFC 6352 CardDAV/vCard endpoints using github.com/emersion/go-webdav,
// go-ical, and go-vcard with XXE and bounded-body hardening.
package dav

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-webdav"

	"github.com/IServify/iserv-go/internal/session"
)

// ErrUnsafeXML is returned when an XML document contains disallowed DOCTYPE or ENTITY declarations.
var ErrUnsafeXML = errors.New("xml contains disallowed doctype or entity declaration")

// WebDAVEntry describes a single file or directory returned by IServ WebDAV PROPFIND.
type WebDAVEntry struct {
	Href        string
	Path        string
	Name        string
	IsDir       bool
	Size        int64
	ContentType string
	ModifiedAt  *time.Time
	ETag        string
}

// CheckSafeXML rejects XML payloads containing DOCTYPE or ENTITY declarations
// to guard against XXE and entity-expansion attacks.
func CheckSafeXML(raw []byte) error {
	upper := bytes.ToUpper(raw)
	if bytes.Contains(upper, []byte("<!DOCTYPE")) || bytes.Contains(upper, []byte("<!ENTITY")) {
		return ErrUnsafeXML
	}
	return nil
}

// SanitizePath normalizes a WebDAV path and rejects null bytes and '..' traversal segments.
func SanitizePath(raw string, allowRoot bool) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", &session.UpstreamError{
			Kind:    session.KindValidation,
			Code:    "invalid_path",
			Message: "path contains null byte",
			Details: map[string]string{"field": "path"},
		}
	}
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	for seg := range strings.SplitSeq(normalized, "/") {
		if seg == ".." {
			return "", &session.UpstreamError{
				Kind:    session.KindValidation,
				Code:    "invalid_path",
				Message: "path traversal ('..') is not allowed",
				Details: map[string]string{"field": "path"},
			}
		}
	}
	if normalized == "" || normalized == "." {
		if allowRoot {
			return "/", nil
		}
		return "", &session.UpstreamError{
			Kind:    session.KindValidation,
			Code:    "missing_path",
			Message: "file path is required",
			Details: map[string]string{"field": "path"},
		}
	}
	cleaned := path.Clean("/" + normalized)
	if cleaned == "." {
		cleaned = "/"
	}
	if cleaned == "/" && !allowRoot {
		return "", &session.UpstreamError{
			Kind:    session.KindValidation,
			Code:    "invalid_file_path",
			Message: "file path cannot be root directory",
			Details: map[string]string{"field": "path"},
		}
	}
	return cleaned, nil
}

// safeDAVClient wraps a session HTTPClient for emersion/go-webdav clients:
// adds Basic Auth & User-Agent, enforces MaxBodyBytes, blocks XXE XML, and maps HTTP errors.
type safeDAVClient struct {
	sess *session.Session
}

// Do executes an authenticated DAV HTTP request with XXE and response size guards.
func (c safeDAVClient) Do(req *http.Request) (*http.Response, error) {
	req.SetBasicAuth(c.sess.Credentials.Username, c.sess.Credentials.Password)
	req.Header.Set("User-Agent", cmp.Or(c.sess.UserAgent, session.DefaultUserAgent))

	resp, err := c.sess.HTTPClient.Do(req) // #nosec G704 -- target URL is validated against school host and redirect policy
	if err != nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindUnavailable,
			Code:    "dav_unreachable",
			Message: "failed to reach iserv dav endpoint",
			URL:     req.URL.String(),
			Cause:   err,
		}
	}
	if err := session.MapStatus(resp.StatusCode, req.URL.String()); err != nil {
		session.DrainAndClose(resp.Body)
		return nil, err
	}

	raw, readErr := session.ReadLimited(resp.Body, c.sess.MaxBody())
	session.DrainAndClose(resp.Body)
	if readErr != nil {
		return nil, wrapDAVReadErr("dav_read_error", "failed to read dav response", readErr)
	}
	if err := CheckSafeXML(raw); err != nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindProtocol,
			Code:    "dav_unsafe_xml",
			Message: err.Error(),
			Cause:   err,
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return resp, nil
}

func wrapDAVReadErr(code, msg string, err error) error {
	if session.HasKind(err, session.KindTooLarge) {
		return err
	}
	return &session.UpstreamError{
		Kind:    session.KindProtocol,
		Code:    code,
		Message: msg,
		Cause:   err,
	}
}

// ListWebDAV performs a Depth: 1 PROPFIND against /webdav/<dirPath> via emersion/go-webdav.
func ListWebDAV(ctx context.Context, sess *session.Session, dirPath string) ([]WebDAVEntry, error) {
	if sess == nil || sess.HTTPClient == nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindUnauthorized,
			Code:    "unauthorized",
			Message: "no active session",
		}
	}
	cleanPath, err := SanitizePath(dirPath, true)
	if err != nil {
		return nil, err
	}

	endpoint := strings.TrimRight(sess.Credentials.BaseURL(), "/") + "/webdav/"
	client, err := webdav.NewClient(safeDAVClient{sess: sess}, endpoint)
	if err != nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindProtocol,
			Code:    "webdav_client_error",
			Message: "failed to create webdav client",
			Cause:   err,
		}
	}

	reqPath := strings.TrimPrefix(cleanPath, "/")
	if reqPath != "" && !strings.HasSuffix(reqPath, "/") {
		reqPath += "/"
	}
	infos, err := client.ReadDir(ctx, reqPath, false)
	if err != nil {
		if _, ok := errors.AsType[*session.UpstreamError](err); ok {
			return nil, err
		}
		return nil, &session.UpstreamError{
			Kind:    session.KindProtocol,
			Code:    "webdav_list_error",
			Message: "failed to list webdav directory",
			Cause:   err,
		}
	}

	return mapWebDAVEntries(infos, cleanPath), nil
}

func mapWebDAVEntries(infos []webdav.FileInfo, requestedDir string) []WebDAVEntry {
	normRequested := strings.TrimRight(requestedDir, "/")
	if normRequested == "" {
		normRequested = "/"
	}

	entries := make([]WebDAVEntry, 0, len(infos))
	for _, info := range infos {
		entryPath := extractRelativeWebDAVPath(info.Path)
		normEntry := strings.TrimRight(entryPath, "/")
		if normEntry == "" {
			normEntry = "/"
		}
		if normEntry == normRequested {
			continue
		}

		var modAt *time.Time
		if !info.ModTime.IsZero() {
			utc := info.ModTime.UTC()
			modAt = &utc
		}
		entries = append(entries, WebDAVEntry{
			Href:        info.Path,
			Path:        normEntry,
			Name:        path.Base(normEntry),
			IsDir:       info.IsDir,
			Size:        info.Size,
			ContentType: strings.TrimSpace(info.MIMEType),
			ModifiedAt:  modAt,
			ETag:        strings.Trim(strings.TrimSpace(info.ETag), `"`),
		})
	}

	slices.SortFunc(entries, func(a, b WebDAVEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return entries
}

// DownloadWebDAV opens a live download stream for filePath from IServ WebDAV.
// Callers must close the returned [io.ReadCloser].
func DownloadWebDAV(
	ctx context.Context,
	sess *session.Session,
	filePath string,
) (io.ReadCloser, string, int64, string, error) {
	if sess == nil || sess.HTTPClient == nil {
		return nil, "", 0, "", &session.UpstreamError{
			Kind:    session.KindUnauthorized,
			Code:    "unauthorized",
			Message: "no active session",
		}
	}
	cleanPath, err := SanitizePath(filePath, false)
	if err != nil {
		return nil, "", 0, "", err
	}

	targetURL := buildWebDAVURL(sess.Credentials.BaseURL(), cleanPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, http.NoBody)
	if err != nil {
		return nil, "", 0, "", &session.UpstreamError{
			Kind:    session.KindProtocol,
			Code:    "webdav_request_error",
			Message: "failed to create webdav get request",
			Cause:   err,
		}
	}
	req.SetBasicAuth(sess.Credentials.Username, sess.Credentials.Password)
	req.Header.Set("User-Agent", cmp.Or(sess.UserAgent, session.DefaultUserAgent))

	resp, err := sess.HTTPClient.Do(req)
	if err != nil {
		return nil, "", 0, "", &session.UpstreamError{
			Kind:    session.KindUnavailable,
			Code:    "webdav_unreachable",
			Message: "failed to reach iserv webdav endpoint",
			URL:     targetURL,
			Cause:   err,
		}
	}
	if err := session.MapStatus(resp.StatusCode, targetURL); err != nil {
		session.DrainAndClose(resp.Body)
		return nil, "", 0, "", err
	}

	ct := cmp.Or(strings.TrimSpace(resp.Header.Get("Content-Type")), "application/octet-stream")
	return resp.Body, ct, resp.ContentLength, path.Base(cleanPath), nil
}

func buildWebDAVURL(baseURL, cleanPath string) string {
	trimmedBase := strings.TrimRight(baseURL, "/")
	if cleanPath == "/" {
		return trimmedBase + "/webdav/"
	}
	parts := strings.Split(strings.TrimPrefix(cleanPath, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return trimmedBase + "/webdav/" + strings.Join(parts, "/")
}

func extractRelativeWebDAVPath(rawPath string) string {
	if strings.HasPrefix(rawPath, "http://") || strings.HasPrefix(rawPath, "https://") {
		if u, err := url.Parse(rawPath); err == nil {
			rawPath = u.EscapedPath()
		}
	}
	if decoded, err := url.PathUnescape(rawPath); err == nil {
		rawPath = decoded
	}
	if idx := strings.Index(strings.ToLower(rawPath), "/webdav"); idx >= 0 {
		rawPath = rawPath[idx+len("/webdav"):]
	}
	if rawPath == "" {
		return "/"
	}
	return path.Clean("/" + rawPath)
}
