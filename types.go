package iserv

import (
	"io"
	"time"
)

// PageMeta describes paginated listing metadata.
type PageMeta struct {
	Limit   int  `json:"limit"`
	Offset  int  `json:"offset"`
	Total   int  `json:"total"`
	HasMore bool `json:"has_more"`
}

// Profile represents a user's IServ account profile.
type Profile struct {
	Username     string            `json:"username"`
	FullName     string            `json:"full_name,omitempty"`
	FirstName    string            `json:"first_name,omitempty"`
	LastName     string            `json:"last_name,omitempty"`
	Email        string            `json:"email,omitempty"`
	SchoolDomain string            `json:"school_domain"`
	AvatarURL    string            `json:"avatar_url,omitempty"`
	Groups       []string          `json:"groups,omitempty"`
	Attributes   map[string]string `json:"attributes,omitempty"`
}

// Avatar holds binary avatar image bytes and its MIME content type.
type Avatar struct {
	Data        []byte `json:"data"`
	ContentType string `json:"content_type"`
}

// Folder represents an IServ mail folder (for example, INBOX, Sent, or Drafts).
type Folder struct {
	Path        string   `json:"path"`
	Name        string   `json:"name"`
	UnreadCount int      `json:"unread_count"`
	TotalCount  int      `json:"total_count"`
	Flags       []string `json:"flags,omitempty"`
}

// Address represents an email participant.
type Address struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

// Attachment describes a file attached to an email message.
type Attachment struct {
	ID          string `json:"id,omitempty"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// EmailSummary holds metadata for an email in a mailbox listing.
type EmailSummary struct {
	UID            string    `json:"uid"`
	Folder         string    `json:"folder"`
	Subject        string    `json:"subject"`
	From           Address   `json:"from"`
	To             []Address `json:"to,omitempty"`
	Date           time.Time `json:"date,omitzero"`
	Seen           bool      `json:"seen"`
	Flagged        bool      `json:"flagged"`
	HasAttachments bool      `json:"has_attachments"`
	Size           int64     `json:"size,omitempty"`
}

// EmailDetail holds full email content including body and attachment metadata.
type EmailDetail struct {
	EmailSummary
	CC          []Address    `json:"cc,omitempty"`
	TextBody    string       `json:"text_body,omitempty"`
	HTMLBody    string       `json:"html_body,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// EmailListOptions specifies folder, pagination, and sorting options for listing emails.
type EmailListOptions struct {
	Folder   string
	Limit    int
	Offset   int
	OrderBy  string
	OrderDir string
}

// EmailPage wraps a page of email summaries and pagination metadata.
type EmailPage struct {
	Items []EmailSummary `json:"items"`
	Meta  PageMeta       `json:"meta"`
}

// FileEntry represents a file or directory in IServ WebDAV storage.
type FileEntry struct {
	Name        string     `json:"name"`
	Path        string     `json:"path"`
	IsDir       bool       `json:"is_dir"`
	Size        int64      `json:"size"`
	ContentType string     `json:"content_type,omitempty"`
	ModifiedAt  *time.Time `json:"modified_at,omitempty"`
	ETag        string     `json:"etag,omitempty"`
}

// FileDownload represents a live downloadable file stream from IServ WebDAV.
// Callers must close Body when finished reading.
type FileDownload struct {
	Body        io.ReadCloser `json:"-"`
	FileName    string        `json:"file_name"`
	ContentType string        `json:"content_type"`
	Size        int64         `json:"size"`
}

// Group represents an IServ school group, class, or course.
type Group struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Account     string `json:"account,omitempty"`
	Description string `json:"description,omitempty"`
	Owner       string `json:"owner,omitempty"`
	FilesPath   string `json:"files_path,omitempty"`
	MemberCount int    `json:"member_count,omitempty"`
}

// GroupMember represents a member belonging to an IServ group.
type GroupMember struct {
	Username string `json:"username,omitempty"`
	FullName string `json:"full_name,omitempty"`
	Email    string `json:"email,omitempty"`
	Role     string `json:"role,omitempty"`
}

// GroupDetail extends [Group] with its membership roster.
type GroupDetail struct {
	Group
	Members []GroupMember `json:"members,omitempty"`
}

// CalendarSource represents a calendar feed available to the user.
type CalendarSource struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Color      string `json:"color,omitempty"`
	Type       string `json:"type,omitempty"`
	CalDAVPath string `json:"caldav_path,omitempty"`
	ReadOnly   bool   `json:"read_only"`
}

// CalendarEvent represents a scheduled appointment or event on an IServ calendar.
type CalendarEvent struct {
	ID          string    `json:"id"`
	CalendarID  string    `json:"calendar_id,omitempty"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Location    string    `json:"location,omitempty"`
	Start       time.Time `json:"start,omitzero"`
	End         time.Time `json:"end,omitzero"`
	AllDay      bool      `json:"all_day"`
	Categories  []string  `json:"categories,omitempty"`
}

// CalendarEventsOptions filters calendar events by date window and optional source ID.
type CalendarEventsOptions struct {
	Start    time.Time
	End      time.Time
	SourceID string
}

// TaskStatus filters IServ exercises by completion status.
type TaskStatus string

const (
	// TaskStatusCurrent lists currently active exercises.
	TaskStatusCurrent TaskStatus = "current"
	// TaskStatusPast lists archived or past exercises.
	TaskStatusPast TaskStatus = "past"
	// TaskStatusAll lists both current and past exercises merged without duplicates.
	TaskStatusAll TaskStatus = "all"
)

// TaskAttachment describes a downloadable file attached to an exercise.
type TaskAttachment struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// TaskSummary represents an assignment row in the IServ exercise overview.
type TaskSummary struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	StartDate string   `json:"start_date,omitempty"`
	DueDate   string   `json:"due_date,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Done      bool     `json:"done"`
	Reviewed  bool     `json:"reviewed"`
	Overdue   bool     `json:"overdue"`
	URL       string   `json:"url,omitempty"`
}

// TaskDetail extends [TaskSummary] with full description, submission, feedback, and attachments.
type TaskDetail struct {
	TaskSummary
	Description string           `json:"description,omitempty"`
	Author      string           `json:"author,omitempty"`
	Submission  string           `json:"submission,omitempty"`
	Feedback    string           `json:"feedback,omitempty"`
	Attachments []TaskAttachment `json:"attachments,omitempty"`
}

// Notification represents a portal alert or activity item in IServ.
type Notification struct {
	ID        string    `json:"id"`
	Module    string    `json:"module,omitempty"`
	Title     string    `json:"title"`
	Message   string    `json:"message,omitempty"`
	URL       string    `json:"url,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	Read      bool      `json:"read"`
}

// DirectoryUser represents a school directory user returned by IServ addressbook or user search.
type DirectoryUser struct {
	Account    string   `json:"account"`
	FullName   string   `json:"full_name"`
	FirstName  string   `json:"first_name,omitempty"`
	LastName   string   `json:"last_name,omitempty"`
	Email      string   `json:"email,omitempty"`
	Role       string   `json:"role,omitempty"`
	AvatarURL  string   `json:"avatar_url,omitempty"`
	Department string   `json:"department,omitempty"`
	Groups     []string `json:"groups,omitempty"`
}
