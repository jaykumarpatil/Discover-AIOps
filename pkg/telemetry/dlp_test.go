package telemetry

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestScrubberSecretsAndPII(t *testing.T) {
	reg := prometheus.NewRegistry()
	s := NewScrubber(WithRegistry(reg))

	pemKey := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAtokenpayloadline1\nMIIEpAIBAAKCAQEAtokenpayloadline2\n-----END RSA PRIVATE KEY-----"
	geminiKey := "AIzaSyD-1234567890abcdefghijklmnopqrstuvwx"
	openaiKey := "sk-proj-abcdefghijklmnopqrstuvwxyz123456"
	ghPat := "ghp_1234567890abcdefghijklmnopQRSTUV"
	giteaPat := "gitea_abcdef1234567890abcdef"
	awsKey := "AKIAIOSFODNN7EXAMPLE"

	cases := []struct {
		name     string
		input    string
		want     string
		notWant  []string
		category string
	}{
		{
			name:     "PEM private key",
			input:    "loaded key:\n" + pemKey + "\ndone",
			want:     "loaded key:\n" + TokenRedactedSecret + "\ndone",
			notWant:  []string{"BEGIN RSA PRIVATE KEY", "MIIEpA"},
			category: CategorySecret,
		},
		{
			name:     "Bearer token",
			input:    "Header Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig ok",
			want:     "Header Bearer " + TokenRedactedSecret + " ok",
			notWant:  []string{"eyJhbGciOiJIUzI1Ni"},
			category: CategorySecret,
		},
		{
			name:     "Authorization header",
			input:    "Authorization: Bearer supersecrettoken12345\nX-Trace: ok",
			want:     "Authorization: " + TokenRedactedSecret + "\nX-Trace: ok",
			notWant:  []string{"supersecrettoken12345"},
			category: CategorySecret,
		},
		{
			name:     "Gemini API key",
			input:    "using key " + geminiKey + " in stage",
			want:     "using key " + TokenRedactedSecret + " in stage",
			notWant:  []string{geminiKey},
			category: CategorySecret,
		},
		{
			name:     "OpenAI API key",
			input:    "key=" + openaiKey,
			want:     "key=" + TokenRedactedSecret,
			notWant:  []string{openaiKey},
			category: CategorySecret,
		},
		{
			name:     "GitHub PAT",
			input:    "token " + ghPat,
			want:     "token " + TokenRedactedSecret,
			notWant:  []string{ghPat},
			category: CategorySecret,
		},
		{
			name:     "Gitea PAT",
			input:    "pat=" + giteaPat,
			want:     "pat=" + TokenRedactedSecret,
			notWant:  []string{giteaPat},
			category: CategorySecret,
		},
		{
			name:     "AWS access key",
			input:    "aws=" + awsKey,
			want:     "aws=" + TokenRedactedSecret,
			notWant:  []string{awsKey},
			category: CategorySecret,
		},
		{
			name:     "Connection string password",
			input:    "connecting to postgres://admin:Sup3rS3cret!@postgres.storage.svc:5432/aiops",
			want:     "connecting to postgres://" + TokenRedactedSecret + "@postgres.storage.svc:5432/aiops",
			notWant:  []string{"Sup3rS3cret!"},
			category: CategorySecret,
		},
		{
			name:     "Plain text key-value secret fields",
			input:    `password=my_db_pass api_key="abc123456" gemini_api_key:xyz987654`,
			want:     `password=` + TokenRedactedSecret + ` api_key="` + TokenRedactedSecret + `" gemini_api_key:` + TokenRedactedSecret,
			notWant:  []string{"my_db_pass", "abc123456", "xyz987654"},
			category: CategorySecret,
		},
		{
			name:     "Email PII",
			input:    "operator alice.smith+ops@example.com approved rollout",
			want:     "operator " + TokenRedactedEmail + " approved rollout",
			notWant:  []string{"alice.smith+ops@example.com"},
			category: CategoryEmail,
		},
		{
			name:     "SSN PII",
			input:    "taxpayer ssn 123-45-6789 logged",
			want:     "taxpayer ssn " + TokenRedactedSSN + " logged",
			notWant:  []string{"123-45-6789"},
			category: CategorySSN,
		},
		{
			name:     "Luhn valid Visa PAN with dashes",
			input:    "card 4532-0151-1283-0366 declined",
			want:     "card " + TokenRedactedPAN + " declined",
			notWant:  []string{"4532-0151-1283-0366"},
			category: CategoryPAN,
		},
		{
			name:     "Luhn valid 15-digit Amex PAN",
			input:    "card=378282246310005",
			want:     "card=" + TokenRedactedPAN,
			notWant:  []string{"378282246310005"},
			category: CategoryPAN,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := testutil.ToFloat64(s.RedactionsCounter().WithLabelValues(BoundaryPodLog, tc.category))
			got := s.ScrubWithBoundary(BoundaryPodLog, tc.input)
			if got != tc.want {
				t.Fatalf("ScrubWithBoundary() =\n  %q\nwant:\n  %q", got, tc.want)
			}
			for _, bad := range tc.notWant {
				if strings.Contains(got, bad) {
					t.Errorf("scrubbed output still contains sensitive substring %q: %q", bad, got)
				}
			}
			after := testutil.ToFloat64(s.RedactionsCounter().WithLabelValues(BoundaryPodLog, tc.category))
			if after <= before {
				t.Errorf("expected aiops_dlp_redactions_total{boundary=%q,category=%q} to increment (before=%v, after=%v)", BoundaryPodLog, tc.category, before, after)
			}

			// Idempotency: re-scrubbing must not alter output or increment counters.
			again := s.ScrubWithBoundary(BoundaryPodLog, got)
			if again != got {
				t.Errorf("ScrubWithBoundary not idempotent: first=%q second=%q", got, again)
			}
			afterAgain := testutil.ToFloat64(s.RedactionsCounter().WithLabelValues(BoundaryPodLog, tc.category))
			if afterAgain != after {
				t.Errorf("idempotent re-scrub incremented counter: before=%v after=%v", after, afterAgain)
			}
		})
	}
}

func TestScrubberLuhnNoFalsePositives(t *testing.T) {
	reg := prometheus.NewRegistry()
	s := NewScrubber(WithRegistry(reg))

	nonPANs := []string{
		"commit=4532015112830366deadbeef0123456789abcdef",
		"non_luhn_card=4532-0151-1283-0367",
		"timestamp_ms=1733588634123",
		"all_zeros=0000000000000000",
		"fencing_token=42 max_tokens=4096 token_count=128",
	}

	for _, in := range nonPANs {
		got := s.ScrubWithBoundary(BoundaryPodLog, in)
		if got != in {
			t.Errorf("false positive redaction!\ninput: %q\ngot:   %q", in, got)
		}
	}

	if cnt := testutil.ToFloat64(s.RedactionsCounter().WithLabelValues(BoundaryPodLog, CategoryPAN)); cnt != 0 {
		t.Errorf("expected 0 PAN redactions for non-PAN inputs, got %v", cnt)
	}
}

func TestScrubJSONPreservesStructureAndRedacts(t *testing.T) {
	reg := prometheus.NewRegistry()
	s := NewScrubber(WithRegistry(reg))

	raw := []byte(`{
		"user_email": "bob@example.org",
		"password": "plain-password-123",
		"api_key": "short-key-val",
		"gemini_api_key": "AIzaSyD-1234567890abcdefghijklmnopqrstuvwx",
		"fencing_token": 9876543210123,
		"secrets": {
			"STRIPE_KEY": "super_secret_stripe_val"
		},
		"note": "card 4111 1111 1111 1111 and ssn 987-65-4321"
	}`)

	out := s.ScrubJSONWithBoundary(BoundaryEventBus, raw)

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("ScrubJSON output is invalid JSON: %v\noutput: %s", err, string(out))
	}

	if parsed["user_email"] != TokenRedactedEmail {
		t.Errorf("user_email = %v, want %s", parsed["user_email"], TokenRedactedEmail)
	}
	if parsed["password"] != TokenRedactedSecret {
		t.Errorf("password = %v, want %s", parsed["password"], TokenRedactedSecret)
	}
	if parsed["api_key"] != TokenRedactedSecret {
		t.Errorf("api_key = %v, want %s", parsed["api_key"], TokenRedactedSecret)
	}
	if parsed["gemini_api_key"] != TokenRedactedSecret {
		t.Errorf("gemini_api_key = %v, want %s", parsed["gemini_api_key"], TokenRedactedSecret)
	}
	if parsed["fencing_token"] != float64(9876543210123) {
		t.Errorf("fencing_token = %v, want 9876543210123", parsed["fencing_token"])
	}
	secretsMap := parsed["secrets"].(map[string]any)
	if secretsMap["STRIPE_KEY"] != TokenRedactedSecret {
		t.Errorf("secrets.STRIPE_KEY = %v, want %s", secretsMap["STRIPE_KEY"], TokenRedactedSecret)
	}
	wantNote := "card " + TokenRedactedPAN + " and ssn " + TokenRedactedSSN
	if parsed["note"] != wantNote {
		t.Errorf("note = %q, want %q", parsed["note"], wantNote)
	}

	// Non-JSON fallback must still scrub cleanly.
	fallback := s.ScrubJSON([]byte("not json email=ops@example.com"))
	if string(fallback) != "not json email="+TokenRedactedEmail {
		t.Errorf("fallback ScrubJSON = %q", string(fallback))
	}
}

func TestScrubberCustomRuleAndConcurrencyAndLinearTime(t *testing.T) {
	reg := prometheus.NewRegistry()
	s := NewScrubber(
		WithRegistry(reg),
		WithCustomRule(CustomDLPRule{
			Name:        "internal_id",
			Category:    "custom_id",
			Replacement: "[REDACTED:PII:INTERNAL_ID]",
			Pattern:     regexp.MustCompile(`\bEMP-\d{6}\b`),
		}),
	)

	got := s.ScrubWithBoundary(BoundaryLLMPrompt, "employee EMP-123456 called")
	if got != "employee [REDACTED:PII:INTERNAL_ID] called" {
		t.Fatalf("custom rule got %q", got)
	}
	if c := testutil.ToFloat64(s.RedactionsCounter().WithLabelValues(BoundaryLLMPrompt, "custom_id")); c != 1 {
		t.Fatalf("expected custom_id counter = 1, got %v", c)
	}

	// Adversarial large input must finish rapidly (RE2 linear-time guarantee).
	large := strings.Repeat("a", 100_000) + " Bearer " + strings.Repeat("X", 64) + " " + strings.Repeat("1", 50_000)
	start := time.Now()
	out := s.Scrub(large)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("scrubbing adversarial input took too long: %v", elapsed)
	}
	if !strings.Contains(out, "Bearer "+TokenRedactedSecret) {
		t.Fatalf("large input did not redact Bearer token")
	}

	// Concurrent safety under -race.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = s.Scrub("email a@b.com card 4532015112830366 ssn 123-45-6789")
			}
		}()
	}
	wg.Wait()
}
