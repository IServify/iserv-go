package dav

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav/caldav"

	"github.com/IServify/iserv-go/internal/session"
)

// ICalEvent represents a parsed VEVENT component from RFC 5545 iCalendar data.
type ICalEvent struct {
	UID         string
	Summary     string
	Description string
	Location    string
	Start       time.Time
	End         time.Time
	AllDay      bool
	Categories  []string
}

// FetchCalDAVEvents queries an IServ CalDAV endpoint using emersion/go-webdav/caldav
// and returns VEVENT items overlapping [start, end].
func FetchCalDAVEvents(
	ctx context.Context,
	sess *session.Session,
	caldavPath string,
	start, end time.Time,
) ([]ICalEvent, error) {
	if sess == nil || sess.HTTPClient == nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindUnauthorized,
			Code:    "unauthorized",
			Message: "no active session",
		}
	}

	targetURL := session.BuildTargetURL(sess.Credentials.BaseURL(), caldavPath)
	client, err := caldav.NewClient(safeDAVClient{sess: sess}, targetURL)
	if err != nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindProtocol,
			Code:    "caldav_client_error",
			Message: "failed to create caldav client",
			Cause:   err,
		}
	}

	objs, err := client.QueryCalendar(ctx, "", &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{Name: ical.CompCalendar, AllComps: true, AllProps: true},
		CompFilter: caldav.CompFilter{
			Name: ical.CompCalendar,
			Comps: []caldav.CompFilter{{
				Name:  ical.CompEvent,
				Start: start.UTC(),
				End:   end.UTC(),
			}},
		},
	})
	if err != nil {
		if _, ok := errors.AsType[*session.UpstreamError](err); ok {
			return nil, err
		}
		return nil, &session.UpstreamError{
			Kind:    session.KindProtocol,
			Code:    "caldav_query_error",
			Message: "failed to query caldav calendar",
			Cause:   err,
		}
	}

	events := make([]ICalEvent, 0, len(objs))
	for _, obj := range objs {
		if obj.Data == nil {
			continue
		}
		for _, ev := range extractCalendarEvents(obj.Data) {
			if eventOverlaps(ev, start, end) {
				events = append(events, ev)
			}
		}
	}
	return events, nil
}

// ParseICalEvents parses RFC 5545 iCalendar text using github.com/emersion/go-ical.
func ParseICalEvents(raw string) []ICalEvent {
	cal, err := ical.NewDecoder(strings.NewReader(raw)).Decode()
	if err != nil || cal == nil {
		return []ICalEvent{}
	}
	return extractCalendarEvents(cal)
}

func extractCalendarEvents(cal *ical.Calendar) []ICalEvent {
	rawEvents := cal.Events()
	events := make([]ICalEvent, 0, len(rawEvents))
	for _, ev := range rawEvents {
		uid, _ := ev.Props.Text(ical.PropUID)
		summary, _ := ev.Props.Text(ical.PropSummary)
		desc, _ := ev.Props.Text(ical.PropDescription)
		loc, _ := ev.Props.Text(ical.PropLocation)

		startProp := ev.Props.Get(ical.PropDateTimeStart)
		allDay := startProp != nil && startProp.ValueType() == ical.ValueDate

		start, _ := ev.DateTimeStart(time.UTC)
		end, _ := ev.DateTimeEnd(time.UTC)
		if !start.IsZero() {
			start = start.UTC()
		}
		if !end.IsZero() {
			end = end.UTC()
		}

		var cats []string
		for _, prop := range ev.Props[ical.PropCategories] {
			if vals, err := prop.TextList(); err == nil {
				for _, v := range vals {
					if clean := strings.TrimSpace(v); clean != "" {
						cats = append(cats, clean)
					}
				}
			}
		}

		events = append(events, ICalEvent{
			UID:         uid,
			Summary:     summary,
			Description: desc,
			Location:    loc,
			Start:       start,
			End:         end,
			AllDay:      allDay,
			Categories:  cats,
		})
	}
	return events
}

func eventOverlaps(ev ICalEvent, start, end time.Time) bool {
	if start.IsZero() && end.IsZero() {
		return true
	}
	evEnd := ev.End
	if evEnd.IsZero() {
		evEnd = ev.Start
	}
	if !end.IsZero() && ev.Start.After(end) {
		return false
	}
	if !start.IsZero() && evEnd.Before(start) {
		return false
	}
	return true
}
