<div align="center">
  <img src="assets/icon.png" width="128" height="128" alt="iserv-go logo" />

  <h1>iserv-go</h1>

  <p>
    <strong>Unofficial, concurrency-safe Go 1.26 SDK for <a href="https://iserv.de/">IServ</a> school portals</strong><br />
    Auth &amp; OIDC · Profile · Mail · WebDAV Files · Groups · Calendar · Tasks · Alerts · Directory
  </p>

  <p>
    <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26+" /></a>
    <a href="https://pkg.go.dev/github.com/IServify/iserv-go"><img src="https://img.shields.io/badge/pkg.go.dev-reference-007D9C?style=flat-square&logo=go&logoColor=white" alt="Go Reference" /></a>
    <a href="https://github.com/IServify/iserv-go/actions/workflows/test.yml"><img src="https://img.shields.io/github/actions/workflow/status/IServify/iserv-go/test.yml?branch=main&label=CI&style=flat-square&logo=github" alt="CI" /></a>
    <a href="https://github.com/IServify/iserv-go/actions/workflows/lint.yml"><img src="https://img.shields.io/github/actions/workflow/status/IServify/iserv-go/lint.yml?branch=main&label=Lint&style=flat-square&logo=github" alt="Lint" /></a>
    <a href="https://github.com/IServify/iserv-go/actions/workflows/security.yml"><img src="https://img.shields.io/github/actions/workflow/status/IServify/iserv-go/security.yml?branch=main&label=Security&style=flat-square&logo=github" alt="Security" /></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-A6E3A1?style=flat-square" alt="MIT License" /></a>
  </p>

  <p>
    <a href="#quick-start">Quick Start</a> ·
    <a href="#architecture">Architecture</a> ·
    <a href="#services">Services</a> ·
    <a href="#options">Options</a> ·
    <a href="#security">Security</a>
  </p>
</div>

> [!NOTE]
> **Unofficial Project** — `iserv-go` is an independent, community-built open-source Go SDK and is **not** affiliated with, endorsed by, or officially connected to **IServ GmbH**. All trademarks belong to their respective owners.

---

## Quick Start

### Install

```bash
go get github.com/IServify/iserv-go@latest
```

### Minimal Example

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/IServify/iserv-go"
)

func main() {
	ctx := context.Background()

	client, err := iserv.New(ctx, "school.example.de", "alice", "secret")
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close(ctx)

	profile, err := client.Profile.Get(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Signed in as %s <%s>\n", profile.FullName, profile.Email)
}
```

<div align="center">
  <img src="assets/demo.gif" alt="iserv-go quick start demo" width="100%" />
</div>

<details>
<summary><strong>More Examples (Mail, Files, Tasks &amp; Runnable Demo)</strong></summary>

```go
// List latest 5 inbox messages
inbox, err := client.Email.List(ctx, iserv.EmailListOptions{Folder: "INBOX", Limit: 5})

// Stream all messages lazily across pages (Go iter.Seq2)
for msg, err := range client.Email.All(ctx, iserv.EmailListOptions{Folder: "INBOX"}) {
	if err != nil {
		return err
	}
	fmt.Println(msg.Subject)
}

// Browse WebDAV files & list current assignments
entries, err := client.Files.List(ctx, "/")
tasks, err := client.Tasks.List(ctx, iserv.TaskStatusCurrent)
```

Run the included standalone example in [examples/basic/main.go](examples/basic/main.go):

```bash
ISERV_DOMAIN="school.example.de" ISERV_USERNAME="alice" ISERV_PASSWORD="secret" go run ./examples/basic
```

</details>

---

## Architecture

Built on a small, vetted set of Go libraries (`goquery`, `emersion/go-webdav`, `emersion/go-ical`, `emersion/go-vcard`, `tidwall/gjson`, `golang.org/x/sync`, and `TallSmaN/pnmd`):

```text
Your Go App
    │
    ▼
iserv.Client  (concurrency-safe · singleflight re-auth · pnmd slog logger)
    ├── Profile        goquery HTML profile parser & binary avatar detection
    ├── Email          Mail API v2 JSON (gjson) ──▶ legacy Mail API v1 fallback
    ├── Files          RFC 4918 WebDAV (emersion/go-webdav PROPFIND / streaming GET)
    ├── Groups         goquery HTML roster parser ──▶ WebDAV /Groups fallback
    ├── Calendar       JSON feeds ──▶ CalDAV REPORT / go-ical fallback
    ├── Tasks          Current / past / concurrent merged exercises (errgroup)
    ├── Notifications  Portal JSON routes ──▶ goquery HTML fallback
    └── Directory      Autocomplete / Mail v2 ──▶ CardDAV (go-vcard) ──▶ HTML fallback
    │
    ▼
internal/
    ├── credentials    SSRF hostname validation, subpath normalization, secret redaction
    ├── session        Tuned http.Transport, HTTPS & same-host redirects, goquery form + OIDC auth
    └── dav            XXE-safe transport guard, WebDAV / CalDAV / CardDAV / iCal / vCard adapters
```

---

## Services

| Service | Methods | Protocols & Automatic Fallbacks |
|---|---|---|
| `client.Profile` | `Get`, `Avatar` | `goquery` HTML profile parsing (`/iserv/profile`, `/iserv/account/my`), binary avatar detection |
| `client.Email` | `Folders`, `List`, `All` (`iter.Seq2`), `Get` | Modern `/iserv/mail/api/v2` JSON (`gjson`) with automatic legacy `/iserv/mail/api` fallback |
| `client.Files` | `List`, `Download`, `DownloadTo` | RFC 4918 WebDAV (`emersion/go-webdav`) with path-traversal and XXE guards |
| `client.Groups` | `List`, `Get` | `goquery` HTML group roster parsing with WebDAV `/Groups` and `/Gruppen` fallback |
| `client.Calendar` | `List`, `Events` | JSON feeds, per-source feeds, and RFC 4791 CalDAV `REPORT` / `go-ical` fallback |
| `client.Tasks` | `List`, `Get` | Current, past, or concurrently fetched (`errgroup.WithContext`) merged assignments |
| `client.Notifications` | `List`, `MarkRead`, `MarkAllRead` | Portal JSON routes with `goquery` HTML fallback |
| `client.Directory` | `SearchUsers` | Autocomplete API, Mail v2, dynamic route discovery, RFC 6352 CardDAV (`go-vcard`), HTML fallback |

---

## Options

### Functional Options

Options validate inputs eagerly at construction time and wrap invalid inputs with `iserv.ErrValidation`. Use `iserv.NewUnauthenticated(...)` for lazy sign-in on first call.

```go
client, err := iserv.New(
	ctx,
	"https://portal.example.de/school/iserv", // supports bare domains, full URLs & subpaths
	username,
	password,
	iserv.WithTimeout(15*time.Second),
	iserv.WithMaxBodyBytes(10<<20),
	iserv.WithUserAgent("my-school-app/1.0"),
	iserv.WithLogger(iserv.NewLogger(os.Stderr, slog.LevelInfo)), // defaults to slog.DiscardHandler
	iserv.WithAutoReauth(true),
)
```

### Typed Errors

Every error returns `*iserv.Error` wrapping canonical sentinels, compatible with `errors.Is` and Go 1.26 `errors.AsType`:

```go
_, err := client.Profile.Get(ctx)
if errors.Is(err, iserv.ErrInvalidCredentials) {
	// Wrong username or password
} else if sdkErr, ok := errors.AsType[*iserv.Error](err); ok {
	fmt.Printf("op=%s code=%s status=%d\n", sdkErr.Op, sdkErr.Code, sdkErr.StatusCode)
}
```

---

## Security

- **Single-flight session coalescing** — Concurrent calls on an expired session coalesce via `golang.org/x/sync/singleflight` into a single re-authentication round-trip (`WithAutoReauth`).
- **SSRF & redirect protection** — Blocks raw IPs, `localhost`, `.local`, `.internal`, custom ports, HTTP downgrades, and cross-host redirects by default.
- **XXE & memory guards** — Rejects `<!DOCTYPE` and `<!ENTITY` in all DAV XML payloads and bounds response reads via `io.LimitReader`.
- **Secret redaction** — Credentials are redacted in `String()`, `GoString()`, and `slog.LogValuer` (including when logged with `iserv.NewLogger`).

---

## Related

- **[IServify/iserv-cli](https://github.com/IServify/iserv-cli)** — Unofficial interactive Bubble Tea TUI & scriptable CLI built on `iserv-go`

## License

Released under the [MIT License](LICENSE).
