package dav

import (
	"cmp"
	"context"
	"errors"
	"io"
	"mime/quotedprintable"
	"net/url"
	"strings"

	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav/carddav"

	"github.com/IServify/iserv-go/internal/session"
)

// CardDAVContact represents a contact entry parsed from vCard / CardDAV responses.
type CardDAVContact struct {
	UID        string
	FullName   string
	FirstName  string
	LastName   string
	Email      string
	Role       string
	Department string
	Groups     []string
}

// SearchCardDAVContacts discovers IServ CardDAV addressbooks and queries contacts
// using github.com/emersion/go-webdav/carddav and github.com/emersion/go-vcard.
func SearchCardDAVContacts(ctx context.Context, sess *session.Session, query string) ([]CardDAVContact, error) {
	if sess == nil || sess.HTTPClient == nil {
		return nil, &session.UpstreamError{
			Kind:    session.KindUnauthorized,
			Code:    "unauthorized",
			Message: "no active session",
		}
	}
	trimmedQ := strings.TrimSpace(query)
	if trimmedQ == "" {
		return []CardDAVContact{}, nil
	}

	collections, err := discoverCardDAVCollections(ctx, sess)
	if err != nil {
		return nil, err
	}

	httpClient := safeDAVClient{sess: sess}
	q := &carddav.AddressBookQuery{
		DataRequest: carddav.AddressDataRequest{AllProp: true},
		FilterTest:  carddav.FilterAnyOf,
		PropFilters: []carddav.PropFilter{
			{Name: vcard.FieldFormattedName, TextMatches: []carddav.TextMatch{{Text: trimmedQ}}},
			{Name: vcard.FieldName, TextMatches: []carddav.TextMatch{{Text: trimmedQ}}},
			{Name: vcard.FieldEmail, TextMatches: []carddav.TextMatch{{Text: trimmedQ}}},
			{Name: vcard.FieldNickname, TextMatches: []carddav.TextMatch{{Text: trimmedQ}}},
		},
	}

	seen := make(map[string]struct{})
	out := []CardDAVContact{}
	lowerQ := strings.ToLower(trimmedQ)

	for _, colURL := range collections {
		client, clientErr := carddav.NewClient(httpClient, colURL)
		if clientErr != nil {
			continue
		}
		objs, qErr := client.QueryAddressBook(ctx, "", q)
		if qErr != nil {
			if session.IsUnauthorized(qErr) {
				return nil, qErr
			}
			continue
		}
		for _, obj := range objs {
			if len(obj.Card) == 0 {
				continue
			}
			c, ok := mapVCardContact(obj.Card)
			if !ok || !contactMatchesQuery(c, lowerQ) {
				continue
			}
			key := strings.ToLower(cmp.Or(c.Email, c.UID, c.FullName))
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, c)
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return out, nil
}

func discoverCardDAVCollections(ctx context.Context, sess *session.Session) ([]string, error) {
	const maxCollections = 8
	base := sess.Credentials.BaseURL()
	escUser := url.PathEscape(sess.Credentials.Username)
	roots := []string{
		session.BuildTargetURL(base, "/carddav/public/"),
		session.BuildTargetURL(base, "/carddav/addressbooks/"+escUser+"/"),
		session.BuildTargetURL(base, "/carddav/"),
		session.BuildTargetURL(base, "/iserv/carddav/"),
		session.BuildTargetURL(base, "/.well-known/carddav"),
	}

	httpClient := safeDAVClient{sess: sess}
	seen := make(map[string]struct{}, maxCollections)
	collections := make([]string, 0, maxCollections)

	addCol := func(baseURL *url.URL, abPath string) {
		if len(collections) >= maxCollections || strings.TrimSpace(abPath) == "" {
			return
		}
		ref, err := url.Parse(abPath)
		if err != nil {
			return
		}
		resolved := baseURL.ResolveReference(ref).String()
		if _, dup := seen[resolved]; !dup {
			seen[resolved] = struct{}{}
			collections = append(collections, resolved)
		}
	}

	for _, root := range roots {
		if len(collections) >= maxCollections {
			break
		}
		baseParsed, err := url.Parse(root)
		if err != nil {
			continue
		}
		client, err := carddav.NewClient(httpClient, root)
		if err != nil {
			continue
		}
		books, err := client.FindAddressBooks(ctx, "")
		if err != nil {
			if session.IsUnauthorized(err) {
				return nil, err
			}
			if homeSet, hsErr := client.FindAddressBookHomeSet(ctx, ""); hsErr == nil && homeSet != "" {
				if found, fbErr := client.FindAddressBooks(ctx, homeSet); fbErr == nil {
					books = found
				}
			}
		}
		for _, ab := range books {
			addCol(baseParsed, ab.Path)
		}
	}
	return collections, nil
}

// ParseVCardContacts parses one or more RFC 2426 / 6350 VCARD blocks using github.com/emersion/go-vcard.
func ParseVCardContacts(raw string) []CardDAVContact {
	dec := vcard.NewDecoder(strings.NewReader(raw))
	out := []CardDAVContact{}
	for {
		card, err := dec.Decode()
		if errorsIsEOF(err) {
			break
		}
		if err != nil {
			break
		}
		if c, ok := mapVCardContact(card); ok {
			out = append(out, c)
		}
	}
	return out
}

func errorsIsEOF(err error) bool {
	return errors.Is(err, io.EOF)
}

func mapVCardContact(card vcard.Card) (CardDAVContact, bool) {
	c := CardDAVContact{
		UID:      strings.TrimSpace(decodeField(card.Get(vcard.FieldUID))),
		FullName: strings.TrimSpace(decodeField(card.Get(vcard.FieldFormattedName))),
		Role:     strings.TrimSpace(decodeField(card.Get(vcard.FieldTitle))),
	}

	if name := card.Name(); name != nil {
		c.FirstName = strings.TrimSpace(name.GivenName)
		c.LastName = strings.TrimSpace(name.FamilyName)
	}
	if c.FullName == "" {
		c.FullName = strings.TrimSpace(c.FirstName + " " + c.LastName)
	}
	if c.FullName == "" {
		c.FullName = strings.TrimSpace(decodeField(card.Get(vcard.FieldNickname)))
	}

	if emailField := card.Preferred(vcard.FieldEmail); emailField != nil {
		addr := strings.TrimSpace(decodeField(emailField))
		if len(addr) >= 7 && strings.EqualFold(addr[:7], "mailto:") {
			addr = strings.TrimSpace(addr[7:])
		}
		c.Email = addr
	}

	if orgField := card.Get(vcard.FieldOrganization); orgField != nil {
		rawOrg := decodeField(orgField)
		var clean []string
		for part := range strings.SplitSeq(rawOrg, ";") {
			if t := strings.TrimSpace(part); t != "" {
				clean = append(clean, t)
			}
		}
		c.Department = strings.Join(clean, " / ")
	}

	for _, f := range card[vcard.FieldCategories] {
		for cat := range strings.SplitSeq(decodeField(f), ",") {
			if clean := strings.TrimSpace(cat); clean != "" {
				c.Groups = append(c.Groups, clean)
			}
		}
	}

	if c.FullName == "" && c.Email == "" && c.UID == "" {
		return CardDAVContact{}, false
	}
	return c, true
}

func decodeField(f *vcard.Field) string {
	if f == nil {
		return ""
	}
	if strings.EqualFold(f.Params.Get("ENCODING"), "QUOTED-PRINTABLE") {
		if b, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(f.Value))); err == nil {
			return string(b)
		}
	}
	return f.Value
}

func contactMatchesQuery(c CardDAVContact, lowerQ string) bool {
	if lowerQ == "" {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{
		c.FullName, c.FirstName, c.LastName, c.Email, c.UID, c.Department, c.Role,
	}, " "))
	return strings.Contains(hay, lowerQ)
}
