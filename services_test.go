package iserv_test

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IServify/iserv-go"
)

func TestEmailAllIteratorPaginationAndEarlyBreak(t *testing.T) {
	t.Parallel()

	var listCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/iserv/app/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`<form action="/iserv/app/login" method="post"><input name="_username"><input type="password" name="_password"></form>`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "IServSession", Value: "ok", Path: "/"})
		http.Redirect(w, r, "/iserv/", http.StatusSeeOther)
	})
	mux.HandleFunc("/iserv/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`ok`))
	})
	mux.HandleFunc("/iserv/mail/api/message/list", func(w http.ResponseWriter, r *http.Request) {
		listCalls.Add(1)
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		switch start {
		case 0:
			_, _ = w.Write([]byte(`{"total":4,"data":[{"uid":"1","subject":"One"},{"uid":"2","subject":"Two"}]}`))
		case 2:
			_, _ = w.Write([]byte(`{"total":4,"data":[{"uid":"3","subject":"Three"},{"uid":"4","subject":"Four"}]}`))
		default:
			_, _ = w.Write([]byte(`{"total":4,"data":[]}`))
		}
	})

	client, err := iserv.New(
		t.Context(),
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(mux)),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Full pagination across 2 pages.
	var got []string
	for msg, iterErr := range client.Email.All(t.Context(), iserv.EmailListOptions{Limit: 2}) {
		if iterErr != nil {
			t.Fatalf("Email.All error: %v", iterErr)
		}
		got = append(got, msg.UID)
	}
	if len(got) != 4 || got[0] != "1" || got[3] != "4" {
		t.Fatalf("Email.All items = %v, want [1 2 3 4]", got)
	}
	if listCalls.Load() != 2 {
		t.Errorf("full pagination made %d calls, want 2", listCalls.Load())
	}

	// Early break stops before fetching page 2.
	listCalls.Store(0)
	var early []string
	for msg, iterErr := range client.Email.All(t.Context(), iserv.EmailListOptions{Limit: 2}) {
		if iterErr != nil {
			t.Fatalf("Email.All early error: %v", iterErr)
		}
		early = append(early, msg.UID)
		if len(early) == 1 {
			break
		}
	}
	if len(early) != 1 || listCalls.Load() != 1 {
		t.Errorf("early break got %v with %d calls, want 1 item and 1 call", early, listCalls.Load())
	}
}

func TestServiceValidationAndFallbacks(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/iserv/app/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`<form action="/iserv/app/login" method="post"><input name="_username"><input type="password" name="_password"></form>`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "IServSession", Value: "ok", Path: "/"})
		http.Redirect(w, r, "/iserv/", http.StatusSeeOther)
	})
	mux.HandleFunc("/iserv/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })

	// Groups HTML returns 403; /webdav/Groups returns 404; /webdav/Gruppen succeeds.
	mux.HandleFunc("/iserv/groups", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) })
	mux.HandleFunc("/webdav/Groups/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	mux.HandleFunc("/webdav/Gruppen/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">
			<D:response><D:href>/webdav/Gruppen/</D:href><D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
			<D:response><D:href>/webdav/Gruppen/Mathe%20LK/</D:href><D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:displayname>Mathe LK</D:displayname><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>
		</D:multistatus>`))
	})

	// Notifications JSON routes 404; HTML fallback succeeds.
	mux.HandleFunc("/iserv/notification", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><ul><li class="notification-item unread" data-id="html-9"><a href="/iserv/mail">Unread Mail</a></li></ul></html>`))
	})

	// Calendar feed 404; eventsources returns per-source feed.
	mux.HandleFunc("/iserv/calendar/api/eventsources", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"src-a","name":"Class","url":"/iserv/calendar/api/source/src-a"}]`))
	})
	mux.HandleFunc("/iserv/calendar/api/source/src-a", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"ev-99","title":"Biology Lab","start":"2026-05-02"}]`))
	})

	// Directory falls back to HTML addressbook.
	mux.HandleFunc("/iserv/addressbook/public", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><table>
			<thead><tr><th>Name</th><th>Account</th><th>E-Mail</th></tr></thead>
			<tbody><tr><td>Clara Curie</td><td>clara.curie</td><td>clara.curie@school.example</td></tr></tbody>
		</table></html>`))
	})

	client, err := iserv.New(
		t.Context(),
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(mux)),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Validation checks across services.
	if _, err := client.Email.List(t.Context(), iserv.EmailListOptions{OrderBy: "invalid"}); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for invalid OrderBy, got %v", err)
	}
	if _, err := client.Email.Get(t.Context(), "INBOX", "../bad"); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for bad UID, got %v", err)
	}
	if _, err := client.Files.List(t.Context(), "/../etc"); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for path traversal, got %v", err)
	}
	if _, err := client.Files.DownloadTo(t.Context(), "/a.txt", nil); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for nil writer, got %v", err)
	}
	if _, err := client.Groups.Get(t.Context(), "../bad"); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for bad group id, got %v", err)
	}
	if _, err := client.Tasks.List(t.Context(), iserv.TaskStatus("bogus")); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for bad task status, got %v", err)
	}
	if _, err := client.Tasks.Get(t.Context(), ".."); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for bad task id, got %v", err)
	}
	if _, err := client.Calendar.Events(t.Context(), iserv.CalendarEventsOptions{
		Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC),
	}); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for >366 day range, got %v", err)
	}
	if _, err := client.Directory.SearchUsers(t.Context(), "   "); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("expected ErrValidation for empty query, got %v", err)
	}

	// Fallback checks.
	groups, err := client.Groups.List(t.Context())
	if err != nil || len(groups) != 1 || groups[0].Name != "Mathe LK" {
		t.Fatalf("Groups WebDAV /Gruppen fallback = (%+v, %v)", groups, err)
	}

	notifs, err := client.Notifications.List(t.Context())
	if err != nil || len(notifs) != 1 || notifs[0].ID != "html-9" || notifs[0].Read {
		t.Fatalf("Notifications HTML fallback = (%+v, %v)", notifs, err)
	}

	events, err := client.Calendar.Events(t.Context(), iserv.CalendarEventsOptions{
		Start: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || len(events) != 1 || !events[0].AllDay || events[0].CalendarID != "src-a" {
		t.Fatalf("Calendar per-source fallback = (%+v, %v)", events, err)
	}

	users, err := client.Directory.SearchUsers(t.Context(), "clara")
	if err != nil || len(users) != 1 || users[0].Account != "clara.curie" {
		t.Fatalf("Directory HTML fallback = (%+v, %v)", users, err)
	}

	// Verify DownloadTo rejects traversal before hitting network.
	var dst bytes.Buffer
	if _, err := client.Files.DownloadTo(t.Context(), "/../secret", &dst); !errors.Is(err, iserv.ErrValidation) {
		t.Errorf("DownloadTo traversal expected ErrValidation, got %v", err)
	}
}

func TestTasksGetHorizontalMetadataTable(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/iserv/app/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`<form action="/iserv/app/login" method="post"><input name="_username"><input type="password" name="_password"></form>`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "IServSession", Value: "ok", Path: "/"})
		http.Redirect(w, r, "/iserv/", http.StatusSeeOther)
	})
	mux.HandleFunc("/iserv/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/iserv/exercise/show/42", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>
<head><title>Praktikumsbericht 2 - Exercises - rbbk-do.de</title></head>
<body>
<div class="panel panel-default">
  <div class="panel-body">Abgabe des 2. Praktikumsberichts als pdf-Datei. Infos siehe Taskcard</div>
  <div class="col-md-6">
    <div class="panel-body">
      <table class="table table-condensed b0 mb-0">
        <thead>
          <tr>
            <th class="pl-0">Created by</th>
            <th>Start date</th>
            <th>Deadline</th>
          </tr>
        </thead>
        <tbody>
          <tr>
            <td class="bt0 pt-0 pl-0">
              <img class="legacy-icon" alt="" src="/iserv/img/default/16/act-user.png">
              <a class="mailto" href="mailto:klammt@rbbk-do.de" data-name="Stephan Klammt">Stephan Klammt</a>
            </td>
            <td class="bt0 pt-0">11/15/2026 12:46 PM</td>
            <td class="bt0 pt-0"><ul class="list-unstyled">
              <li>1/12/2027 11:46 PM</li>
              <li class="text-small text-secondary"><span class="timeAgo" data-date="2027-01-12T23:46:00+01:00">1/12/2027 11:46 PM</span></li>
            </ul></td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</div>
<div class="panel panel-default">
  <div class="panel-heading"><h3 class="panel-title">Submission</h3></div>
</div>
</body></html>`))
	})

	client, err := iserv.New(
		t.Context(),
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(mux)),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	detail, err := client.Tasks.Get(t.Context(), "42")
	if err != nil {
		t.Fatalf("Tasks.Get: %v", err)
	}
	if detail.Title != "Praktikumsbericht 2" {
		t.Errorf("Title = %q, want %q", detail.Title, "Praktikumsbericht 2")
	}
	if detail.Author != "Stephan Klammt" {
		t.Errorf("Author = %q, want %q", detail.Author, "Stephan Klammt")
	}
	if detail.StartDate != "11/15/2026 12:46 PM" {
		t.Errorf("StartDate = %q, want %q", detail.StartDate, "11/15/2026 12:46 PM")
	}
	if detail.DueDate != "1/12/2027 11:46 PM" {
		t.Errorf("DueDate = %q, want %q", detail.DueDate, "1/12/2027 11:46 PM")
	}
	if detail.Description != "Abgabe des 2. Praktikumsberichts als pdf-Datei. Infos siehe Taskcard" {
		t.Errorf("Description = %q", detail.Description)
	}
}

func BenchmarkProfileGetMock(b *testing.B) {
	client, err := iserv.New(
		b.Context(),
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(newMockIServMux("", nil))),
	)
	if err != nil {
		b.Fatalf("New: %v", err)
	}

	b.ReportAllocs()
	for b.Loop() {
		prof, getErr := client.Profile.Get(b.Context())
		if getErr != nil || prof.Username != "alice" {
			b.Fatalf("Profile.Get failed: %+v, %v", prof, getErr)
		}
	}
}

func BenchmarkEmailListMock(b *testing.B) {
	client, err := iserv.New(
		b.Context(),
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(newMockIServMux("", nil))),
	)
	if err != nil {
		b.Fatalf("New: %v", err)
	}

	b.ReportAllocs()
	for b.Loop() {
		page, listErr := client.Email.List(b.Context(), iserv.EmailListOptions{Folder: "INBOX", Limit: 20})
		if listErr != nil || len(page.Items) != 2 {
			b.Fatalf("Email.List failed: %+v, %v", page, listErr)
		}
	}
}
