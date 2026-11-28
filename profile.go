package iserv

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/IServify/iserv-go/internal/session"
)

const maxAvatarBytes int64 = 5 * 1024 * 1024

// ProfileService accesses the authenticated user's profile metadata and avatar.
type ProfileService struct {
	client *Client
}

// Get retrieves and parses the authenticated user's profile from IServ.
func (s *ProfileService) Get(ctx context.Context) (*Profile, error) {
	var out *Profile
	err := s.client.do(ctx, "profile.get", func(sess *session.Session) error {
		var doc *goquery.Document
		var lastErr error
		for _, rel := range []string{"/iserv/profile", "/iserv/account/my", "/iserv/account/info"} {
			candidate, getErr := sess.GetHTML(ctx, rel)
			if getErr == nil {
				doc = candidate
				break
			}
			if !session.IsNotFound(getErr) {
				return getErr
			}
			lastErr = getErr
		}
		if doc == nil {
			return lastErr
		}

		prof := parseProfileHTML(doc)
		if prof.Username == "" {
			prof.Username = sess.Credentials.Username
		}
		prof.SchoolDomain = sess.Credentials.Domain
		if prof.Email == "" && prof.Username != "" && prof.SchoolDomain != "" && !strings.Contains(prof.SchoolDomain, ":") {
			prof.Email = prof.Username + "@" + prof.SchoolDomain
		}
		if prof.FullName == "" {
			prof.FullName = strings.TrimSpace(prof.FirstName + " " + prof.LastName)
		}
		if prof.AvatarURL == "" && prof.Username != "" {
			prof.AvatarURL = sess.Credentials.BaseURL() + "/iserv/profile/avatar/" + url.PathEscape(prof.Username)
		}
		out = cloneProfile(prof)
		return nil
	})
	return out, err
}

// Avatar downloads the authenticated user's avatar image bytes and detected MIME type.
func (s *ProfileService) Avatar(ctx context.Context) (*Avatar, error) {
	var out *Avatar
	err := s.client.do(ctx, "profile.avatar", func(sess *session.Session) error {
		escUser := url.PathEscape(sess.Credentials.Username)
		candidates := []string{
			"/iserv/profile/avatar/" + escUser,
			"/iserv/profile/avatar",
			"/iserv/addressbook/public/image/" + escUser + "/128",
		}

		var lastErr error
		for _, rel := range candidates {
			data, ct, getErr := sess.GetBytes(ctx, rel, maxAvatarBytes)
			if getErr != nil {
				lastErr = getErr
				if session.IsNotFound(getErr) {
					continue
				}
				return getErr
			}
			if len(data) == 0 {
				continue
			}
			contentType, _, _ := strings.Cut(ct, ";")
			contentType = strings.TrimSpace(contentType)
			if contentType == "" || !strings.HasPrefix(strings.ToLower(contentType), "image/") {
				detected := http.DetectContentType(data)
				if !strings.HasPrefix(detected, "image/") {
					continue
				}
				contentType = detected
			}
			out = &Avatar{Data: slices.Clone(data), ContentType: contentType}
			return nil
		}
		if lastErr != nil {
			return lastErr
		}
		return newError(ErrNotFound, "profile.avatar", "avatar_not_found", "user avatar was not found", nil)
	})
	return out, err
}

func cloneProfile(p *Profile) *Profile {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Groups = slices.Clone(p.Groups)
	if len(p.Attributes) > 0 {
		cp.Attributes = maps.Clone(p.Attributes)
	}
	return &cp
}

func parseProfileHTML(doc *goquery.Document) *Profile {
	prof := &Profile{Attributes: make(map[string]string)}

	doc.Find(".profile-name, h1, h2:not(.accordion-header)").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		txt := cleanText(s)
		if txt != "" && !strings.EqualFold(txt, "Profile") && !strings.EqualFold(txt, "Profil") && !strings.EqualFold(txt, "My Account") {
			prof.FullName = txt
			return false
		}
		return true
	})

	doc.Find("tr").Each(func(_ int, tr *goquery.Selection) {
		if cells := directCells(tr, true); len(cells) >= 2 {
			applyProfileField(prof, cleanText(cells[0]), cleanText(cells[1]))
		}
	})

	doc.Find("dl").Each(func(_ int, dl *goquery.Selection) {
		var key string
		dl.Children().Each(func(_ int, ch *goquery.Selection) {
			switch goquery.NodeName(ch) {
			case "dt":
				key = cleanText(ch)
			case "dd":
				if key != "" {
					applyProfileField(prof, key, cleanText(ch))
					key = ""
				}
			}
		})
	})

	if prof.Email == "" {
		if href, ok := doc.Find(`a[href^="mailto:"]`).First().Attr("href"); ok {
			prof.Email = strings.TrimSpace(href[len("mailto:"):])
		}
	}

	seen := make(map[string]struct{})
	addGroup := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			prof.Groups = append(prof.Groups, name)
		}
	}
	doc.Find(`a[href*="/iserv/groups/show/"]`).Each(func(_ int, a *goquery.Selection) {
		addGroup(cleanText(a))
	})
	doc.Find("h2.accordion-header[id]").Each(func(_ int, h *goquery.Selection) {
		if strings.HasPrefix(strings.ToLower(h.AttrOr("id", "")), "usergroup") {
			addGroup(cleanText(h))
		}
	})

	if len(prof.Attributes) == 0 {
		prof.Attributes = nil
	}
	return prof
}

func applyProfileField(prof *Profile, rawKey, rawVal string) {
	key := strings.TrimSpace(strings.TrimSuffix(rawKey, ":"))
	val := strings.TrimSpace(rawVal)
	if key == "" || val == "" {
		return
	}
	prof.Attributes[key] = val

	switch strings.ToLower(key) {
	case "account", "username", "benutzername", "benutzeraccount":
		if prof.Username == "" {
			prof.Username = val
		}
	case "name", "full name", "vollständiger name", "anzeigename":
		prof.FullName = val
	case "first name", "vorname", "given name":
		prof.FirstName = val
	case "last name", "nachname", "surname", "familienname":
		prof.LastName = val
	case "e-mail", "email", "mail", "e-mail-adresse":
		prof.Email = val
	case "groups", "gruppen":
		if len(prof.Groups) == 0 {
			for part := range strings.SplitSeq(val, ",") {
				if clean := strings.TrimSpace(part); clean != "" {
					prof.Groups = append(prof.Groups, clean)
				}
			}
		}
	}
}
