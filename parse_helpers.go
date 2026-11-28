package iserv

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/tidwall/gjson"
)

func looksLikeJSON(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// gstr returns the first non-empty string/number value among keys on a gjson.Result.
// Booleans and nulls are ignored (common PHP quirks such as "subject": false).
func gstr(r gjson.Result, keys ...string) string {
	for _, k := range keys {
		v := r.Get(k)
		if !v.Exists() || v.Type == gjson.Null || v.Type == gjson.True || v.Type == gjson.False || v.IsObject() || v.IsArray() {
			continue
		}
		if s := strings.TrimSpace(v.String()); s != "" {
			return s
		}
	}
	return ""
}

// gint returns the first positive integer (or human byte size) among keys on r.
func gint(r gjson.Result, keys ...string) int64 {
	for _, k := range keys {
		if n := resultInt64(r.Get(k)); n > 0 {
			return n
		}
	}
	return 0
}

func resultInt64(v gjson.Result) int64 {
	if !v.Exists() {
		return 0
	}
	switch v.Type {
	case gjson.Number:
		return v.Int()
	case gjson.String:
		return parseHumanBytes(v.String())
	default:
		return 0
	}
}

// gbool returns the first recognizable boolean value among keys on r.
func gbool(r gjson.Result, keys ...string) (bool, bool) {
	for _, k := range keys {
		if b, ok := resultBool(r.Get(k)); ok {
			return b, true
		}
	}
	return false, false
}

func resultBool(v gjson.Result) (bool, bool) {
	if !v.Exists() || v.Type == gjson.Null {
		return false, false
	}
	switch v.Type {
	case gjson.True:
		return true, true
	case gjson.False:
		return false, true
	case gjson.Number:
		return v.Int() != 0, true
	case gjson.String:
		switch strings.ToLower(strings.TrimSpace(v.String())) {
		case "true", "1", "yes", "ja":
			return true, true
		case "false", "0", "no", "nein":
			return false, true
		}
	default:
		return false, false
	}
	return false, false
}

// garray returns the first JSON array found either at root itself or under any of keys.
func garray(root gjson.Result, keys ...string) []gjson.Result {
	if root.IsArray() {
		return root.Array()
	}
	for _, k := range keys {
		if v := root.Get(k); v.IsArray() {
			return v.Array()
		}
	}
	return nil
}

func gstringSlice(v gjson.Result) []string {
	if !v.IsArray() {
		return nil
	}
	arr := v.Array()
	out := make([]string, 0, len(arr))
	for _, el := range arr {
		if s := strings.TrimSpace(el.String()); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseHumanBytes(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0
	}
	val, err := strconv.ParseFloat(strings.ReplaceAll(fields[0], ",", "."), 64)
	if err != nil {
		return 0
	}
	if len(fields) == 1 {
		return int64(val)
	}
	switch strings.ToUpper(fields[1]) {
	case "KB", "KIB":
		return int64(val * 1024)
	case "MB", "MIB":
		return int64(val * 1024 * 1024)
	case "GB", "GIB":
		return int64(val * 1024 * 1024 * 1024)
	default:
		return int64(val)
	}
}

var commonTimeLayouts = []string{
	time.RFC3339,
	time.RFC3339Nano,
	"2006-01-02T15:04:05-0700",
	"2006-01-02 15:04:05-0700",
	"2006-01-02 15:04:05-07:00",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	time.RFC1123Z,
	time.RFC1123,
	"2006-01-02",
}

func parseTimeString(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if len(s) == 10 {
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t.UTC(), true
		}
	}
	for _, layout := range commonTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), false
		}
	}
	return time.Time{}, false
}

func gtime(v gjson.Result) time.Time {
	if !v.Exists() || v.Type == gjson.Null || v.Type == gjson.False {
		return time.Time{}
	}
	if v.Type == gjson.Number && v.Float() > 0 {
		sec := int64(v.Float())
		nsec := int64((v.Float() - float64(sec)) * 1e9)
		return time.Unix(sec, nsec).UTC()
	}
	s := strings.TrimSpace(v.String())
	if s == "" {
		return time.Time{}
	}
	if sec, err := strconv.ParseInt(s, 10, 64); err == nil && sec > 0 {
		return time.Unix(sec, 0).UTC()
	}
	t, _ := parseTimeString(s)
	return t
}

func cleanText(s *goquery.Selection) string {
	if s == nil || s.Length() == 0 {
		return ""
	}
	return strings.Join(strings.Fields(s.Text()), " ")
}

func tableHeaders(table *goquery.Selection) []string {
	row := table.Find("thead tr").First()
	if row.Length() == 0 {
		row = table.Find("tr").First()
	}
	var headers []string
	row.ChildrenFiltered("th").Each(func(_ int, th *goquery.Selection) {
		headers = append(headers, strings.ToLower(cleanText(th)))
	})
	return headers
}

func directCells(tr *goquery.Selection, includeTH bool) []*goquery.Selection {
	sel := "td"
	if includeTH {
		sel = "th, td"
	}
	var cells []*goquery.Selection
	tr.ChildrenFiltered(sel).Each(func(_ int, cell *goquery.Selection) {
		cells = append(cells, cell)
	})
	return cells
}
