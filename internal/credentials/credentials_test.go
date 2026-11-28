package credentials_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/IServify/iserv-go/internal/credentials"
)

func TestNew(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		domain        string
		username      string
		password      string
		allowInsecure bool
		wantBaseURL   string
		wantDomain    string
		wantMailAcct  string
		wantErr       bool
		wantIsDomain  bool
		wantCode      string
	}{
		{
			name:         "plain fqdn defaults to https",
			domain:       "School.Example.DE",
			username:     "max.mustermann",
			password:     "secret123",
			wantBaseURL:  "https://school.example.de",
			wantDomain:   "school.example.de",
			wantMailAcct: "max.mustermann@school.example.de",
		},
		{
			name:         "strips iserv login path suffix",
			domain:       "https://school.example.de/iserv/app/login/",
			username:     "max.mustermann",
			password:     "secret123",
			wantBaseURL:  "https://school.example.de",
			wantDomain:   "school.example.de",
			wantMailAcct: "max.mustermann@school.example.de",
		},
		{
			name:         "preserves subpath mount before iserv",
			domain:       "https://portal.example.de/campus/north/iserv/app/login",
			username:     "max.mustermann",
			password:     "secret123",
			wantBaseURL:  "https://portal.example.de/campus/north",
			wantDomain:   "portal.example.de",
			wantMailAcct: "max.mustermann@portal.example.de",
		},
		{
			name:          "allows http localhost when explicitly permitted",
			domain:        "http://127.0.0.1:8080/iserv",
			username:      "alice",
			password:      "pass",
			allowInsecure: true,
			wantBaseURL:   "http://127.0.0.1:8080",
			wantDomain:    "127.0.0.1:8080",
			wantMailAcct:  "",
		},
		{
			name:         "username already email preserves mail account",
			domain:       "school.example.de",
			username:     "alice@other.example.de",
			password:     "pass",
			wantBaseURL:  "https://school.example.de",
			wantDomain:   "school.example.de",
			wantMailAcct: "alice@other.example.de",
		},
		{
			name:         "blocks http scheme by default",
			domain:       "http://school.example.de",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "insecure_scheme",
		},
		{
			name:         "blocks raw ip ssrf target",
			domain:       "https://169.254.169.254",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "ip_not_allowed",
		},
		{
			name:         "blocks localhost ssrf target",
			domain:       "https://localhost",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "internal_domain_not_allowed",
		},
		{
			name:         "blocks .internal domain",
			domain:       "https://metadata.google.internal",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "internal_domain_not_allowed",
		},
		{
			name:         "blocks custom port",
			domain:       "https://school.example.de:8443",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "port_not_allowed",
		},
		{
			name:         "blocks path traversal in subpath",
			domain:       "https://school.example.de/foo/../bar",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "invalid_path",
		},
		{
			name:         "blocks userinfo in domain",
			domain:       "https://user@school.example.de",
			username:     "alice",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: true,
			wantCode:     "invalid_domain",
		},
		{
			name:         "rejects empty username",
			domain:       "school.example.de",
			username:     "   ",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: false,
			wantCode:     "missing_username",
		},
		{
			name:         "rejects control char in username",
			domain:       "school.example.de",
			username:     "alice\r\nbob",
			password:     "pass",
			wantErr:      true,
			wantIsDomain: false,
			wantCode:     "invalid_username",
		},
		{
			name:         "rejects empty password",
			domain:       "school.example.de",
			username:     "alice",
			password:     "",
			wantErr:      true,
			wantIsDomain: false,
			wantCode:     "missing_password",
		},
		{
			name:         "rejects null byte in password",
			domain:       "school.example.de",
			username:     "alice",
			password:     "abc\x00def",
			wantErr:      true,
			wantIsDomain: false,
			wantCode:     "invalid_password",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := credentials.New(tt.domain, tt.username, tt.password, tt.allowInsecure)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (creds=%v)", got)
				}
				if !errors.Is(err, credentials.ErrInvalid) {
					t.Fatalf("expected ErrInvalid, got %v", err)
				}
				ve, ok := errors.AsType[*credentials.ValidationError](err)
				if !ok {
					t.Fatalf("expected *ValidationError, got %T", err)
				}
				if ve.IsDomain != tt.wantIsDomain {
					t.Errorf("IsDomain = %v, want %v", ve.IsDomain, tt.wantIsDomain)
				}
				if ve.Code != tt.wantCode {
					t.Errorf("Code = %q, want %q", ve.Code, tt.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.BaseURL() != tt.wantBaseURL {
				t.Errorf("BaseURL() = %q, want %q", got.BaseURL(), tt.wantBaseURL)
			}
			if got.Domain != tt.wantDomain {
				t.Errorf("Domain = %q, want %q", got.Domain, tt.wantDomain)
			}
			if got.MailAccount() != tt.wantMailAcct {
				t.Errorf("MailAccount() = %q, want %q", got.MailAccount(), tt.wantMailAcct)
			}
		})
	}
}

func TestCredentialsRedactionAndFingerprint(t *testing.T) {
	t.Parallel()

	const secret = "SuperSecretPassword!99"
	c1, err := credentials.New("school.example.de", "alice", secret, false)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	c2, err := credentials.New("school.example.de", "alice", secret, false)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	c3, err := credentials.New("school.example.de", "alice", "DifferentSecret", false)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	if c1.Fingerprint() != c2.Fingerprint() {
		t.Errorf("identical credentials produced different fingerprints")
	}
	if c1.Fingerprint() == c3.Fingerprint() {
		t.Errorf("different passwords produced identical fingerprints")
	}

	for name, formatted := range map[string]string{
		"String":   c1.String(),
		"GoString": fmt.Sprintf("%#v", c1),
		"Printf":   fmt.Sprintf("%v", c1), //nolint:gocritic // explicitly tests fmt.Sprintf("%v") redaction
	} {
		if strings.Contains(formatted, secret) {
			t.Errorf("%s leaked secret password: %s", name, formatted)
		}
		if !strings.Contains(formatted, "[REDACTED]") {
			t.Errorf("%s missing [REDACTED] marker: %s", name, formatted)
		}
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("auth_attempt", "creds", c1)
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("slog output leaked secret password: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "[REDACTED]") {
		t.Fatalf("slog output missing redacted password marker: %s", buf.String())
	}
}
