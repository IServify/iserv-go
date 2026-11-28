package iserv

import (
	"context"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/tidwall/gjson"

	"github.com/IServify/iserv-go/internal/session"
)

// NotificationsService accesses portal alerts and notification read states.
type NotificationsService struct {
	client *Client
}

// List retrieves the user's notifications from IServ JSON routes, falling back
// to the /iserv/notification HTML page when JSON endpoints are unavailable.
func (s *NotificationsService) List(ctx context.Context) ([]Notification, error) {
	var out []Notification
	err := s.client.do(ctx, "notifications.list", func(sess *session.Session) error {
		for _, route := range []string{"/iserv/app/notifications", "/iserv/notification/api/list", "/iserv/notifications"} {
			raw, _, getErr := sess.GetJSONBytes(ctx, route)
			if getErr != nil {
				if session.IsUnauthorized(getErr) {
					return getErr
				}
				continue
			}
			if !looksLikeJSON(raw) {
				continue
			}
			if items, parseErr := parseNotificationsJSON(raw); parseErr == nil {
				out = items
				return nil
			}
		}

		doc, htmlErr := sess.GetHTML(ctx, "/iserv/notification")
		if htmlErr != nil {
			if session.IsUnauthorized(htmlErr) {
				return htmlErr
			}
			out = []Notification{}
			return nil
		}
		out = parseNotificationsHTML(doc)
		return nil
	})
	return out, err
}

// MarkRead marks a single notification ID as read.
func (s *NotificationsService) MarkRead(ctx context.Context, rawID string) error {
	clean := strings.TrimSpace(rawID)
	if clean == "" || strings.ContainsAny(clean, "\r\n\x00") {
		return newValidationError("notifications.mark_read", "invalid_notification_id", "notification id is required", "id")
	}
	escID := url.PathEscape(clean)
	return s.postFirstRoute(ctx, "notifications.mark_read",
		"/iserv/app/notifications/"+escID+"/read",
		"/iserv/notification/"+escID+"/read",
	)
}

// MarkAllRead marks all notifications for the current user as read.
func (s *NotificationsService) MarkAllRead(ctx context.Context) error {
	return s.postFirstRoute(ctx, "notifications.mark_all_read",
		"/iserv/app/notifications/read-all",
		"/iserv/notification/read-all",
	)
}

func (s *NotificationsService) postFirstRoute(ctx context.Context, op string, routes ...string) error {
	return s.client.do(ctx, op, func(sess *session.Session) error {
		var lastErr error
		for _, route := range routes {
			_, _, err := sess.PostJSON(ctx, route, nil)
			if err == nil {
				return nil
			}
			if session.IsUnauthorized(err) {
				return err
			}
			lastErr = err
		}
		return lastErr
	})
}

func parseNotificationsJSON(raw []byte) ([]Notification, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "notifications.list", "invalid_notifications_json", "failed to decode notifications", nil)
	}
	items := garray(gjson.ParseBytes(raw), "data", "notifications", "items")
	out := make([]Notification, 0, len(items))
	for _, r := range items {
		msg := gstr(r, "message", "text", "body", "content")
		title := firstNonEmpty(gstr(r, "title", "subject"), msg)
		ts, _ := parseTimeString(gstr(r, "createdAt", "created_at", "date", "timestamp"))
		read, _ := gbool(r, "read", "seen", "is_read")
		if unread, ok := gbool(r, "unread"); ok {
			read = !unread
		}
		out = append(out, Notification{
			ID:        gstr(r, "id"),
			Module:    gstr(r, "module", "type", "source"),
			Title:     title,
			Message:   msg,
			URL:       gstr(r, "url", "link"),
			CreatedAt: ts,
			Read:      read,
		})
	}
	return out, nil
}

func parseNotificationsHTML(doc *goquery.Document) []Notification {
	out := []Notification{}
	if doc == nil {
		return out
	}
	seen := make(map[string]struct{})
	doc.Find("[data-id], .notification-item, .notification").Each(func(_ int, node *goquery.Selection) {
		tag := goquery.NodeName(node)
		if tag != "tr" && tag != "li" && tag != "div" {
			return
		}
		txt := cleanText(node)
		if txt == "" {
			return
		}
		a := node.Find("a").First()
		link := a.AttrOr("href", "")
		id := firstNonEmpty(node.AttrOr("data-id", ""), link)
		if id != "" {
			if _, dup := seen[id]; dup {
				return
			}
			seen[id] = struct{}{}
		}
		out = append(out, Notification{
			ID:      id,
			Title:   firstNonEmpty(cleanText(a), txt),
			Message: txt,
			URL:     link,
			Read:    !node.HasClass("unread") && !node.HasClass("is-unread"),
		})
	})
	return out
}
