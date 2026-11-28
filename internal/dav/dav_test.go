package dav_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IServify/iserv-go/internal/credentials"
	"github.com/IServify/iserv-go/internal/dav"
	"github.com/IServify/iserv-go/internal/session"
)

const sampleMultiStatusXML = `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/webdav/Documents/</D:href>
    <D:propstat>
      <D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/webdav/Documents/Notes.pdf</D:href>
    <D:propstat>
      <D:prop>
        <D:displayname>Notes.pdf</D:displayname>
        <D:getcontentlength>4096</D:getcontentlength>
        <D:getcontenttype>application/pdf</D:getcontenttype>
        <D:getlastmodified>Mon, 15 Mar 2026 09:00:00 GMT</D:getlastmodified>
        <D:getetag>"etag-1"</D:getetag>
        <D:resourcetype/>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
  <D:response>
    <D:href>/webdav/Documents/Archive/</D:href>
    <D:propstat>
      <D:prop>
        <D:displayname>Archive</D:displayname>
        <D:resourcetype><D:collection/></D:resourcetype>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
</D:multistatus>`

const sampleICal = "BEGIN:VCALENDAR\r\n" +
	"VERSION:2.0\r\n" +
	"BEGIN:VEVENT\r\n" +
	"UID:ev-1@school\r\n" +
	"SUMMARY:Math Exam\\, Room 101\r\n" +
	"DESCRIPTION:Bring calculator\\nAnd ruler\r\n" +
	"  plus spare pen\r\n" +
	"LOCATION:Room 101\r\n" +
	"DTSTART:20260401T080000Z\r\n" +
	"DTEND:20260401T093000Z\r\n" +
	"CATEGORIES:Exam,Math\r\n" +
	"END:VEVENT\r\n" +
	"BEGIN:VEVENT\r\n" +
	"UID:ev-allday@school\r\n" +
	"SUMMARY:School Holiday\r\n" +
	"DTSTART;VALUE=DATE:20260405\r\n" +
	"END:VEVENT\r\n" +
	"END:VCALENDAR\r\n"

const sampleVCard = "BEGIN:VCARD\r\n" +
	"VERSION:3.0\r\n" +
	"UID:u-1\r\n" +
	"FN:Dr. Jane Doe\r\n" +
	"N:Doe;Jane;;;\r\n" +
	"EMAIL;TYPE=INTERNET:old@school.example\r\n" +
	"EMAIL;TYPE=INTERNET,PREF:jane.doe@school.example\r\n" +
	"TITLE:Teacher\r\n" +
	"ORG:Science;Physics\r\n" +
	"CATEGORIES:Staff,10A\r\n" +
	"END:VCARD\r\n"

func TestCheckSafeXMLRejectsXXE(t *testing.T) {
	t.Parallel()

	payloads := [][]byte{
		[]byte(`<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`),
		[]byte(`<?xml version="1.0"?><!doctype lolz [<!entity lol "lol">]><root/>`),
	}
	for _, raw := range payloads {
		if err := dav.CheckSafeXML(raw); !errors.Is(err, dav.ErrUnsafeXML) {
			t.Errorf("expected ErrUnsafeXML for payload %q, got %v", string(raw), err)
		}
	}
}

func TestSanitizePath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		allowRoot bool
		want      string
		wantErr   bool
	}{
		{"empty root allowed", "", true, "/", false},
		{"slash root allowed", "/", true, "/", false},
		{"empty root denied", "", false, "", true},
		{"slash root denied", "/", false, "", true},
		{"clean file path", "/Docs/a.pdf", false, "/Docs/a.pdf", false},
		{"windows backslash normalized", `Docs\sub\file.txt`, false, "/Docs/sub/file.txt", false},
		{"traversal rejected", "/Docs/../etc/passwd", true, "", true},
		{"null byte rejected", "/Docs/a\x00.pdf", false, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := dav.SanitizePath(tt.raw, tt.allowRoot)
			if tt.wantErr {
				if err == nil {
					t.Errorf("SanitizePath(%q, %v) expected error, got %q", tt.raw, tt.allowRoot, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("SanitizePath(%q, %v) unexpected error: %v", tt.raw, tt.allowRoot, err)
			}
			if got != tt.want {
				t.Errorf("SanitizePath(%q, %v) = %q, want %q", tt.raw, tt.allowRoot, got, tt.want)
			}
		})
	}
}

func TestParseICalAndVCard(t *testing.T) {
	t.Parallel()

	events := dav.ParseICalEvents(sampleICal)
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, want 2", len(events))
	}
	if events[0].Summary != "Math Exam, Room 101" {
		t.Errorf("Summary = %q", events[0].Summary)
	}
	if !strings.Contains(events[0].Description, "And ruler plus spare pen") {
		t.Errorf("folded Description = %q", events[0].Description)
	}
	if len(events[0].Categories) != 2 {
		t.Errorf("Categories = %v", events[0].Categories)
	}
	if !events[1].AllDay || events[1].End.Sub(events[1].Start) != 24*time.Hour {
		t.Errorf("all-day event mismatch: %+v", events[1])
	}

	contacts := dav.ParseVCardContacts(sampleVCard)
	if len(contacts) != 1 {
		t.Fatalf("len(contacts) = %d, want 1", len(contacts))
	}
	c := contacts[0]
	if c.FullName != "Dr. Jane Doe" || c.Email != "jane.doe@school.example" || c.Department != "Science / Physics" {
		t.Errorf("contact mismatch: %+v", c)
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

func TestWebDAVAndCalDAVAndCardDAVHTTP(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/webdav/", func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "alice" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == "PROPFIND" {
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(sampleMultiStatusXML))
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "Notes.pdf") {
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.7"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/caldav/alice/home/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:response><D:href>/caldav/alice/home/ev1.ics</D:href><D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><C:calendar-data>` + sampleICal + `</C:calendar-data></D:prop></D:propstat></D:response></D:multistatus>`))
	})
	mux.HandleFunc("/carddav/public/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		if r.Method == "PROPFIND" {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:response><D:href>/carddav/public/school/</D:href><D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><D:resourcetype><D:collection/><C:addressbook/></D:resourcetype></D:prop></D:propstat></D:response></D:multistatus>`))
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:response><D:href>/carddav/public/school/jane.vcf</D:href><D:propstat><D:status>HTTP/1.1 200 OK</D:status><D:prop><C:address-data>` + sampleVCard + `</C:address-data></D:prop></D:propstat></D:response></D:multistatus>`))
	})

	creds, err := credentials.New("https://school.example.de", "alice", "secret", false)
	if err != nil {
		t.Fatalf("credentials.New: %v", err)
	}
	sess := &session.Session{
		Credentials:  creds,
		HTTPClient:   &http.Client{Transport: handlerTransport{handler: mux}},
		MaxBodyBytes: 1024 * 1024,
	}

	entries, err := dav.ListWebDAV(t.Context(), sess, "/Documents")
	if err != nil || len(entries) != 2 {
		t.Fatalf("ListWebDAV = (%+v, %v)", entries, err)
	}
	if !entries[0].IsDir || entries[0].Name != "Archive" {
		t.Errorf("entries[0] = %+v, want Archive dir", entries[0])
	}
	if entries[1].IsDir || entries[1].Name != "Notes.pdf" || entries[1].Size != 4096 || entries[1].ETag != "etag-1" {
		t.Errorf("entries[1] = %+v", entries[1])
	}

	rc, ct, _, name, err := dav.DownloadWebDAV(t.Context(), sess, "/Documents/Notes.pdf")
	if err != nil {
		t.Fatalf("DownloadWebDAV: %v", err)
	}
	data, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(data) != "%PDF-1.7" || ct != "application/pdf" || name != "Notes.pdf" {
		t.Errorf("DownloadWebDAV got (%q, %q, %q)", string(data), ct, name)
	}

	evs, err := dav.FetchCalDAVEvents(
		t.Context(),
		sess,
		"/caldav/alice/home/",
		time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 4, 30, 0, 0, 0, 0, time.UTC),
	)
	if err != nil || len(evs) != 2 {
		t.Fatalf("FetchCalDAVEvents = (%v, %v)", evs, err)
	}

	contacts, err := dav.SearchCardDAVContacts(t.Context(), sess, "jane")
	if err != nil || len(contacts) != 1 {
		t.Fatalf("SearchCardDAVContacts = (%v, %v)", contacts, err)
	}
}

func BenchmarkParseICalEvents(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if got := dav.ParseICalEvents(sampleICal); len(got) != 2 {
			b.Fatalf("unexpected count: %d", len(got))
		}
	}
}

func BenchmarkParseVCardContacts(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if got := dav.ParseVCardContacts(sampleVCard); len(got) != 1 {
			b.Fatalf("unexpected count: %d", len(got))
		}
	}
}

func FuzzParseICalEvents(f *testing.F) {
	f.Add(sampleICal)
	f.Add("BEGIN:VEVENT\nDTSTART:bad\nEND:VEVENT")
	f.Fuzz(func(t *testing.T, raw string) {
		_ = dav.ParseICalEvents(raw)
	})
}

func FuzzParseVCardContacts(f *testing.F) {
	f.Add(sampleVCard)
	f.Add("BEGIN:VCARD\nEMAIL;ENCODING=QUOTED-PRINTABLE:foo=40bar.de\nEND:VCARD")
	f.Fuzz(func(t *testing.T, raw string) {
		_ = dav.ParseVCardContacts(raw)
	})
}
