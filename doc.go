// Package iserv provides a lightweight, concurrency-safe Go 1.26 SDK for
// interacting with IServ school portals.
//
// It supports web form and OIDC handoff authentication, subpath-mounted portals,
// automatic single-flight session renewal, structured logging via
// [github.com/TallSmaN/pnmd] ([NewLogger]), and eight domain services:
//
//   - [ProfileService] for user profile metadata and avatars
//   - [EmailService] for mail folders, paginated listings, lazy iterators, and full messages
//   - [FilesService] for RFC 4918 WebDAV directory browsing and streaming downloads
//   - [GroupsService] for school groups, classes, and membership rosters
//   - [CalendarService] for calendar sources and events (JSON feeds and CalDAV fallback)
//   - [TasksService] for student exercises (Aufgaben), submissions, and attachments
//   - [NotificationsService] for portal alerts and read-state management
//   - [DirectoryService] for user lookup across autocomplete, CardDAV, and addressbook routes
//
// # Concurrency Safety
//
// A [Client] and all of its attached services are safe for concurrent use by
// multiple goroutines. Concurrent lazy logins and session refreshes are
// coalesced via [golang.org/x/sync/singleflight] so only a single upstream
// authentication request executes at a time.
//
// # Error Handling
//
// All methods return wrapped errors compatible with [errors.Is] against the
// package sentinel errors ([ErrInvalidDomain], [ErrValidation],
// [ErrInvalidCredentials], [ErrUnauthorized], [ErrForbidden], [ErrNotFound],
// [ErrUpstreamUnavailable], [ErrUpstreamProtocol], [ErrResponseTooLarge]) and
// with [errors.AsType] against [*Error].
//
// # Quick Start
//
//	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
//	defer cancel()
//
//	client, err := iserv.New(ctx, "school.iserv.de", "max.mustermann", "secret")
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer client.Close(context.Background())
//
//	profile, err := client.Profile.Get(ctx)
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println(profile.FullName, profile.Email)
package iserv
