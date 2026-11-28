package iserv_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/IServify/iserv-go"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func handlerTransport(h http.Handler) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		cloned := req.Clone(req.Context())
		if cloned.Body == nil {
			cloned.Body = http.NoBody
		}
		h.ServeHTTP(rec, cloned)
		resp := rec.Result()
		resp.Request = req
		return resp, nil
	})
}

func TestOptionValidation(t *testing.T) {
	t.Parallel()

	_, err := iserv.NewUnauthenticated(
		"school.example.de",
		"alice",
		"secret",
		iserv.WithTimeout(0),
		iserv.WithMaxBodyBytes(-5),
		iserv.WithHTTPTransport(nil),
		iserv.WithUserAgent("bad\nagent"),
	)
	if !errors.Is(err, iserv.ErrValidation) {
		t.Fatalf("expected ErrValidation, got %v", err)
	}

	_, err = iserv.NewUnauthenticated("http://127.0.0.1:8080", "alice", "secret")
	if !errors.Is(err, iserv.ErrInvalidDomain) {
		t.Fatalf("expected ErrInvalidDomain for http without AllowInsecureHTTP, got %v", err)
	}

	_, err = iserv.New(nil, "school.example.de", "alice", "secret") //nolint:staticcheck // testing nil context guard
	if !errors.Is(err, iserv.ErrValidation) {
		t.Fatalf("expected ErrValidation for nil context, got %v", err)
	}
}

func TestEndToEndAllServicesAndSubpath(t *testing.T) {
	t.Parallel()

	const (
		host   = "https://school.example.de"
		prefix = "/campus"
	)
	mux := newMockIServMux(prefix, nil)

	client, err := iserv.New(
		t.Context(),
		host+prefix+"/iserv/app/login",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(mux)),
		iserv.WithUserAgent("iserv-go-test/1.0"),
	)
	if err != nil {
		t.Fatalf("iserv.New failed: %v", err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })

	if got := client.BaseURL(); got != host+prefix {
		t.Errorf("BaseURL() = %q, want %q", got, host+prefix)
	}
	if client.Username() != "alice" {
		t.Errorf("Username() = %q", client.Username())
	}

	// 1. Profile + Avatar
	prof, err := client.Profile.Get(t.Context())
	if err != nil {
		t.Fatalf("Profile.Get: %v", err)
	}
	if prof.FullName != "Alice Example" || prof.Email != "alice@school.example" || len(prof.Groups) != 1 {
		t.Errorf("unexpected profile: %+v", prof)
	}
	avatar, err := client.Profile.Avatar(t.Context())
	if err != nil || avatar.ContentType != "image/png" || len(avatar.Data) == 0 {
		t.Fatalf("Profile.Avatar = (%+v, %v)", avatar, err)
	}

	// 2. Email Folders + List + Get
	folders, err := client.Email.Folders(t.Context())
	if err != nil || len(folders) != 2 {
		t.Fatalf("Email.Folders = (%+v, %v)", folders, err)
	}
	page, err := client.Email.List(t.Context(), iserv.EmailListOptions{Folder: "INBOX", Limit: 10})
	if err != nil || len(page.Items) != 2 || page.Meta.Total != 2 {
		t.Fatalf("Email.List = (%+v, %v)", page, err)
	}
	detail, err := client.Email.Get(t.Context(), "INBOX", "101")
	if err != nil || detail.TextBody != "Hello Alice" || len(detail.Attachments) != 1 {
		t.Fatalf("Email.Get = (%+v, %v)", detail, err)
	}

	// 3. Files List + DownloadTo
	entries, err := client.Files.List(t.Context(), "/")
	if err != nil || len(entries) != 1 || entries[0].Name != "syllabus.txt" {
		t.Fatalf("Files.List = (%+v, %v)", entries, err)
	}
	var buf bytes.Buffer
	n, err := client.Files.DownloadTo(t.Context(), "/syllabus.txt", &buf)
	if err != nil || n != int64(len("Course syllabus")) || buf.String() != "Course syllabus" {
		t.Fatalf("Files.DownloadTo = (%d, %q, %v)", n, buf.String(), err)
	}

	// 4. Groups List + Get
	groups, err := client.Groups.List(t.Context())
	if err != nil || len(groups) != 1 || groups[0].ID != "10a" {
		t.Fatalf("Groups.List = (%+v, %v)", groups, err)
	}
	grpDetail, err := client.Groups.Get(t.Context(), "10a")
	if err != nil || grpDetail.Name != "Class 10A" || len(grpDetail.Members) != 1 {
		t.Fatalf("Groups.Get = (%+v, %v)", grpDetail, err)
	}

	// 5. Calendar List + Events
	sources, err := client.Calendar.List(t.Context())
	if err != nil || len(sources) != 1 {
		t.Fatalf("Calendar.List = (%+v, %v)", sources, err)
	}
	events, err := client.Calendar.Events(t.Context(), iserv.CalendarEventsOptions{
		Start: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 4, 30, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || len(events) != 1 || events[0].Title != "Parent Evening" {
		t.Fatalf("Calendar.Events = (%+v, %v)", events, err)
	}

	// 6. Tasks List (all = concurrent current + past) + Get
	tasks, err := client.Tasks.List(t.Context(), iserv.TaskStatusAll)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("Tasks.List(all) = (%+v, %v)", tasks, err)
	}
	taskDetail, err := client.Tasks.Get(t.Context(), "42")
	if err != nil || taskDetail.Title != "Algebra Sheet" || taskDetail.Author != "Mr. Euler" {
		t.Fatalf("Tasks.Get = (%+v, %v)", taskDetail, err)
	}

	// 7. Notifications List + MarkRead + MarkAllRead
	notifs, err := client.Notifications.List(t.Context())
	if err != nil || len(notifs) != 1 || notifs[0].ID != "n-1" {
		t.Fatalf("Notifications.List = (%+v, %v)", notifs, err)
	}
	if err := client.Notifications.MarkRead(t.Context(), "n-1"); err != nil {
		t.Fatalf("Notifications.MarkRead: %v", err)
	}
	if err := client.Notifications.MarkAllRead(t.Context()); err != nil {
		t.Fatalf("Notifications.MarkAllRead: %v", err)
	}

	// 8. Directory SearchUsers
	users, err := client.Directory.SearchUsers(t.Context(), "bob")
	if err != nil || len(users) != 1 || users[0].Email != "bob@school.example" {
		t.Fatalf("Directory.SearchUsers = (%+v, %v)", users, err)
	}
}

func TestSingleFlightConcurrentLoginAndAutoReauth(t *testing.T) {
	t.Parallel()

	var loginPosts atomic.Int32
	var expireNextProfile atomic.Bool
	mux := newMockIServMux("", &mockHooks{
		onLoginPost: func() {
			time.Sleep(15 * time.Millisecond)
			loginPosts.Add(1)
		},
		shouldExpireProfile: func() bool {
			return expireNextProfile.Swap(false)
		},
	})

	client, err := iserv.NewUnauthenticated(
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(mux)),
	)
	if err != nil {
		t.Fatalf("NewUnauthenticated: %v", err)
	}

	// Launch 16 concurrent calls against an unauthenticated client; single-flight
	// must coalesce them into a single login POST.
	const workers = 16
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			_, callErr := client.Profile.Get(t.Context())
			errs <- callErr
		})
	}
	wg.Wait()
	close(errs)
	for callErr := range errs {
		if callErr != nil {
			t.Fatalf("concurrent Profile.Get failed: %v", callErr)
		}
	}
	if got := loginPosts.Load(); got != 1 {
		t.Fatalf("initial coalesced login POST count = %d, want 1", got)
	}

	// Force session expiry on the next request and verify auto-reauth succeeds transparently.
	expireNextProfile.Store(true)
	prof, err := client.Profile.Get(t.Context())
	if err != nil || prof.FullName != "Alice Example" {
		t.Fatalf("auto-reauth Profile.Get = (%+v, %v)", prof, err)
	}
	if got := loginPosts.Load(); got != 2 {
		t.Fatalf("post-reauth login POST count = %d, want 2", got)
	}
}

func TestTimeoutDeterministicWithSynctest(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		hangingRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		client, err := iserv.NewUnauthenticated(
			"school.example.de",
			"alice",
			"secret",
			iserv.WithHTTPTransport(hangingRT),
			iserv.WithTimeout(5*time.Second),
		)
		if err != nil {
			t.Fatalf("NewUnauthenticated: %v", err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		_, err = client.Profile.Get(ctx)
		if !errors.Is(err, iserv.ErrUpstreamUnavailable) {
			t.Fatalf("expected ErrUpstreamUnavailable on virtual timeout, got %v", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected wrapped context.DeadlineExceeded, got %v", err)
		}
	})
}

func TestJSONOmitZeroTimeFields(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(iserv.EmailSummary{UID: "1", Folder: "INBOX", Subject: "Hi"})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), `"date"`) {
		t.Errorf("zero Date should be omitted via omitzero, got %s", string(raw))
	}

	rawEv, err := json.Marshal(iserv.CalendarEvent{ID: "1", Title: "Meeting"})
	if err != nil {
		t.Fatalf("json.Marshal event: %v", err)
	}
	if strings.Contains(string(rawEv), `"start"`) || strings.Contains(string(rawEv), `"end"`) {
		t.Errorf("zero Start/End should be omitted via omitzero, got %s", string(rawEv))
	}
}

func TestNewLoggerRedactsPasswordAndIsRaceSafe(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := iserv.NewLogger(&buf, slog.LevelDebug)

	mux := newMockIServMux("", nil)
	// Failed auth with a distinct secret must also never leak the password.
	_, _ = iserv.New(
		t.Context(),
		"school.example.de",
		"alice",
		"wrong-secret-pass",
		iserv.WithHTTPTransport(handlerTransport(mux)),
		iserv.WithLogger(logger),
	)

	client, err := iserv.New(
		t.Context(),
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(mux)),
		iserv.WithLogger(logger),
	)
	if err != nil {
		t.Fatalf("iserv.New with pnmd logger failed: %v", err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, _ = client.Profile.Get(t.Context())
			logger.Info("concurrent log check", "user", "alice")
		})
	}
	wg.Wait()

	out := buf.String()
	if out == "" {
		t.Fatal("expected pnmd logger to produce output")
	}
	if strings.Contains(out, "wrong-secret-pass") || strings.Contains(out, "=secret") {
		t.Fatalf("logger output leaked password: %s", out)
	}
}

type mockHooks struct {
	onLoginPost         func()
	shouldExpireProfile func() bool
}

func newMockIServMux(prefix string, hooks *mockHooks) *http.ServeMux {
	mux := http.NewServeMux()
	p := func(s string) string { return prefix + s }

	requireSession := func(w http.ResponseWriter, r *http.Request) bool {
		c, err := r.Cookie("IServSession")
		if err != nil || c.Value != "valid-session" {
			http.Redirect(w, r, p("/iserv/app/login"), http.StatusSeeOther)
			return false
		}
		return true
	}

	mux.HandleFunc(p("/iserv/app/login"), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`<html><form action="` + p("/iserv/app/login") + `" method="post">
				<input type="hidden" name="_csrf_token" value="tok">
				<input type="text" name="_username">
				<input type="password" name="_password">
			</form></html>`))
			return
		}
		if hooks != nil && hooks.onLoginPost != nil {
			hooks.onLoginPost()
		}
		_ = r.ParseForm()
		if r.FormValue("_username") != "alice" || r.FormValue("_password") != "secret" {
			http.Redirect(w, r, p("/iserv/app/login"), http.StatusSeeOther)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "IServSession", Value: "valid-session", Path: "/"})
		http.Redirect(w, r, p("/iserv/"), http.StatusSeeOther)
	})

	mux.HandleFunc(p("/iserv/"), func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body>Home</body></html>`))
	})

	mux.HandleFunc(p("/iserv/app/logout"), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc(p("/iserv/profile"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		if hooks != nil && hooks.shouldExpireProfile != nil && hooks.shouldExpireProfile() {
			http.Redirect(w, r, p("/iserv/app/login"), http.StatusSeeOther)
			return
		}
		_, _ = w.Write([]byte(`<html><body>
			<h1 class="profile-name">Alice Example</h1>
			<table>
				<tr><th>Account</th><td>alice</td></tr>
				<tr><th>E-Mail</th><td>alice@school.example</td></tr>
			</table>
			<a href="/iserv/groups/show/10a">Class 10A</a>
		</body></html>`))
	})

	mux.HandleFunc(p("/iserv/profile/avatar/alice"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	})

	mux.HandleFunc(p("/iserv/mail/api/folder/list"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`[{"path":"INBOX","name":"Inbox","unread":1,"total":2},{"path":"Sent","name":"Sent","unread":0,"total":5}]`))
	})

	mux.HandleFunc(p("/iserv/mail/api/message/list"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"total":2,"data":[
			{"uid":"101","subject":"Welcome","from":"Teacher <teacher@school.example>","date":"2026-04-01T08:00:00Z","seen":false,"hasAttachments":true},
			{"uid":"102","subject":"Schedule","from":"Office <office@school.example>","date":"2026-04-02T09:00:00Z","seen":true}
		]}`))
	})

	mux.HandleFunc(p("/iserv/mail/api/message"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"uid":"101","subject":"Welcome","from":"Teacher <teacher@school.example>","textBody":"Hello Alice","attachments":[{"id":"a1","filename":"info.pdf","size":512}]}`))
	})

	mux.HandleFunc(p("/webdav/"), func(w http.ResponseWriter, r *http.Request) {
		u, pw, ok := r.BasicAuth()
		if !ok || u != "alice" || pw != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == "PROPFIND" {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">
				<D:response><D:href>` + p("/webdav/") + `</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
				<D:response><D:href>` + p("/webdav/syllabus.txt") + `</D:href><D:propstat><D:prop><D:displayname>syllabus.txt</D:displayname><D:getcontentlength>15</D:getcontentlength><D:getcontenttype>text/plain</D:getcontenttype><D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
			</D:multistatus>`))
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "syllabus.txt") {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "Course syllabus")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	mux.HandleFunc(p("/iserv/groups"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`<html><table>
			<thead><tr><th>Name</th><th>Description</th><th>Members</th></tr></thead>
			<tbody><tr><td><a href="/iserv/groups/show/10a">Class 10A</a></td><td>Homeroom</td><td>24</td></tr></tbody>
		</table></html>`))
	})

	mux.HandleFunc(p("/iserv/groups/show/10a"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`<html><h1>Class 10A</h1><table>
			<thead><tr><th>Name</th><th>Username</th><th>Role</th></tr></thead>
			<tbody><tr><td>Alice Example</td><td>alice</td><td>Student</td></tr></tbody>
		</table></html>`))
	})

	mux.HandleFunc(p("/iserv/calendar/api/eventsources"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`[{"id":"cal-1","name":"School","color":"#3366ff","editable":false}]`))
	})

	mux.HandleFunc(p("/iserv/calendar/api/feed"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`[{"id":"e1","calendarId":"cal-1","title":"Parent Evening","start":"2026-04-10T17:00:00Z","end":"2026-04-10T19:00:00Z"}]`))
	})

	mux.HandleFunc(p("/iserv/exercise"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		if r.URL.Query().Get("filter[status]") == "past" {
			_, _ = w.Write([]byte(`<html><table>
				<thead><tr><th>Title</th><th>Start</th><th>Due</th><th>Tags</th><th>Done</th><th>Reviewed</th></tr></thead>
				<tbody>
					<tr><td><a href="/iserv/exercise/show/42">Algebra Sheet</a></td><td>2026-03-01</td><td>2026-03-10</td><td>Math</td><td>No</td><td>No</td></tr>
					<tr><td><a href="/iserv/exercise/show/41">Essay</a></td><td>2026-02-01</td><td>2026-02-15</td><td>English</td><td>Yes</td><td>Yes</td></tr>
				</tbody>
			</table></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><table>
			<thead><tr><th>Title</th><th>Start</th><th>Due</th><th>Tags</th><th>Done</th><th>Reviewed</th></tr></thead>
			<tbody>
				<tr><td><a href="/iserv/exercise/show/42">Algebra Sheet</a></td><td>2026-03-01</td><td>2026-03-10</td><td>Math</td><td>No</td><td>No</td></tr>
			</tbody>
		</table></html>`))
	})

	mux.HandleFunc(p("/iserv/exercise/show/42"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`<html>
			<h1>Algebra Sheet - Exercises</h1>
			<dl><dt>Author</dt><dd>Mr. Euler</dd></dl>
			<div class="exercise-description">Solve problems 1-10.</div>
			<a href="/iserv/exercise/file/42/sheet.pdf" download>sheet.pdf</a>
		</html>`))
	})

	mux.HandleFunc(p("/iserv/app/notifications"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`[{"id":"n-1","module":"exercise","title":"New assignment","message":"Algebra Sheet posted","unread":true}]`))
	})
	mux.HandleFunc(p("/iserv/app/notifications/n-1/read"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc(p("/iserv/app/notifications/read-all"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc(p("/iserv/autocomplete/api/autocomplete"), func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"value":"userid:bob","text":"Bob Teacher <bob@school.example>","extra":"Math, Teacher"}]}`))
	})

	return mux
}
