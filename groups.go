package iserv

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/IServify/iserv-go/internal/dav"
	"github.com/IServify/iserv-go/internal/session"
)

// GroupsService accesses school groups, classes, and membership rosters.
type GroupsService struct {
	client *Client
}

// List returns all groups visible to the authenticated user, falling back to
// WebDAV /Groups or /Gruppen listings when /iserv/groups is unavailable.
func (s *GroupsService) List(ctx context.Context) ([]Group, error) {
	var out []Group
	err := s.client.do(ctx, "groups.list", func(sess *session.Session) error {
		doc, getErr := sess.GetHTML(ctx, "/iserv/groups")
		if getErr == nil {
			out = parseGroupsHTML(doc)
			return nil
		}
		if session.IsForbidden(getErr) || session.IsNotFound(getErr) {
			fallback, fbErr := listGroupsFromWebDAV(ctx, sess)
			if fbErr != nil {
				return fbErr
			}
			out = fallback
			return nil
		}
		return getErr
	})
	return out, err
}

// Get retrieves metadata and the membership roster for the specified group ID.
func (s *GroupsService) Get(ctx context.Context, rawID string) (*GroupDetail, error) {
	id := strings.TrimSpace(rawID)
	if !isSafeGroupID(id) {
		return nil, newValidationError("groups.get", "invalid_group_id", "group id must be a valid non-empty identifier", "id")
	}

	var out *GroupDetail
	err := s.client.do(ctx, "groups.get", func(sess *session.Session) error {
		doc, getErr := sess.GetHTML(ctx, "/iserv/groups/show/"+url.PathEscape(id))
		if getErr != nil {
			return getErr
		}
		out = parseGroupDetailHTML(doc, id)
		return nil
	})
	return out, err
}

func isSafeGroupID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		ch := id[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.'
		if !ok {
			return false
		}
	}
	return true
}

func listGroupsFromWebDAV(ctx context.Context, sess *session.Session) ([]Group, error) {
	entries, err := dav.ListWebDAV(ctx, sess, "/Groups")
	if err != nil && session.IsNotFound(err) {
		entries, err = dav.ListWebDAV(ctx, sess, "/Gruppen")
	}
	if err != nil {
		return nil, err
	}

	out := make([]Group, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		out = append(out, Group{
			ID:        slugifyGroupID(e.Name),
			Name:      e.Name,
			FilesPath: e.Path,
		})
	}
	return out, nil
}

func parseGroupsHTML(doc *goquery.Document) []Group {
	groups := []Group{}
	seen := make(map[string]struct{})

	doc.Find("table").Each(func(_ int, table *goquery.Selection) {
		headers := tableHeaders(table)
		table.Find("tr").Each(func(_ int, tr *goquery.Selection) {
			cells := directCells(tr, false)
			link := tr.Find(`a[href*="/iserv/groups/show/"]`).First()
			if len(cells) == 0 || link.Length() == 0 {
				return
			}
			id := extractGroupIDFromHref(link.AttrOr("href", ""))
			if id == "" {
				return
			}
			if _, dup := seen[id]; dup {
				return
			}
			seen[id] = struct{}{}

			grp := Group{ID: id, Name: cleanText(link), Account: id}
			for idx, cell := range cells {
				val := cleanText(cell)
				if val == "" {
					continue
				}
				col := ""
				if idx < len(headers) {
					col = headers[idx]
				}
				switch {
				case strings.Contains(col, "account") || strings.Contains(col, "kennung"):
					grp.Account = val
				case strings.Contains(col, "description") || strings.Contains(col, "beschreibung"):
					grp.Description = val
				case strings.Contains(col, "owner") || strings.Contains(col, "besitzer") || strings.Contains(col, "leitung"):
					grp.Owner = val
				case strings.Contains(col, "member") || strings.Contains(col, "mitglieder"):
					if cnt, err := strconv.Atoi(val); err == nil {
						grp.MemberCount = cnt
					}
				case col == "" && idx == 1 && grp.Description == "" && val != grp.Name:
					grp.Description = val
				case col == "" && idx == 2 && grp.Owner == "":
					grp.Owner = val
				}
			}
			if grp.Name != "" {
				grp.FilesPath = "/Groups/" + grp.Name
			}
			groups = append(groups, grp)
		})
	})

	if len(groups) == 0 {
		doc.Find(`a[href*="/iserv/groups/show/"]`).Each(func(_ int, a *goquery.Selection) {
			id := extractGroupIDFromHref(a.AttrOr("href", ""))
			if id == "" {
				return
			}
			if _, dup := seen[id]; dup {
				return
			}
			seen[id] = struct{}{}
			name := cleanText(a)
			grp := Group{ID: id, Name: name, Account: id}
			if name != "" {
				grp.FilesPath = "/Groups/" + name
			}
			groups = append(groups, grp)
		})
	}
	return groups
}

func parseGroupDetailHTML(doc *goquery.Document, id string) *GroupDetail {
	detail := &GroupDetail{Group: Group{ID: id, Account: id}}
	detail.Name = cleanText(doc.Find("h1, h2").First())

	doc.Find("dl").Each(func(_ int, dl *goquery.Selection) {
		var key string
		dl.Children().Each(func(_ int, ch *goquery.Selection) {
			switch goquery.NodeName(ch) {
			case "dt":
				key = cleanText(ch)
			case "dd":
				if key != "" {
					applyGroupMeta(&detail.Group, key, cleanText(ch))
					key = ""
				}
			}
		})
	})

	doc.Find("table").Each(func(_ int, table *goquery.Selection) {
		headers := tableHeaders(table)
		if isMemberTable(headers) {
			table.Find("tr").Each(func(_ int, tr *goquery.Selection) {
				if cells := directCells(tr, false); len(cells) > 0 {
					m := parseGroupMemberRow(cells, headers)
					if m.Username != "" || m.FullName != "" || m.Email != "" {
						detail.Members = append(detail.Members, m)
					}
				}
			})
			return
		}
		table.Find("tr").Each(func(_ int, tr *goquery.Selection) {
			if cells := directCells(tr, true); len(cells) == 2 {
				applyGroupMeta(&detail.Group, cleanText(cells[0]), cleanText(cells[1]))
			}
		})
	})

	if detail.MemberCount == 0 && len(detail.Members) > 0 {
		detail.MemberCount = len(detail.Members)
	}
	if detail.Name != "" && detail.FilesPath == "" {
		detail.FilesPath = "/Groups/" + detail.Name
	}
	return detail
}

func applyGroupMeta(g *Group, rawKey, rawVal string) {
	key := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(rawKey, ":")))
	val := strings.TrimSpace(rawVal)
	if val == "" {
		return
	}
	switch key {
	case "name", "gruppenname":
		g.Name = val
	case "account", "kennung":
		g.Account = val
	case "description", "beschreibung":
		g.Description = val
	case "owner", "besitzer", "leitung":
		g.Owner = val
	case "members", "mitglieder":
		if cnt, err := strconv.Atoi(val); err == nil {
			g.MemberCount = cnt
		}
	}
}

func parseGroupMemberRow(cells []*goquery.Selection, headers []string) GroupMember {
	var m GroupMember
	for idx, cell := range cells {
		val := cleanText(cell)
		if val == "" {
			continue
		}
		col := ""
		if idx < len(headers) {
			col = headers[idx]
		}
		switch {
		case strings.Contains(col, "username") || strings.Contains(col, "account") || strings.Contains(col, "benutzer"):
			m.Username = val
		case strings.Contains(col, "mail"):
			m.Email = val
		case strings.Contains(col, "role") || strings.Contains(col, "rolle") || strings.Contains(col, "status"):
			m.Role = val
		case strings.Contains(col, "name"):
			m.FullName = val
		case idx == 0:
			m.FullName = val
		case idx == 1:
			m.Username = val
		case idx == 2:
			m.Role = val
		}
	}
	return m
}

func isMemberTable(headers []string) bool {
	for _, h := range headers {
		if strings.Contains(h, "name") || strings.Contains(h, "user") ||
			strings.Contains(h, "benutzer") || strings.Contains(h, "role") || strings.Contains(h, "rolle") {
			return true
		}
	}
	return false
}

func extractGroupIDFromHref(href string) string {
	_, rest, ok := strings.Cut(href, "/iserv/groups/show/")
	if !ok {
		return ""
	}
	if q := strings.IndexAny(rest, "?#"); q >= 0 {
		rest = rest[:q]
	}
	rest, _, _ = strings.Cut(strings.Trim(rest, "/"), "/")
	if decoded, err := url.PathUnescape(rest); err == nil {
		return decoded
	}
	return rest
}

func slugifyGroupID(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	b.Grow(len(lower))
	for i := range len(lower) {
		ch := lower[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
			b.WriteByte(ch)
		} else if ch == ' ' {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "group"
	}
	return b.String()
}
