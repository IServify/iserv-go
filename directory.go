package iserv

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/PuerkitoBio/goquery"
	"github.com/tidwall/gjson"

	"github.com/IServify/iserv-go/internal/dav"
	"github.com/IServify/iserv-go/internal/session"
)

var (
	reAvatarImgSrc = regexp.MustCompile(`(?i)<img[^>]*\bsrc="([^"]+)"`)
	reAvatarImgAlt = regexp.MustCompile(`(?i)<img[^>]*\balt="([^"]*)"`)
)

// DirectoryService searches the school user directory across IServ autocomplete
// JSON APIs, CardDAV, and HTML addressbook fallbacks.
type DirectoryService struct {
	client *Client

	mu              sync.RWMutex
	discoveredRoute string
}

// SearchUsers finds IServ users matching query.
func (s *DirectoryService) SearchUsers(ctx context.Context, query string) ([]DirectoryUser, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, newValidationError("directory.search_users", "missing_query", "search query is required", "query")
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, newValidationError("directory.search_users", "invalid_query", "search query contains invalid control characters", "query")
	}

	var out []DirectoryUser
	err := s.client.do(ctx, "directory.search_users", func(sess *session.Session) error {
		users, searchErr := s.searchUsersWithSession(ctx, sess, trimmed)
		if searchErr != nil {
			return searchErr
		}
		if users == nil {
			users = []DirectoryUser{}
		}
		out = users
		return nil
	})
	return out, err
}

func (s *DirectoryService) searchUsersWithSession(
	ctx context.Context,
	sess *session.Session,
	trimmedQ string,
) ([]DirectoryUser, error) {
	for _, baseRoute := range s.candidateJSONRoutes(sess.Credentials.MailAccount()) {
		users, qErr := s.queryJSONRoute(ctx, sess, baseRoute, trimmedQ)
		if qErr != nil {
			if session.IsUnauthorized(qErr) {
				return nil, qErr
			}
			continue
		}
		if len(users) > 0 {
			return users, nil
		}
	}

	cardContacts, cardErr := dav.SearchCardDAVContacts(ctx, sess, trimmedQ)
	if cardErr != nil && session.IsUnauthorized(cardErr) {
		return nil, cardErr
	}
	if len(cardContacts) > 0 {
		out := make([]DirectoryUser, 0, len(cardContacts))
		for _, c := range cardContacts {
			out = append(out, DirectoryUser{
				Account:    accountFromEmailOrUID(c.Email, c.UID),
				FullName:   c.FullName,
				FirstName:  c.FirstName,
				LastName:   c.LastName,
				Email:      c.Email,
				Role:       c.Role,
				Department: c.Department,
				Groups:     slices.Clone(c.Groups),
			})
		}
		return out, nil
	}

	escQ := url.QueryEscape(trimmedQ)
	for _, htmlRoute := range []string{
		"/iserv/addressbook/public?filter%5Bsearch%5D=" + escQ,
		"/iserv/addressbook?filter%5Bsearch%5D=" + escQ,
		"/iserv/addressbook/public",
		"/iserv/addressbook",
	} {
		doc, htmlErr := sess.GetHTML(ctx, htmlRoute)
		if htmlErr != nil {
			if session.IsUnauthorized(htmlErr) {
				return nil, htmlErr
			}
			continue
		}
		if users := parseAddressbookHTML(doc, trimmedQ); len(users) > 0 {
			return users, nil
		}
	}
	return []DirectoryUser{}, nil
}

func (s *DirectoryService) candidateJSONRoutes(account string) []string {
	s.mu.RLock()
	cached := s.discoveredRoute
	s.mu.RUnlock()

	routes := make([]string, 0, 12)
	if cached != "" {
		routes = append(routes, cached)
	}
	routes = append(routes, "/iserv/autocomplete/api/autocomplete?type=mail%2Clist&expand")
	if account != "" {
		esc := url.PathEscape(account)
		routes = append(routes,
			"/iserv/mail/api/v2/account/"+esc+"/recipient",
			"/iserv/mail/api/v2/account/"+esc+"/addressbook",
		)
	}
	routes = append(routes,
		"/iserv/mail/api/v2/recipient",
		"/iserv/mail/api/addressbook/lookup",
		"/iserv/mail/api/lookup",
		"/iserv/addressbook/api/lookup",
		"/iserv/addressbook/lookup",
		"/iserv/user/lookup",
	)
	return routes
}

func (s *DirectoryService) queryJSONRoute(
	ctx context.Context,
	sess *session.Session,
	basePath string,
	query string,
) ([]DirectoryUser, error) {
	escQ := url.QueryEscape(query)
	attempts := []string{appendQueryString(basePath, "query="+escQ+"&q="+escQ+"&term="+escQ+"&limit=50")}
	if strings.Contains(basePath, "/autocomplete/api/autocomplete") {
		attempts = []string{appendQueryString(basePath, "query="+escQ)}
	}

	for idx := 0; idx < len(attempts); idx++ {
		raw, _, err := sess.GetJSONBytes(ctx, attempts[idx])
		if err != nil {
			if session.IsUnauthorized(err) {
				return nil, err
			}
			if idx == 0 && session.IsProtocolOrValidation(err) {
				attempts = append(attempts,
					appendQueryString(basePath, "query="+escQ),
					appendQueryString(basePath, "q="+escQ),
				)
			}
			continue
		}
		if !looksLikeJSON(raw) {
			continue
		}
		users, parseErr := parseUsersJSON(raw)
		if parseErr != nil {
			continue
		}
		if len(users) > 0 {
			s.mu.Lock()
			s.discoveredRoute = basePath
			s.mu.Unlock()
		}
		return users, nil
	}
	return nil, nil
}

func appendQueryString(basePath, extra string) string {
	if strings.Contains(basePath, "?") {
		return basePath + "&" + extra
	}
	return basePath + "?" + extra
}

func parseUsersJSON(raw []byte) ([]DirectoryUser, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "directory.search_users", "invalid_directory_json", "failed to decode user lookup json", nil)
	}

	out := []DirectoryUser{}
	seen := make(map[string]struct{})
	addUser := func(u DirectoryUser) {
		key := strings.ToLower(firstNonEmpty(u.Account, u.Email, u.FullName))
		if key == "" {
			return
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			out = append(out, u)
		}
	}

	var walk func(gjson.Result)
	walk = func(v gjson.Result) {
		switch {
		case v.IsArray():
			for _, el := range v.Array() {
				if el.Type == gjson.String {
					name, email := parseDisplayAndEmail(el.String())
					if name != "" || email != "" {
						first, last := splitFirstLastName(name)
						addUser(DirectoryUser{
							Account:   accountFromEmailOrUID(email, ""),
							FullName:  firstNonEmpty(name, email),
							FirstName: first,
							LastName:  last,
							Email:     email,
						})
					}
					continue
				}
				if children := el.Get("children"); children.IsArray() && len(children.Array()) > 0 {
					walk(children)
					continue
				}
				if u, ok := resultToDirectoryUser(el); ok {
					addUser(u)
				}
			}
		case v.IsObject():
			foundContainer := false
			for _, k := range []string{
				"data", "users", "results", "items", "suggestions",
				"recipients", "contacts", "entries", "addresses", "addressbook", "members", "accounts",
			} {
				if sub := v.Get(k); sub.Exists() {
					foundContainer = true
					walk(sub)
				}
			}
			if foundContainer {
				return
			}
			if u, ok := resultToDirectoryUser(v); ok {
				addUser(u)
				return
			}
			v.ForEach(func(k, val gjson.Result) bool {
				if val.Type != gjson.String {
					return true
				}
				ks, vs := k.String(), val.String()
				if strings.Contains(ks, "@") || strings.Contains(vs, "@") {
					name, email := parseDisplayAndEmail(vs)
					if email == "" && strings.Contains(ks, "@") {
						email = ks
					}
					if name == "" {
						name = ks
					}
					first, last := splitFirstLastName(name)
					addUser(DirectoryUser{
						Account:   accountFromEmailOrUID(email, ""),
						FullName:  name,
						FirstName: first,
						LastName:  last,
						Email:     email,
					})
				}
				return true
			})
		}
	}

	walk(gjson.ParseBytes(raw))
	return out, nil
}

func resultToDirectoryUser(r gjson.Result) (DirectoryUser, bool) {
	if !r.IsObject() {
		return DirectoryUser{}, false
	}
	acct := gstr(r, "account", "username", "act", "uid")
	rawID := gstr(r, "id")
	email := gstr(r, "mail", "email", "emailAddress", "mailAddress", "address")
	if email == "" {
		if mb, host := gstr(r, "mailbox"), gstr(r, "host"); mb != "" && host != "" {
			email = mb + "@" + host
		}
	}
	if email == "" && strings.Contains(rawID, "@") {
		email = rawID
	}

	valClean := stripAutocompletePrefix(gstr(r, "value"))
	textCand := firstNonEmpty(
		gstr(r, "fullName", "full_name", "displayName", "display_name", "name", "realname", "personal", "text", "label", "title"),
		valClean,
	)
	parsedName, parsedEmail := parseDisplayAndEmail(textCand)
	if email == "" {
		email = parsedEmail
	}
	full := firstNonEmpty(parsedName, textCand)

	first := gstr(r, "firstName", "firstname", "givenName", "vorname")
	last := gstr(r, "lastName", "lastname", "sn", "nachname")
	if full == "" && (first != "" || last != "") {
		full = strings.TrimSpace(first + " " + last)
	}
	if (first == "" || last == "") && full != "" && !strings.Contains(full, "@") {
		df, dl := splitFirstLastName(full)
		first = firstNonEmpty(first, df)
		last = firstNonEmpty(last, dl)
	}

	avatarURL := gstr(r, "avatarUrl", "avatar")
	if htmlAvatar := gstr(r, "avatarHtml"); htmlAvatar != "" {
		if avatarURL == "" {
			if m := reAvatarImgSrc.FindStringSubmatch(htmlAvatar); len(m) == 2 {
				avatarURL = strings.ReplaceAll(strings.TrimSpace(m[1]), "&amp;", "&")
			}
		}
		if acct == "" {
			if m := reAvatarImgAlt.FindStringSubmatch(htmlAvatar); len(m) == 2 {
				acct = strings.TrimSpace(m[1])
			}
		}
	}
	if acct == "" {
		acct = accountFromEmailOrUID(email, rawID)
	}
	if acct == "" && email == "" && full == "" {
		return DirectoryUser{}, false
	}

	role := gstr(r, "role", "type", "group")
	dept := gstr(r, "department", "class")
	if extra := gstr(r, "extra"); extra != "" {
		ed, er := parseAutocompleteExtra(extra)
		dept = firstNonEmpty(dept, ed)
		role = firstNonEmpty(role, er)
	}
	if role == "" && (strings.EqualFold(gstr(r, "source"), "list") || strings.EqualFold(gstr(r, "icon"), "fa-users")) {
		role = "Mailing List"
	}

	return DirectoryUser{
		Account:    acct,
		FullName:   firstNonEmpty(full, acct, email),
		FirstName:  first,
		LastName:   last,
		Email:      email,
		Role:       role,
		AvatarURL:  avatarURL,
		Department: dept,
		Groups:     gstringSlice(r.Get("groups")),
	}, true
}

func stripAutocompletePrefix(raw string) string {
	s := strings.TrimSpace(raw)
	for _, p := range []string{"userid:", "user:", "list:", "group:"} {
		if len(s) > len(p) && strings.EqualFold(s[:len(p)], p) {
			return strings.TrimSpace(s[len(p):])
		}
	}
	return s
}

func parseAutocompleteExtra(extra string) (dept, role string) {
	for part := range strings.SplitSeq(extra, ",") {
		tok := strings.TrimSpace(part)
		low := strings.ToLower(tok)
		if tok == "" || low == "similar name" || low == "ähnlicher name" || low == "aehnlicher name" {
			continue
		}
		switch low {
		case "student", "teacher", "schüler", "schueler", "schülerin", "schuelerin",
			"lehrer", "lehrerin", "admin", "administrator", "staff", "group", "list", "mailing list":
			if role == "" {
				role = tok
			}
		default:
			if dept == "" {
				dept = tok
			}
		}
	}
	return dept, role
}

func parseDisplayAndEmail(raw string) (string, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if lt := strings.IndexByte(s, '<'); lt >= 0 {
		if gt := strings.LastIndexByte(s, '>'); gt > lt {
			return normalizeCommaName(s[:lt]), strings.TrimSpace(s[lt+1 : gt])
		}
	}
	if lp := strings.LastIndexByte(s, '('); lp >= 0 {
		if rp := strings.LastIndexByte(s, ')'); rp > lp {
			if inner := strings.TrimSpace(s[lp+1 : rp]); strings.Contains(inner, "@") {
				return normalizeCommaName(s[:lp]), inner
			}
		}
	}
	if !strings.ContainsAny(s, " \t") && strings.Contains(s, "@") {
		return "", s
	}
	return normalizeCommaName(s), ""
}

func normalizeCommaName(name string) string {
	n := strings.Trim(strings.TrimSpace(name), `"`)
	if left, right, ok := strings.Cut(n, ","); ok {
		left, right = strings.TrimSpace(left), strings.TrimSpace(right)
		if left != "" && right != "" {
			return right + " " + left
		}
	}
	return n
}

func splitFirstLastName(full string) (string, string) {
	fields := strings.Fields(normalizeCommaName(full))
	if len(fields) == 0 {
		return "", ""
	}
	if len(fields) == 1 {
		return fields[0], ""
	}
	return fields[0], strings.Join(fields[1:], " ")
}

func accountFromEmailOrUID(email, uid string) string {
	if local, _, ok := strings.Cut(email, "@"); ok && local != "" {
		return strings.TrimSpace(local)
	}
	return strings.TrimSpace(uid)
}

func filterUsersByQuery(users []DirectoryUser, query string) []DirectoryUser {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return users
	}
	out := make([]DirectoryUser, 0, len(users))
	for _, u := range users {
		hay := strings.ToLower(strings.Join([]string{
			u.FullName, u.FirstName, u.LastName, u.Account, u.Email, u.Department, u.Role,
		}, " "))
		if strings.Contains(hay, q) {
			out = append(out, u)
		}
	}
	return out
}

func parseAddressbookHTML(doc *goquery.Document, query string) []DirectoryUser {
	out := []DirectoryUser{}
	if doc == nil {
		return out
	}
	seen := make(map[string]struct{})
	addUser := func(u DirectoryUser) {
		if u.Account == "" && strings.Contains(u.Email, "@") {
			u.Account = accountFromEmailOrUID(u.Email, "")
		}
		if (u.FirstName == "" || u.LastName == "") && u.FullName != "" && !strings.Contains(u.FullName, "@") {
			df, dl := splitFirstLastName(u.FullName)
			u.FirstName = firstNonEmpty(u.FirstName, df)
			u.LastName = firstNonEmpty(u.LastName, dl)
		}
		key := strings.ToLower(firstNonEmpty(u.Account, u.Email, u.FullName))
		if key == "" {
			return
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			out = append(out, u)
		}
	}

	doc.Find("table").Each(func(_ int, table *goquery.Selection) {
		headers := tableHeaders(table)
		table.Find("tr").Each(func(_ int, tr *goquery.Selection) {
			cells := directCells(tr, false)
			if len(cells) == 0 {
				return
			}
			var u DirectoryUser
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
				case strings.Contains(col, "account") || strings.Contains(col, "kennung") || strings.Contains(col, "benutzer") || strings.Contains(col, "user"):
					u.Account = val
				case strings.Contains(col, "mail"):
					name, email := parseDisplayAndEmail(val)
					u.Email = firstNonEmpty(email, val)
					u.FullName = firstNonEmpty(u.FullName, name)
				case strings.Contains(col, "class") || strings.Contains(col, "klasse") || strings.Contains(col, "abteilung"):
					u.Department = val
				case strings.Contains(col, "role") || strings.Contains(col, "rolle") || strings.Contains(col, "typ"):
					u.Role = val
				case strings.Contains(col, "vorname"):
					u.FirstName = val
				case strings.Contains(col, "nachname"):
					u.LastName = val
				case strings.Contains(col, "name"):
					name, email := parseDisplayAndEmail(val)
					u.FullName = firstNonEmpty(name, val)
					u.Email = firstNonEmpty(u.Email, email)
				case u.Email == "" && strings.Contains(val, "@"):
					name, email := parseDisplayAndEmail(val)
					u.Email = firstNonEmpty(email, val)
					u.FullName = firstNonEmpty(u.FullName, name)
				case u.FullName == "":
					u.FullName = val
				}
			}
			if u.FullName == "" && (u.FirstName != "" || u.LastName != "") {
				u.FullName = strings.TrimSpace(u.FirstName + " " + u.LastName)
			}
			if u.Email == "" {
				if href, ok := tr.Find(`a[href^="mailto:"]`).First().Attr("href"); ok {
					u.Email = strings.TrimSpace(href[len("mailto:"):])
				}
			}
			addUser(u)
		})
	})

	doc.Find(`a[href^="mailto:"]`).Each(func(_ int, a *goquery.Selection) {
		email := strings.TrimSpace(a.AttrOr("href", "")[len("mailto:"):])
		if email == "" {
			return
		}
		name := ""
		if txt := cleanText(a); txt != "" && !strings.Contains(txt, "@") {
			name, _ = parseDisplayAndEmail(txt)
		} else if p := a.Parent(); p.Length() > 0 {
			n, _ := parseDisplayAndEmail(strings.ReplaceAll(cleanText(p), email, ""))
			if n != "" && !strings.Contains(n, "@") {
				name = strings.TrimSpace(strings.Trim(n, "<>()[] ,"))
			}
		}
		addUser(DirectoryUser{
			FullName: firstNonEmpty(name, accountFromEmailOrUID(email, "")),
			Email:    email,
		})
	})

	return filterUsersByQuery(out, query)
}
