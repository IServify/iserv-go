package iserv

import (
	"context"
	"encoding/base64"
	"iter"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"

	"github.com/IServify/iserv-go/internal/session"
)

const (
	defaultEmailLimit = 20
	maxEmailLimit     = 100
)

var allowedEmailOrderColumns = map[string]struct{}{
	"date": {}, "subject": {}, "from": {}, "size": {},
}

// EmailService accesses mail folders and messages in IServ webmail, supporting
// both modern /iserv/mail/api/v2 and legacy /iserv/mail/api endpoints.
type EmailService struct {
	client *Client
}

// Folders lists all mail folders available to the authenticated user.
func (s *EmailService) Folders(ctx context.Context) ([]Folder, error) {
	var out []Folder
	err := s.client.do(ctx, "email.folders", func(sess *session.Session) error {
		if account := sess.Credentials.MailAccount(); account != "" {
			v2Path := "/iserv/mail/api/v2/account/" + url.PathEscape(account) + "/mailbox"
			if raw, _, v2Err := sess.GetJSONBytes(ctx, v2Path); v2Err == nil && looksLikeJSON(raw) {
				if folders, parseErr := parseFoldersV2JSON(raw); parseErr == nil {
					out = folders
					return nil
				}
			}
		}

		raw, _, getErr := sess.GetJSONBytes(ctx, "/iserv/mail/api/folder/list")
		if getErr != nil {
			return getErr
		}
		folders, parseErr := parseFoldersJSON(raw)
		if parseErr != nil {
			return parseErr
		}
		out = folders
		return nil
	})
	return out, err
}

// List retrieves a paginated list of email summaries from a folder (defaults to "INBOX").
func (s *EmailService) List(ctx context.Context, opts EmailListOptions) (*EmailPage, error) {
	norm, err := normalizeEmailListOptions(opts)
	if err != nil {
		return nil, err
	}

	var out *EmailPage
	err = s.client.do(ctx, "email.list", func(sess *session.Session) error {
		items, total, fetchErr := fetchEmailList(ctx, sess, norm)
		if fetchErr != nil {
			return fetchErr
		}
		if items == nil {
			items = []EmailSummary{}
		}
		total = max(total, len(items)+norm.Offset)
		out = &EmailPage{
			Items: items,
			Meta: PageMeta{
				Limit:   norm.Limit,
				Offset:  norm.Offset,
				Total:   total,
				HasMore: total > 0 && norm.Offset+norm.Limit < total,
			},
		}
		return nil
	})
	return out, err
}

// All returns a lazy [iter.Seq2] iterator over all emails matching opts across consecutive pages.
func (s *EmailService) All(ctx context.Context, opts EmailListOptions) iter.Seq2[EmailSummary, error] {
	return func(yield func(EmailSummary, error) bool) {
		cur := opts
		if cur.Limit <= 0 {
			cur.Limit = defaultEmailLimit
		}
		for {
			if err := ctx.Err(); err != nil {
				yield(EmailSummary{}, wrapError(ErrUpstreamUnavailable, "email.all", "context_canceled", "iteration canceled", err))
				return
			}
			page, err := s.List(ctx, cur)
			if err != nil {
				yield(EmailSummary{}, err)
				return
			}
			for _, item := range page.Items {
				if !yield(item, nil) {
					return
				}
			}
			if !page.Meta.HasMore || len(page.Items) == 0 {
				return
			}
			cur.Offset += len(page.Items)
		}
	}
}

// Get retrieves full headers, text/HTML body, and attachment metadata for a single message.
func (s *EmailService) Get(ctx context.Context, folder, uid string) (*EmailDetail, error) {
	cleanFolder := firstNonEmpty(folder, "INBOX")
	if strings.ContainsAny(cleanFolder, "\r\n\x00") {
		return nil, newValidationError("email.get", "invalid_folder", "folder contains invalid characters", "folder")
	}
	cleanUID := strings.TrimSpace(uid)
	if cleanUID == "" {
		return nil, newValidationError("email.get", "missing_uid", "message uid is required", "uid")
	}
	if strings.ContainsAny(cleanUID, "\r\n\x00/") {
		return nil, newValidationError("email.get", "invalid_uid", "message uid contains invalid characters", "uid")
	}

	var out *EmailDetail
	err := s.client.do(ctx, "email.get", func(sess *session.Session) error {
		if account := sess.Credentials.MailAccount(); account != "" {
			mbID := base64.RawURLEncoding.EncodeToString([]byte(cleanFolder))
			v2Path := "/iserv/mail/api/v2/account/" + url.PathEscape(account) +
				"/mailbox/" + url.PathEscape(mbID) +
				"/message/" + url.PathEscape(cleanUID)
			if raw, _, v2Err := sess.GetJSONBytes(ctx, v2Path); v2Err == nil && looksLikeJSON(raw) {
				detail, parseErr := parseMessageDetailJSON(raw, cleanFolder, cleanUID)
				if parseErr != nil {
					return parseErr
				}
				out = detail
				return nil
			}
		}

		q := url.Values{"path": {cleanFolder}, "msg": {cleanUID}}
		raw, _, getErr := sess.GetJSONBytes(ctx, "/iserv/mail/api/message?"+q.Encode())
		if getErr != nil {
			return getErr
		}
		detail, parseErr := parseMessageDetailJSON(raw, cleanFolder, cleanUID)
		if parseErr != nil {
			return parseErr
		}
		out = detail
		return nil
	})
	return out, err
}

func normalizeEmailListOptions(opts EmailListOptions) (EmailListOptions, error) {
	folder := firstNonEmpty(opts.Folder, "INBOX")
	if strings.ContainsAny(folder, "\r\n\x00") {
		return EmailListOptions{}, newValidationError("email.list", "invalid_folder", "folder contains invalid characters", "folder")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultEmailLimit
	}
	orderBy := strings.ToLower(firstNonEmpty(opts.OrderBy, "date"))
	if _, ok := allowedEmailOrderColumns[orderBy]; !ok {
		return EmailListOptions{}, newValidationError("email.list", "invalid_order", "order must be one of: date, subject, from, size", "order")
	}
	orderDir := strings.ToLower(firstNonEmpty(opts.OrderDir, "desc"))
	if orderDir != "asc" && orderDir != "desc" {
		return EmailListOptions{}, newValidationError("email.list", "invalid_dir", "dir must be asc or desc", "dir")
	}
	return EmailListOptions{
		Folder:   folder,
		Limit:    min(limit, maxEmailLimit),
		Offset:   max(0, opts.Offset),
		OrderBy:  orderBy,
		OrderDir: orderDir,
	}, nil
}

func fetchEmailList(ctx context.Context, sess *session.Session, norm EmailListOptions) ([]EmailSummary, int, error) {
	if account := sess.Credentials.MailAccount(); account != "" {
		mbID := base64.RawURLEncoding.EncodeToString([]byte(norm.Folder))
		vq := url.Values{
			"mailbox[]": {mbID},
			"limit":     {strconv.Itoa(norm.Limit)},
			"offset":    {strconv.Itoa(norm.Offset)},
			"sort":      {norm.OrderBy},
			"order":     {norm.OrderDir},
		}
		v2Path := "/iserv/mail/api/v2/account/" + url.PathEscape(account) + "/message?" + vq.Encode()
		raw, _, v2Err := sess.GetJSONBytes(ctx, v2Path)
		if v2Err == nil && looksLikeJSON(raw) {
			return parseMessageListJSON(raw, norm.Folder)
		}
		if v2Err != nil && !session.IsNotFound(v2Err) && !session.IsProtocolOrValidation(v2Err) {
			return nil, 0, v2Err
		}
	}

	q := url.Values{
		"path":          {norm.Folder},
		"length":        {strconv.Itoa(norm.Limit)},
		"start":         {strconv.Itoa(norm.Offset)},
		"order[column]": {norm.OrderBy},
		"order[dir]":    {norm.OrderDir},
	}
	raw, _, err := sess.GetJSONBytes(ctx, "/iserv/mail/api/message/list?"+q.Encode())
	if err != nil {
		return nil, 0, err
	}
	return parseMessageListJSON(raw, norm.Folder)
}

func parseFoldersV2JSON(raw []byte) ([]Folder, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "email.folders", "invalid_mail_v2_folders_json", "failed to decode iserv mail v2 folders", nil)
	}
	mailboxes := gjson.GetBytes(raw, "mailboxes")
	if !mailboxes.IsObject() {
		return nil, newError(ErrUpstreamProtocol, "email.folders", "invalid_mail_v2_folders_json", "missing mailboxes field in mail v2 response", nil)
	}

	out := []Folder{}
	seen := make(map[string]struct{})
	addBox := func(mb gjson.Result) {
		p := gstr(mb, "absolutePath", "name", "mailboxId")
		if p == "" {
			return
		}
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		var flags []string
		if t := gstr(mb, "type"); t != "" {
			flags = []string{t}
		}
		out = append(out, Folder{
			Path:        p,
			Name:        firstNonEmpty(gstr(mb, "name"), p),
			UnreadCount: int(gint(mb, "unreadCount")),
			TotalCount:  int(gint(mb, "totalCount")),
			Flags:       flags,
		})
	}

	mailboxes.ForEach(func(_, v gjson.Result) bool {
		if v.IsArray() {
			v.ForEach(func(_, item gjson.Result) bool { addBox(item); return true })
		} else if v.IsObject() {
			addBox(v)
		}
		return true
	})
	if len(out) == 0 {
		return nil, newError(ErrUpstreamProtocol, "email.folders", "invalid_mail_v2_folders_json", "missing mailboxes field in mail v2 response", nil)
	}
	return out, nil
}

func parseFoldersJSON(raw []byte) ([]Folder, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "email.folders", "invalid_mail_folders_json", "failed to decode iserv mail folders", nil)
	}
	nodes := garray(gjson.ParseBytes(raw), "data", "data.folders", "folders")
	out := []Folder{}
	var flatten func([]gjson.Result)
	flatten = func(items []gjson.Result) {
		for _, item := range items {
			p := gstr(item, "path", "id", "name")
			name := firstNonEmpty(gstr(item, "name", "title"), p)
			flags, _, _ := parseEmailFlags(item.Get("flags"))
			if p != "" || name != "" {
				out = append(out, Folder{
					Path:        p,
					Name:        name,
					UnreadCount: int(gint(item, "unread", "unreadCount", "unseen")),
					TotalCount:  int(gint(item, "total", "totalCount", "messages")),
					Flags:       flags,
				})
			}
			if children := item.Get("children"); children.IsArray() {
				flatten(children.Array())
			}
		}
	}
	flatten(nodes)
	return out, nil
}

func parseMessageListJSON(raw []byte, defaultFolder string) ([]EmailSummary, int, error) {
	if !gjson.ValidBytes(raw) {
		return nil, 0, newError(ErrUpstreamProtocol, "email.list", "invalid_mail_list_json", "failed to decode iserv message list", nil)
	}
	root := gjson.ParseBytes(raw)
	rawItems := garray(root, "items", "data", "data.messages", "data.items", "messages")
	items := make([]EmailSummary, 0, len(rawItems))
	for _, r := range rawItems {
		items = append(items, toEmailSummary(r, defaultFolder, ""))
	}
	total := int(gint(root, "total", "recordsFiltered", "recordsTotal", "data.total"))
	if total == 0 {
		total = len(items)
	}
	return items, total, nil
}

func parseMessageDetailJSON(raw []byte, defaultFolder, fallbackUID string) (*EmailDetail, error) {
	if !gjson.ValidBytes(raw) {
		return nil, newError(ErrUpstreamProtocol, "email.get", "invalid_mail_detail_json", "failed to decode iserv message detail", nil)
	}
	root := gjson.ParseBytes(raw)
	if env := root.Get("envelope"); env.IsObject() {
		summary := toEmailSummary(env, defaultFolder, fallbackUID)
		textBody, htmlBody := extractV2Content(root.Get("content"))
		attachments := parseAttachmentsArray(root.Get("attachments"))
		if len(attachments) == 0 {
			attachments = parseAttachmentsArray(env.Get("attachments"))
		}
		if len(attachments) > 0 {
			summary.HasAttachments = true
		}
		return &EmailDetail{
			EmailSummary: summary,
			CC:           parseEmailAddressList(env.Get("cc")),
			TextBody:     textBody,
			HTMLBody:     htmlBody,
			Attachments:  attachments,
		}, nil
	}

	item := root
	if data := root.Get("data"); data.IsObject() {
		item = data
	}
	summary := toEmailSummary(item, defaultFolder, fallbackUID)
	textBody := gstr(item, "textBody", "text", "plain")
	htmlBody := gstr(item, "htmlBody", "html")
	if body := gstr(item, "body"); textBody == "" && htmlBody == "" && body != "" {
		lower := strings.ToLower(body)
		if strings.Contains(lower, "<html") || strings.Contains(lower, "<div") || strings.Contains(lower, "<p>") {
			htmlBody = body
		} else {
			textBody = body
		}
	}
	attachments := parseAttachmentsArray(item.Get("attachments"))
	if len(attachments) > 0 {
		summary.HasAttachments = true
	}
	return &EmailDetail{
		EmailSummary: summary,
		CC:           parseEmailAddressList(item.Get("cc")),
		TextBody:     textBody,
		HTMLBody:     htmlBody,
		Attachments:  attachments,
	}, nil
}

func extractV2Content(content gjson.Result) (string, string) {
	if !content.IsObject() {
		return "", ""
	}
	var textParts, htmlParts []string
	for _, p := range content.Get("plain").Array() {
		if decoded := decodeMaybeBase64(p.Get("content").String()); strings.TrimSpace(decoded) != "" {
			textParts = append(textParts, decoded)
		}
	}
	for _, p := range content.Get("rich").Array() {
		decoded := decodeMaybeBase64(p.Get("content").String())
		if strings.TrimSpace(decoded) == "" {
			continue
		}
		if strings.EqualFold(p.Get("type").String(), "html") {
			htmlParts = append(htmlParts, decoded)
		} else {
			textParts = append(textParts, decoded)
		}
	}
	return strings.Join(textParts, "\n"), strings.Join(htmlParts, "\n")
}

func decodeMaybeBase64(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " <>\t\r\n") {
		return raw
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if decoded, err := enc.DecodeString(trimmed); err == nil && len(decoded) > 0 && utf8.Valid(decoded) {
			return string(decoded)
		}
	}
	return raw
}

func toEmailSummary(r gjson.Result, defaultFolder, fallbackUID string) EmailSummary {
	uid := firstNonEmpty(gstr(r, "uid", "id", "id.uid", "id.id"), fallbackUID)
	folder := firstNonEmpty(gstr(r, "folder", "path"), defaultFolder)

	var from Address
	if fromList := parseEmailAddressList(r.Get("from")); len(fromList) > 0 {
		from = fromList[0]
	}

	_, flagsSeen, flagsFlagged := parseEmailFlags(r.Get("flags"))
	seen, hasSeen := gbool(r, "seen", "read")
	if !hasSeen {
		seen = flagsSeen
	}
	flagged, hasFlagged := gbool(r, "flagged", "starred")
	if !hasFlagged {
		flagged = flagsFlagged
	}
	hasAttach, hasAttachFlag := gbool(r, "hasAttachments", "has_attachments", "attachments")
	if !hasAttachFlag {
		hasAttach = gint(r, "attachmentCount", "attachments") > 0 || len(parseAttachmentsArray(r.Get("attachments"))) > 0
	}

	return EmailSummary{
		UID:            uid,
		Folder:         folder,
		Subject:        gstr(r, "subject"),
		From:           from,
		To:             parseEmailAddressList(r.Get("to")),
		Date:           gtime(r.Get("date")),
		Seen:           seen,
		Flagged:        flagged,
		HasAttachments: hasAttach,
		Size:           gint(r, "size"),
	}
}

func parseAttachmentsArray(v gjson.Result) []Attachment {
	if !v.IsArray() {
		return nil
	}
	arr := v.Array()
	out := make([]Attachment, 0, len(arr))
	for _, a := range arr {
		out = append(out, Attachment{
			ID:          gstr(a, "id", "partId"),
			Filename:    gstr(a, "filename", "fileName", "name"),
			ContentType: gstr(a, "contentType", "content_type", "mimeType"),
			Size:        gint(a, "size"),
		})
	}
	return out
}

func parseEmailFlags(v gjson.Result) (flags []string, seen, flagged bool) {
	if !v.Exists() || v.Type == gjson.Null {
		return nil, false, false
	}
	check := func(name string) {
		lower := strings.ToLower(strings.TrimSpace(name))
		if strings.Contains(lower, "seen") || lower == "read" {
			seen = true
		}
		if strings.Contains(lower, "flagged") || strings.Contains(lower, "starred") {
			flagged = true
		}
	}
	if v.IsArray() {
		for _, el := range v.Array() {
			s := el.String()
			flags = append(flags, s)
			check(s)
		}
	} else if v.IsObject() {
		v.ForEach(func(k, val gjson.Result) bool {
			if b, ok := resultBool(val); ok && b {
				flags = append(flags, k.String())
				check(k.String())
			}
			return true
		})
	}
	return flags, seen, flagged
}

func parseEmailAddressList(v gjson.Result) []Address {
	if !v.Exists() || v.Type == gjson.Null || v.Type == gjson.False {
		return nil
	}
	if v.Type == gjson.String {
		return parseEmailAddressStrings(v.String())
	}
	if v.IsObject() {
		email := gstr(v, "bare_address", "address", "email", "mail")
		name := gstr(v, "name", "personal")
		if email != "" || name != "" {
			return []Address{{Name: name, Email: email}}
		}
		return nil
	}
	if v.IsArray() {
		var out []Address
		for _, el := range v.Array() {
			out = append(out, parseEmailAddressList(el)...)
		}
		return out
	}
	return nil
}

func parseEmailAddressStrings(raw string) []Address {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if parsed, err := mail.ParseAddressList(trimmed); err == nil && len(parsed) > 0 {
		out := make([]Address, 0, len(parsed))
		for _, p := range parsed {
			out = append(out, Address{Name: p.Name, Email: p.Address})
		}
		return out
	}
	if parsed, err := mail.ParseAddress(trimmed); err == nil {
		return []Address{{Name: parsed.Name, Email: parsed.Address}}
	}
	return []Address{{Email: trimmed}}
}
