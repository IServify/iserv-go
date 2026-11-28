package iserv

import (
	"context"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/sync/errgroup"

	"github.com/IServify/iserv-go/internal/session"
)

// TasksService accesses student exercises and assignments (Aufgaben).
type TasksService struct {
	client *Client
}

// List retrieves assignments filtered by status ([TaskStatusCurrent], [TaskStatusPast],
// or [TaskStatusAll]). Empty status defaults to [TaskStatusCurrent].
// When [TaskStatusAll] is requested, current and past task pages are fetched concurrently.
func (s *TasksService) List(ctx context.Context, rawStatus TaskStatus) ([]TaskSummary, error) {
	statusStr := strings.ToLower(strings.TrimSpace(string(rawStatus)))
	if statusStr == "" {
		statusStr = string(TaskStatusCurrent)
	}
	status := TaskStatus(statusStr)
	switch status {
	case TaskStatusCurrent, TaskStatusPast, TaskStatusAll:
	default:
		return nil, newValidationError("tasks.list", "invalid_task_status", "status must be one of: current, past, all", "status")
	}

	var out []TaskSummary
	err := s.client.do(ctx, "tasks.list", func(sess *session.Session) error {
		switch status {
		case TaskStatusCurrent:
			doc, err := sess.GetHTML(ctx, "/iserv/exercise")
			if err != nil {
				return err
			}
			out = parseTaskListHTML(doc, sess.Credentials.BaseURL())
			return nil
		case TaskStatusPast:
			doc, err := sess.GetHTML(ctx, "/iserv/exercise?filter%5Bstatus%5D=past")
			if err != nil {
				return err
			}
			out = parseTaskListHTML(doc, sess.Credentials.BaseURL())
			return nil
		case TaskStatusAll:
			var curDoc, pastDoc *goquery.Document
			g, gctx := errgroup.WithContext(ctx)
			g.Go(func() error {
				var err error
				curDoc, err = sess.GetHTML(gctx, "/iserv/exercise")
				return err
			})
			g.Go(func() error {
				var err error
				pastDoc, err = sess.GetHTML(gctx, "/iserv/exercise?filter%5Bstatus%5D=past")
				return err
			})
			if err := g.Wait(); err != nil {
				return err
			}

			base := sess.Credentials.BaseURL()
			combined := parseTaskListHTML(curDoc, base)
			seen := make(map[string]struct{}, len(combined))
			for _, t := range combined {
				seen[t.ID] = struct{}{}
			}
			for _, t := range parseTaskListHTML(pastDoc, base) {
				if _, dup := seen[t.ID]; !dup {
					seen[t.ID] = struct{}{}
					combined = append(combined, t)
				}
			}
			out = combined
			return nil
		}
		return nil
	})
	return out, err
}

// Get retrieves full details, description, submission, feedback, and attachments for an exercise ID.
func (s *TasksService) Get(ctx context.Context, rawID string) (*TaskDetail, error) {
	id := strings.TrimSpace(rawID)
	if !isValidTaskID(id) {
		return nil, newValidationError("tasks.get", "invalid_task_id", "task id must be a valid alphanumeric identifier", "id")
	}

	var out *TaskDetail
	err := s.client.do(ctx, "tasks.get", func(sess *session.Session) error {
		rel := "/iserv/exercise/show/" + url.PathEscape(id)
		doc, getErr := sess.GetHTML(ctx, rel)
		if getErr != nil {
			return getErr
		}
		out = parseTaskDetailHTML(doc, id, sess.Credentials.BaseURL(), sess.Credentials.BaseURL()+rel)
		return nil
	})
	return out, err
}

func isValidTaskID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		ch := id[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_'
		if !ok {
			return false
		}
	}
	return true
}

func parseTaskListHTML(doc *goquery.Document, baseURL string) []TaskSummary {
	tasks := []TaskSummary{}
	seen := make(map[string]struct{})

	doc.Find("table").Each(func(_ int, table *goquery.Selection) {
		headers := tableHeaders(table)
		table.Find("tr").Each(func(_ int, tr *goquery.Selection) {
			cells := directCells(tr, false)
			link := tr.Find(`a[href*="/iserv/exercise/show/"]`).First()
			if len(cells) == 0 || link.Length() == 0 {
				return
			}
			href := link.AttrOr("href", "")
			id := extractTaskIDFromHref(href)
			if id == "" {
				return
			}
			if _, dup := seen[id]; dup {
				return
			}
			seen[id] = struct{}{}

			item := TaskSummary{
				ID:      id,
				Title:   cleanText(link),
				URL:     session.BuildTargetURL(baseURL, href),
				Overdue: hasOverdueIndicator(tr),
			}
			for idx, cell := range cells {
				col := ""
				if idx < len(headers) {
					col = headers[idx]
				}
				txt := cleanText(cell)
				switch {
				case strings.Contains(col, "start") || strings.Contains(col, "beginn") || col == "von":
					item.StartDate = txt
				case isDueKey(col):
					item.DueDate = extractDeadlineText(cell, txt)
					if hasOverdueIndicator(cell) {
						item.Overdue = true
					}
				case strings.Contains(col, "tag") || strings.Contains(col, "fach") || strings.Contains(col, "schlag"):
					item.Tags = extractTags(cell)
				case strings.Contains(col, "done") || strings.Contains(col, "erledigt") || strings.Contains(col, "abgegeben"):
					item.Done = isPositiveStatusCell(cell)
				case strings.Contains(col, "review") || strings.Contains(col, "korrig") || strings.Contains(col, "rückmeld"):
					item.Reviewed = isPositiveStatusCell(cell)
				case col == "":
					switch idx {
					case 1:
						item.StartDate = txt
					case 2:
						item.DueDate = txt
						if hasOverdueIndicator(cell) {
							item.Overdue = true
						}
					case 3:
						item.Tags = extractTags(cell)
					case 4:
						item.Done = isPositiveStatusCell(cell)
					case 5:
						item.Reviewed = isPositiveStatusCell(cell)
					}
				}
			}
			if len(item.Tags) == 0 {
				tr.Find(".badge, .label-info, .label-default").Each(func(_ int, b *goquery.Selection) {
					if t := cleanText(b); t != "" {
						item.Tags = append(item.Tags, t)
					}
				})
			}
			tasks = append(tasks, item)
		})
	})
	return tasks
}

func parseTaskDetailHTML(doc *goquery.Document, id, baseURL, taskURL string) *TaskDetail {
	detail := &TaskDetail{TaskSummary: TaskSummary{ID: id, URL: taskURL}}

	doc.Find("h1, h2, .panel-title").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if txt := cleanTaskHeading(cleanText(s)); txt != "" && !isGenericTaskHeading(txt) {
			detail.Title = txt
			return false
		}
		return true
	})
	if detail.Title == "" {
		if txt := cleanTaskPageTitle(cleanText(doc.Find("title").First())); txt != "" && !isGenericTaskHeading(txt) {
			detail.Title = txt
		}
	}

	doc.Find("dl").Each(func(_ int, dl *goquery.Selection) {
		var key string
		dl.Children().Each(func(_ int, ch *goquery.Selection) {
			switch goquery.NodeName(ch) {
			case "dt":
				key = cleanText(ch)
			case "dd":
				if key != "" {
					applyTaskMeta(detail, key, ch)
					key = ""
				}
			}
		})
	})

	doc.Find("table").Each(func(_ int, table *goquery.Selection) {
		headers := tableHeaders(table)
		table.Find("tr").Each(func(_ int, tr *goquery.Selection) {
			if len(headers) > 0 {
				for idx, cell := range directCells(tr, false) {
					if idx < len(headers) && headers[idx] != "" {
						applyTaskMeta(detail, headers[idx], cell)
					}
				}
			}
			if cells := directCells(tr, true); len(cells) == 2 && (goquery.NodeName(cells[0]) == "th" || len(headers) == 0) {
				applyTaskMeta(detail, cleanText(cells[0]), cells[1])
			}
		})
	})

	for _, sel := range []string{".exercise-description", "#description", ".panel-body", ".card-body"} {
		if txt := cleanText(doc.Find(sel).First()); txt != "" {
			detail.Description = txt
			break
		}
	}
	if detail.Submission == "" {
		detail.Submission = cleanText(doc.Find(".exercise-submission").First())
	}
	if detail.Feedback == "" {
		detail.Feedback = cleanText(doc.Find(".exercise-feedback").First())
	}

	seenAttach := make(map[string]struct{})
	doc.Find(`a[download], a[href*="/attachment"], a[href*="/download"], a[href*="/exercise/file"]`).Each(func(_ int, a *goquery.Selection) {
		resolved := session.BuildTargetURL(baseURL, strings.TrimSpace(a.AttrOr("href", "")))
		if resolved == "" {
			return
		}
		if _, dup := seenAttach[resolved]; dup {
			return
		}
		seenAttach[resolved] = struct{}{}
		detail.Attachments = append(detail.Attachments, TaskAttachment{
			Name: firstNonEmpty(cleanText(a), resolved),
			URL:  resolved,
		})
	})
	return detail
}

func isDueKey(k string) bool {
	return strings.Contains(k, "due") || strings.Contains(k, "deadline") ||
		strings.Contains(k, "ende") || strings.Contains(k, "abgabe") ||
		strings.Contains(k, "fällig") || k == "bis"
}

func applyTaskMeta(detail *TaskDetail, rawKey string, valNode *goquery.Selection) {
	key := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(rawKey, ":")))
	val := cleanText(valNode)
	if key == "" {
		return
	}
	switch {
	case key == "author" || key == "autor" || key == "teacher" || key == "created by" || //nolint:misspell // German IServ label "Autor"
		key == "erstellt von" || key == "ersteller" || key == "lehrkraft" || key == "aufgabensteller" || key == "von":
		if val != "" {
			detail.Author = val
		}
	case strings.Contains(key, "start") || strings.Contains(key, "beginn"):
		if val != "" {
			detail.StartDate = extractDeadlineText(valNode, val)
		}
	case isDueKey(key):
		if dl := extractDeadlineText(valNode, val); dl != "" {
			detail.DueDate = dl
		}
		if hasOverdueIndicator(valNode) {
			detail.Overdue = true
		}
	case strings.Contains(key, "tag") || strings.Contains(key, "fach"):
		if tags := extractTags(valNode); len(tags) > 0 {
			detail.Tags = tags
		} else if val != "" {
			for part := range strings.SplitSeq(val, ",") {
				if clean := strings.TrimSpace(part); clean != "" {
					detail.Tags = append(detail.Tags, clean)
				}
			}
		}
	case strings.Contains(key, "done") || strings.Contains(key, "erledigt") || strings.Contains(key, "abgegeben"):
		detail.Done = isPositiveStatusCell(valNode)
	case strings.Contains(key, "review") || strings.Contains(key, "korrig") || strings.Contains(key, "rückmeld"):
		if strings.Contains(key, "feedback") || strings.Contains(key, "kommentar") || (strings.Contains(key, "rückmeldung") && len(val) > 8) {
			detail.Feedback = val
		} else {
			detail.Reviewed = isPositiveStatusCell(valNode)
		}
	case strings.Contains(key, "feedback") || strings.Contains(key, "kommentar"):
		detail.Feedback = val
	case strings.Contains(key, "submission") || (strings.Contains(key, "abgabe") && val != ""):
		detail.Submission = val
	case strings.Contains(key, "description") || strings.Contains(key, "beschreibung"):
		if detail.Description == "" {
			detail.Description = val
		}
	}
}

func cleanTaskHeading(raw string) string {
	txt := strings.TrimSpace(raw)
	for _, suffix := range []string{" - Exercises", " - Aufgaben"} {
		txt = strings.TrimSuffix(txt, suffix)
	}
	return strings.TrimSpace(txt)
}

func cleanTaskPageTitle(raw string) string {
	txt := strings.TrimSpace(raw)
	if before, _, ok := strings.Cut(txt, " - "); ok && before != "" {
		txt = strings.TrimSpace(before)
	}
	return cleanTaskHeading(txt)
}

func isGenericTaskHeading(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "exercises", "aufgaben", "submission", "abgabe", "feedback", "rückmeldung",
		"attachments", "anhänge", "description", "beschreibung", "iserv", "navigation", "menu":
		return true
	default:
		return false
	}
}

func extractDeadlineText(cell *goquery.Selection, fallback string) string {
	if firstLI := cleanText(cell.Find("li").First()); firstLI != "" {
		return firstLI
	}
	return fallback
}

func extractTags(cell *goquery.Selection) []string {
	var tags []string
	cell.Find("span, .badge, .label").Each(func(_ int, s *goquery.Selection) {
		if t := cleanText(s); t != "" {
			tags = append(tags, t)
		}
	})
	if len(tags) > 0 {
		return tags
	}
	raw := cleanText(cell)
	if raw == "" {
		return nil
	}
	for part := range strings.SplitSeq(raw, ",") {
		if clean := strings.TrimSpace(part); clean != "" {
			tags = append(tags, clean)
		}
	}
	return tags
}

func isPositiveStatusCell(node *goquery.Selection) bool {
	if node == nil || node.Length() == 0 {
		return false
	}
	if node.Find(".fa-check, .text-success, .label-success, .badge-success").Length() > 0 {
		return true
	}
	switch strings.ToLower(cleanText(node)) {
	case "ja", "yes", "true", "done", "erledigt", "abgegeben", "korrigiert", "✓":
		return true
	}
	return false
}

func hasOverdueIndicator(node *goquery.Selection) bool {
	const sel = ".text-danger, .label-danger, .badge-danger, .overdue"
	return node != nil && (node.Is(sel) || node.Find(sel).Length() > 0)
}

func extractTaskIDFromHref(href string) string {
	_, rest, ok := strings.Cut(href, "/iserv/exercise/show/")
	if !ok {
		return ""
	}
	if q := strings.IndexAny(rest, "?#"); q >= 0 {
		rest = rest[:q]
	}
	rest, _, _ = strings.Cut(strings.Trim(rest, "/"), "/")
	return rest
}
