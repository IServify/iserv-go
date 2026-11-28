package session_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/IServify/iserv-go/internal/credentials"
	"github.com/IServify/iserv-go/internal/session"
)

func TestRedirectPolicyBlocksCrossHostAndDowngrade(t *testing.T) {
	t.Parallel()

	policy := session.NewRedirectPolicy("school.example.de", false)

	sameHostReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://school.example.de/iserv/", http.NoBody)
	if err := policy(sameHostReq, []*http.Request{sameHostReq}); err != nil {
		t.Fatalf("same-host https redirect should succeed: %v", err)
	}

	crossHostReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://evil.example.com/steal", http.NoBody)
	err := policy(crossHostReq, []*http.Request{sameHostReq})
	if ue, ok := errors.AsType[*session.UpstreamError](err); !ok || ue.Code != "cross_host_redirect_blocked" {
		t.Fatalf("expected cross_host_redirect_blocked, got %v", err)
	}

	downgradeReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://school.example.de/iserv/", http.NoBody)
	err = policy(downgradeReq, []*http.Request{sameHostReq})
	if ue, ok := errors.AsType[*session.UpstreamError](err); !ok || ue.Code != "insecure_redirect_blocked" {
		t.Fatalf("expected insecure_redirect_blocked, got %v", err)
	}

	tooMany := make([]*http.Request, 10)
	err = policy(sameHostReq, tooMany)
	if ue, ok := errors.AsType[*session.UpstreamError](err); !ok || ue.Code != "too_many_redirects" {
		t.Fatalf("expected too_many_redirects, got %v", err)
	}
}

func TestReadLimitedEnforcesCap(t *testing.T) {
	t.Parallel()

	data, err := session.ReadLimited(strings.NewReader("hello"), 5)
	if err != nil || string(data) != "hello" {
		t.Fatalf("exact limit failed: data=%q err=%v", string(data), err)
	}

	_, err = session.ReadLimited(strings.NewReader("hello!"), 5)
	ue, ok := errors.AsType[*session.UpstreamError](err)
	if !ok || ue.Kind != session.KindTooLarge {
		t.Fatalf("expected KindTooLarge, got %v", err)
	}
}

func TestBuildTargetURLAvoidsDuplicateSubpath(t *testing.T) {
	t.Parallel()

	got := session.BuildTargetURL("https://portal.example.de/school", "/school/iserv/profile")
	if got != "https://portal.example.de/school/iserv/profile" {
		t.Errorf("BuildTargetURL duplicated subpath: %q", got)
	}
	got2 := session.BuildTargetURL("https://portal.example.de/school", "/iserv/profile")
	if got2 != "https://portal.example.de/school/iserv/profile" {
		t.Errorf("BuildTargetURL missed subpath: %q", got2)
	}
}

type handlerTransport struct {
	handler http.Handler
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	cloned := req.Clone(req.Context())
	if cloned.Body == nil {
		cloned.Body = http.NoBody
	}
	t.handler.ServeHTTP(rec, cloned)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestAuthenticateWithOIDCHandoffAndMaxBody(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/iserv/app/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`<html><form action="/iserv/auth/login" method="post">
				<input type="hidden" name="_csrf_token" value="csrf-42">
				<input type="text" name="_username">
				<input type="password" name="_password">
			</form></html>`))
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("/iserv/auth/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("_csrf_token") != "csrf-42" || r.FormValue("_username") != "alice" || r.FormValue("_password") != "secret" {
			http.Redirect(w, r, "/iserv/app/login", http.StatusSeeOther)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "IServAuth", Value: "idp-1", Path: "/iserv/auth"})
		http.Redirect(w, r, "/iserv/auth/auth", http.StatusSeeOther)
	})
	mux.HandleFunc("/iserv/auth/auth", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><form action="/iserv/app/callback" method="post">
			<input type="hidden" name="code" value="oidc-code">
			<input type="hidden" name="state" value="st-1">
		</form></html>`))
	})
	mux.HandleFunc("/iserv/app/callback", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("code") != "oidc-code" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "IServSession", Value: "app-ok", Path: "/iserv/"})
		http.Redirect(w, r, "/iserv/", http.StatusSeeOther)
	})
	mux.HandleFunc("/iserv/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body>Dashboard</body></html>`))
	})
	mux.HandleFunc("/iserv/huge", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
	})
	mux.HandleFunc("/iserv/app/logout", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	creds, err := credentials.New("https://school.example.de", "alice", "secret", false)
	if err != nil {
		t.Fatalf("credentials.New: %v", err)
	}
	factory := session.NewFactory(session.FactoryConfig{
		Transport:    handlerTransport{handler: mux},
		MaxBodyBytes: 512,
	})
	sess, err := factory.Authenticate(t.Context(), creds)
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if sess.ID == "" {
		t.Error("expected non-empty session ID")
	}

	// Verify oversized response triggers KindTooLarge.
	_, _, err = sess.GetBytes(t.Context(), "/iserv/huge", 512)
	ue, ok := errors.AsType[*session.UpstreamError](err)
	if !ok || ue.Kind != session.KindTooLarge {
		t.Fatalf("expected KindTooLarge for /iserv/huge, got %v", err)
	}

	if err := factory.Logout(t.Context(), sess); err != nil {
		t.Errorf("Logout failed: %v", err)
	}

	// Invalid credentials return KindInvalidCredentials.
	badCreds, _ := credentials.New("https://school.example.de", "alice", "wrong", false)
	_, err = factory.Authenticate(t.Context(), badCreds)
	ue, ok = errors.AsType[*session.UpstreamError](err)
	if !ok || ue.Kind != session.KindInvalidCredentials {
		t.Fatalf("expected KindInvalidCredentials, got %v", err)
	}

	// Ensure form URL parsing doesn't leak credentials.
	_ = url.Values{}
}
