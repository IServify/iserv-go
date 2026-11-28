package iserv

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/IServify/iserv-go/internal/dav"
	"github.com/IServify/iserv-go/internal/session"
)

const maxCalendarRange = 366 * 24 * time.Hour

// CalendarService accesses calendar sources and scheduled events across IServ
// JSON feeds, per-source endpoints, and CalDAV fallback.
type CalendarService struct {
	client *Client
}

// List returns all calendar sources visible to the authenticated user.
func (s *CalendarService) List(ctx context.Context) ([]CalendarSource, error) {
	var out []CalendarSource
	err := s.client.do(ctx, "calendar.list", func(sess *session.Session) error {
		raw, _, getErr := sess.GetJSONBytes(ctx, "/iserv/calendar/api/eventsources")
		if getErr != nil {
			if session.IsNotFound(getErr) {
				out = []CalendarSource{{
					ID:         "home",
					Name:       "Personal",
					Type:       "caldav",
					CalDAVPath: "/caldav/" + url.PathEscape(sess.Credentials.Username) + "/home/",
				}}
				return nil
			}
			return getErr
		}
		sources, parseErr := parseCalendarSourcesJSON(raw)
		if parseErr != nil {
			return parseErr
		}
		out = sources
		return nil
	})
	return out, err
}

// Events returns chronologically sorted calendar events within opts.Start..opts.End.
// Zero Start defaults to today UTC; zero End defaults to Start + 30 days.
// Date ranges exceeding 366 days are rejected with [ErrValidation].
func (s *CalendarService) Events(ctx context.Context, opts CalendarEventsOptions) ([]CalendarEvent, error) {
	start := opts.Start
	if start.IsZero() {
		start = time.Now().UTC().Truncate(24 * time.Hour)
	}
	end := opts.End
	if end.IsZero() {
		end = start.Add(30 * 24 * time.Hour)
	}
	if end.Before(start) {
		return nil, newValidationError("calendar.events", "invalid_date_range", "end date must not be before start date", "end")
	}
	if end.Sub(start) > maxCalendarRange {
		return nil, newValidationError("calendar.events", "date_range_too_large", "date range must not exceed 366 days", "end")
	}

	sourceID := strings.TrimSpace(opts.SourceID)
	if strings.ContainsAny(sourceID, "\r\n\x00") {
		return nil, newValidationError("calendar.events", "invalid_source", "source contains invalid characters", "source")
	}
	start, end = start.UTC(), end.UTC()

	var out []CalendarEvent
	err := s.client.do(ctx, "calendar.events", func(sess *session.Session) error {
		q := url.Values{
			"start": {start.Format("2006-01-02")},
			"end":   {end.Format("2006-01-02")},
		}
		if sourceID != "" {
			q.Add("sources[]", sourceID)
		}

		raw, _, getErr := sess.GetJSONBytes(ctx, "/iserv/calendar/api/feed?"+q.Encode())
		if getErr == nil {
			events, parseErr := parseEventsJSON(raw)
			if parseErr == nil {
				sortEventsChronologically(events)
				out = events
				return nil
			}
			getErr = parseErr
		}

		if !session.IsNotFound(getErr) && !session.IsProtocolOrValidation(getErr) && ErrorCode(getErr) != "invalid_events_json" {
			return getErr
		}

		if sourceEvents, srcErr := fetchEventsFromSources(ctx, sess, start, end, sourceID); srcErr == nil {
			out = sourceEvents
			return nil
		}

		caldavPath := "/caldav/" + url.PathEscape(sess.Credentials.Username) + "/home/"
		if strings.HasPrefix(sourceID, "/caldav/") {
			caldavPath = sourceID
		}
		icalEvents, calErr := dav.FetchCalDAVEvents(ctx, sess, caldavPath, start, end)
		if calErr != nil {
			return calErr
		}
		mapped := make([]CalendarEvent, 0, len(icalEvents))
		for _, ev := range icalEvents {
			mapped = append(mapped, CalendarEvent{
				ID:          ev.UID,
				CalendarID:  caldavPath,
				Title:       ev.Summary,
				Description: ev.Description,
				Location:    ev.Location,
				Start:       ev.Start,
				End:         ev.End,
				AllDay:      ev.AllDay,
				Categories:  slices.Clone(ev.Categories),
			})
		}
		sortEventsChronologically(mapped)
		out = mapped
		return nil
	})
	return out, err
}

func fetchEventsFromSources(
	ctx context.Context,
	sess *session.Session,
	start, end time.Time,
	sourceID string,
) ([]CalendarEvent, error) {
	rawSrc, _, err := sess.GetJSONBytes(ctx, "/iserv/calendar/api/eventsources")
	if err != nil {
		return nil, err
	}
	sources, err := parseCalendarSourcesJSON(rawSrc)
	if err != nil || len(sources) == 0 {
		return nil, newError(ErrNotFound, "calendar.events", "no_calendar_sources", "no calendar sources available", nil)
	}

	all := []CalendarEvent{}
	fetchedAny := false
	for _, src := range sources {
		if (sourceID != "" && src.ID != sourceID) || src.CalDAVPath == "" {
			continue
		}
		u, parseErr := url.Parse(src.CalDAVPath)
		if parseErr != nil {
			continue
		}
		q := u.Query()
		q.Set("start", start.Format("2006-01-02"))
		q.Set("end", end.Format("2006-01-02"))
		u.RawQuery = q.Encode()

		rawEv, _, evErr := sess.GetJSONBytes(ctx, u.String())
		if evErr != nil {
			continue
		}
		evs, decErr := parseEventsJSON(rawEv)
		if decErr != nil {
			continue
		}
		for i := range evs {
			if evs[i].CalendarID == "" {
				evs[i].CalendarID = src.ID
			}
		}
		fetchedAny = true
		all = append(all, evs...)
	}
	if !fetchedAny {
		return nil, newError(ErrNotFound, "calendar.events", "no_calendar_events", "no calendar appointment feeds succeeded", nil)
	}
	sortEventsChronologically(all)
	return all, nil
}

func sortEventsChronologically(events []CalendarEvent) {
	slices.SortStableFunc(events, func(a, b CalendarEvent) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		if c := a.End.Compare(b.End); c != 0 {
			return c
		}
		return cmp.Compare(a.Title, b.Title)
	})
}

func parseCalendarSourcesJSON(raw []byte) ([]CalendarSource, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "calendar.list", "invalid_calendars_json", "failed to decode calendar sources", nil)
	}
	items := garray(gjson.ParseBytes(raw), "data", "sources")
	out := make([]CalendarSource, 0, len(items))
	for _, item := range items {
		readOnly := false
		if v, ok := gbool(item, "readOnly"); ok {
			readOnly = v
		} else if v, ok := gbool(item, "editable"); ok {
			readOnly = !v
		}
		out = append(out, CalendarSource{
			ID:         gstr(item, "id"),
			Name:       gstr(item, "name", "label", "title"),
			Color:      gstr(item, "color"),
			Type:       gstr(item, "type"),
			CalDAVPath: gstr(item, "caldavPath", "url"),
			ReadOnly:   readOnly,
		})
	}
	return out, nil
}

func parseEventsJSON(raw []byte) ([]CalendarEvent, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "calendar.events", "invalid_events_json", "failed to decode calendar events", nil)
	}
	items := garray(gjson.ParseBytes(raw), "data", "events")
	out := make([]CalendarEvent, 0, len(items))
	for _, item := range items {
		start, startAllDay := parseTimeString(gstr(item, "start"))
		end, _ := parseTimeString(gstr(item, "end"))
		if end.IsZero() && !start.IsZero() {
			end = start
		}
		allDay, _ := gbool(item, "allDay", "all_day")
		out = append(out, CalendarEvent{
			ID:          gstr(item, "id"),
			CalendarID:  gstr(item, "calendarId", "calendar_id", "source"),
			Title:       gstr(item, "title", "summary"),
			Description: gstr(item, "description"),
			Location:    gstr(item, "location"),
			Start:       start,
			End:         end,
			AllDay:      allDay || startAllDay,
			Categories:  gstringSlice(item.Get("categories")),
		})
	}
	return out, nil
}
