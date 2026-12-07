package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

// Canonical DLP replacement tokens matching the UI highlighter pattern
// `\[REDACTED:(SECRET|PII)(?::[A-Z_]+)?\]`.
const (
	TokenRedactedSecret = "[REDACTED:SECRET]"
	TokenRedactedEmail  = "[REDACTED:PII:EMAIL]"
	TokenRedactedPAN    = "[REDACTED:PII:PAN]"
	TokenRedactedSSN    = "[REDACTED:PII:SSN]"
)

// Canonical DLP enforcement boundaries across the 4-boundary architecture.
const (
	BoundaryDefault   = "default"
	BoundaryPodLog    = "pod_log"
	BoundaryEventBus  = "event_bus"
	BoundaryOTelSpan  = "otel_span"
	BoundaryLLMPrompt = "llm_prompt"
	BoundaryProfiler  = "profiler"
)

// Canonical DLP redaction categories exported as Prometheus labels.
const (
	CategorySecret = "secret"
	CategoryEmail  = "email"
	CategoryPAN    = "pan"
	CategorySSN    = "ssn"
)

// Pre-compiled linear-time Go RE2 regular expressions (zero catastrophic backtracking).
var (
	rePEMPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reURLCreds      = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^:@/\s"'<>]*):([^@/\s"'<>]+)@`)
	reAuthHeader    = regexp.MustCompile(`(?i)(authorization\s*:\s*)(?:(?:bearer|basic|token)\s+)?(\[REDACTED:[A-Z0-9_:]+\]|[^\r\n"',}\]]+)`)
	reBearerToken   = regexp.MustCompile(`(?i)\b(bearer\s+)([A-Za-z0-9\-._~+/]{8,}=*)`)

	reGeminiAPIKey = regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35,}\b`)
	reOpenAIKey    = regexp.MustCompile(`\bsk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9\-_]{20,}\b`)
	reGitHubPAT    = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`)
	reGitLabPAT    = regexp.MustCompile(`\bglpat-[A-Za-z0-9\-_]{20,}\b`)
	reGiteaPAT     = regexp.MustCompile(`\bgitea_[A-Za-z0-9\-_]{16,}\b`)
	reAWSAccessKey = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)

	// Secret key-value patterns in plain text / YAML / env / JSON fragments.
	// Matches canonical secret field names without catching benign counters like max_tokens or fencing_token.
	secretKeyPattern = `(?:password|passwd|pwd|db_password|token|access_token|refresh_token|id_token|auth_token|bearer_token|api_token|gitea_token|secret|client_secret|webhook_secret|hmac_secret|session_secret|api_key|apikey|api-key|authorization|private_key|private-key|client_key_data|client-key-data|gemini_api_key|openai_api_key|aws_secret_access_key)`

	reJSONSecretKV = regexp.MustCompile(`(?i)("` + secretKeyPattern + `"\s*:\s*")([^"]+)(")`)
	reTextSecretKV = regexp.MustCompile(`(?i)(^|[\s,;{(&])(` + secretKeyPattern + `)(\s*[=:]\s*)(?:"([^"]+)"|'([^']+)'|(\[REDACTED:[A-Z0-9_:]+\]|[^\s"',;}\])&]+))`)

	reEmail = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
	reSSN   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)

	// Candidate PAN matcher: 13-19 digits optionally separated by single spaces or dashes.
	// Validated with LuhnValid and boundary checks so SHAs/timestamps are never falsely redacted.
	rePANCandidate = regexp.MustCompile(`\d(?:[ -]?\d){12,18}`)
)

// secretKeySet stores normalized (lowercase, hyphens replaced by underscores) secret field names.
var secretKeySet = map[string]struct{}{
	"password":              {},
	"passwd":                {},
	"pwd":                   {},
	"db_password":           {},
	"token":                 {},
	"access_token":          {},
	"refresh_token":         {},
	"id_token":              {},
	"auth_token":            {},
	"bearer_token":          {},
	"api_token":             {},
	"gitea_token":           {},
	"secret":                {},
	"client_secret":         {},
	"webhook_secret":        {},
	"hmac_secret":           {},
	"session_secret":        {},
	"api_key":               {},
	"apikey":                {},
	"authorization":         {},
	"private_key":           {},
	"client_key_data":       {},
	"gemini_api_key":        {},
	"openai_api_key":        {},
	"aws_secret_access_key": {},
}

// CustomDLPRule defines an additional linear-time RE2 redaction rule.
type CustomDLPRule struct {
	Name        string
	Category    string
	Replacement string
	Pattern     *regexp.Regexp
}

// ScrubberOption configures a Scrubber instance.
type ScrubberOption func(*scrubberConfig)

type scrubberConfig struct {
	registry    prometheus.Registerer
	customRules []CustomDLPRule
}

// WithRegistry sets the Prometheus registerer used for aiops_dlp_redactions_total.
func WithRegistry(reg prometheus.Registerer) ScrubberOption {
	return func(c *scrubberConfig) {
		if reg != nil {
			c.registry = reg
		}
	}
}

// WithCustomRule appends a custom RE2 redaction rule to the Scrubber.
func WithCustomRule(rule CustomDLPRule) ScrubberOption {
	return func(c *scrubberConfig) {
		if rule.Pattern != nil && rule.Replacement != "" {
			if rule.Category == "" {
				rule.Category = CategorySecret
			}
			c.customRules = append(c.customRules, rule)
		}
	}
}

// Scrubber performs linear-time Secret + PII redaction and tracks Prometheus metrics.
type Scrubber struct {
	redactions  *prometheus.CounterVec
	customRules []CustomDLPRule
}

// NewScrubber constructs a Scrubber with the canonical Secret + PII rule engine
// and registers aiops_dlp_redactions_total{boundary,category}.
func NewScrubber(opts ...ScrubberOption) *Scrubber {
	cfg := scrubberConfig{
		registry: prometheus.DefaultRegisterer,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	counter := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "aiops_dlp_redactions_total",
		Help: "Total number of Secret and PII redactions performed by boundary and category.",
	}, []string{"boundary", "category"})

	counter = registerOrReuseCounterVec(cfg.registry, counter)

	return &Scrubber{
		redactions:  counter,
		customRules: cfg.customRules,
	}
}

// RedactionsCounter returns the underlying aiops_dlp_redactions_total CounterVec.
func (s *Scrubber) RedactionsCounter() *prometheus.CounterVec {
	if s == nil {
		return nil
	}
	return s.redactions
}

// IsSecretKey reports whether a field/attribute key name denotes a sensitive secret value.
func IsSecretKey(key string) bool {
	norm := strings.ToLower(strings.TrimSpace(key))
	norm = strings.ReplaceAll(norm, "-", "_")
	// Check exact match or final dotted segment (e.g. "http.request.header.authorization", "db.password").
	if _, ok := secretKeySet[norm]; ok {
		return true
	}
	if idx := strings.LastIndex(norm, "."); idx >= 0 && idx+1 < len(norm) {
		if _, ok := secretKeySet[norm[idx+1:]]; ok {
			return true
		}
	}
	return false
}

// Scrub redacts secrets and PII from input using the default boundary.
func (s *Scrubber) Scrub(input string) string {
	return s.ScrubWithBoundary(BoundaryDefault, input)
}

// ScrubWithBoundary redacts secrets and PII from input and records redaction metrics
// tagged with the given enforcement boundary.
func (s *Scrubber) ScrubWithBoundary(boundary, input string) string {
	if input == "" {
		return ""
	}
	boundary = normalizeBoundary(boundary)
	out := input

	// 1. PEM Private Keys
	out = s.replaceAll(out, rePEMPrivateKey, boundary, CategorySecret, TokenRedactedSecret)

	// 2. Connection-string / URL embedded credentials (before email rule so user:pass@host is treated as secret)
	out = replaceSubmatches(out, reURLCreds, func(full string, sub []int) string {
		user := full[sub[4]:sub[5]]
		pass := full[sub[6]:sub[7]]
		if isAlreadyRedacted(user) || isAlreadyRedacted(pass) || user+":"+pass == TokenRedactedSecret {
			return full
		}
		s.inc(boundary, CategorySecret)
		scheme := full[sub[2]:sub[3]]
		return scheme + TokenRedactedSecret + "@"
	})

	// 3. Authorization headers
	out = replaceSubmatches(out, reAuthHeader, func(full string, sub []int) string {
		val := strings.TrimSpace(full[sub[4]:sub[5]])
		if val == "" || isAlreadyRedacted(val) {
			return full
		}
		s.inc(boundary, CategorySecret)
		return full[sub[2]:sub[3]] + TokenRedactedSecret
	})

	// 4. Bearer tokens
	out = replaceSubmatches(out, reBearerToken, func(full string, sub []int) string {
		tok := full[sub[4]:sub[5]]
		if isAlreadyRedacted(tok) {
			return full
		}
		s.inc(boundary, CategorySecret)
		return full[sub[2]:sub[3]] + TokenRedactedSecret
	})

	// 5. Well-known API keys & PATs
	out = s.replaceAll(out, reGeminiAPIKey, boundary, CategorySecret, TokenRedactedSecret)
	out = s.replaceAll(out, reOpenAIKey, boundary, CategorySecret, TokenRedactedSecret)
	out = s.replaceAll(out, reGitHubPAT, boundary, CategorySecret, TokenRedactedSecret)
	out = s.replaceAll(out, reGitLabPAT, boundary, CategorySecret, TokenRedactedSecret)
	out = s.replaceAll(out, reGiteaPAT, boundary, CategorySecret, TokenRedactedSecret)
	out = s.replaceAll(out, reAWSAccessKey, boundary, CategorySecret, TokenRedactedSecret)

	// 6. JSON-encoded secret key/value pairs inside raw strings
	out = replaceSubmatches(out, reJSONSecretKV, func(full string, sub []int) string {
		val := full[sub[4]:sub[5]]
		if isAlreadyRedacted(val) {
			return full
		}
		s.inc(boundary, CategorySecret)
		return full[sub[2]:sub[3]] + TokenRedactedSecret + full[sub[6]:sub[7]]
	})

	// 7. Plain-text / YAML / env key=value or key: value secret fields
	out = replaceSubmatches(out, reTextSecretKV, func(full string, sub []int) string {
		prefix := full[sub[2]:sub[3]]
		key := full[sub[4]:sub[5]]
		sep := full[sub[6]:sub[7]]

		var val, quote string
		switch {
		case sub[8] >= 0:
			val = full[sub[8]:sub[9]]
			quote = `"`
		case sub[10] >= 0:
			val = full[sub[10]:sub[11]]
			quote = `'`
		case sub[12] >= 0:
			val = full[sub[12]:sub[13]]
		default:
			return full
		}
		if val == "" || isAlreadyRedacted(val) {
			return full
		}
		s.inc(boundary, CategorySecret)
		return prefix + key + sep + quote + TokenRedactedSecret + quote
	})

	// 8. Emails
	out = s.replaceAll(out, reEmail, boundary, CategoryEmail, TokenRedactedEmail)

	// 9. US SSNs (9 digits)
	out = s.replaceAll(out, reSSN, boundary, CategorySSN, TokenRedactedSSN)

	// 10. Luhn-validated credit card PANs (13-19 digits)
	out = s.scrubPANs(boundary, out)

	// 11. Custom rules
	for _, rule := range s.customRules {
		out = s.replaceAll(out, rule.Pattern, boundary, rule.Category, rule.Replacement)
	}

	return out
}

// ScrubJSON redacts secrets and PII from JSON payloads using the default boundary.
func (s *Scrubber) ScrubJSON(data []byte) []byte {
	return s.ScrubJSONWithBoundary(BoundaryDefault, data)
}

// ScrubJSONWithBoundary parses JSON payloads and redacts secret-named fields and
// all embedded secrets/PII while preserving JSON structure and numeric precision.
// If data is not valid JSON, it falls back to ScrubWithBoundary.
func (s *Scrubber) ScrubJSONWithBoundary(boundary string, data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	boundary = normalizeBoundary(boundary)

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return data
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return []byte(s.ScrubWithBoundary(boundary, string(data)))
	}
	// Ensure no trailing non-whitespace tokens (e.g. NDJSON or log lines starting with JSON).
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return []byte(s.ScrubWithBoundary(boundary, string(data)))
	}

	scrubbed := s.scrubJSONValue(boundary, parsed, false)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(scrubbed); err != nil {
		return []byte(s.ScrubWithBoundary(boundary, string(data)))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func (s *Scrubber) scrubJSONValue(boundary string, val any, forceSecret bool) any {
	switch v := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, elem := range v {
			keyIsSecret := forceSecret || IsSecretKey(k)
			if strings.EqualFold(k, "secrets") {
				out[k] = s.scrubJSONValue(boundary, elem, true)
				continue
			}
			out[k] = s.scrubJSONValue(boundary, elem, keyIsSecret)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, elem := range v {
			out[i] = s.scrubJSONValue(boundary, elem, forceSecret)
		}
		return out
	case string:
		if forceSecret {
			if v == "" || isAlreadyRedacted(v) {
				return v
			}
			s.inc(boundary, CategorySecret)
			return TokenRedactedSecret
		}
		return s.ScrubWithBoundary(boundary, v)
	default:
		return val
	}
}

// LuhnValid validates a candidate payment card number using the Luhn checksum algorithm.
// Only ASCII digits are considered; length must be between 13 and 19 digits inclusive
// and must not be all zeros.
func LuhnValid(candidate string) bool {
	digits := make([]byte, 0, len(candidate))
	for i := 0; i < len(candidate); i++ {
		c := candidate[i]
		if c >= '0' && c <= '9' {
			digits = append(digits, c-'0')
		}
	}
	n := len(digits)
	if n < 13 || n > 19 {
		return false
	}

	sum := 0
	allZero := true
	double := false
	for i := n - 1; i >= 0; i-- {
		d := int(digits[i])
		if d != 0 {
			allZero = false
		}
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return !allZero && sum%10 == 0
}

func (s *Scrubber) scrubPANs(boundary, input string) string {
	locs := rePANCandidate.FindAllStringIndex(input, -1)
	if len(locs) == 0 {
		return input
	}

	var b strings.Builder
	b.Grow(len(input))
	last := 0

	for _, loc := range locs {
		start, end := loc[0], loc[1]
		// Reject candidates adjacent to alphanumeric characters (e.g. git SHAs, hex hashes, IDs).
		if start > 0 && isAlphaNum(input[start-1]) {
			continue
		}
		if end < len(input) && isAlphaNum(input[end]) {
			continue
		}
		cand := input[start:end]
		if !LuhnValid(cand) {
			continue
		}
		b.WriteString(input[last:start])
		b.WriteString(TokenRedactedPAN)
		s.inc(boundary, CategoryPAN)
		last = end
	}

	if last == 0 {
		return input
	}
	b.WriteString(input[last:])
	return b.String()
}

func (s *Scrubber) replaceAll(input string, re *regexp.Regexp, boundary, category, replacement string) string {
	return re.ReplaceAllStringFunc(input, func(match string) string {
		if isAlreadyRedacted(match) {
			return match
		}
		s.inc(boundary, category)
		return replacement
	})
}

func replaceSubmatches(input string, re *regexp.Regexp, fn func(full string, sub []int) string) string {
	matches := re.FindAllStringSubmatchIndex(input, -1)
	if len(matches) == 0 {
		return input
	}
	var b strings.Builder
	b.Grow(len(input))
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		b.WriteString(input[last:start])
		shifted := make([]int, len(m))
		for i, idx := range m {
			if idx >= 0 {
				shifted[i] = idx - start
			} else {
				shifted[i] = -1
			}
		}
		b.WriteString(fn(input[start:end], shifted))
		last = end
	}
	b.WriteString(input[last:])
	return b.String()
}

func (s *Scrubber) inc(boundary, category string) {
	if s != nil && s.redactions != nil {
		s.redactions.WithLabelValues(boundary, category).Inc()
	}
}

func normalizeBoundary(boundary string) string {
	boundary = strings.TrimSpace(boundary)
	if boundary == "" {
		return BoundaryDefault
	}
	return boundary
}

func isAlreadyRedacted(val string) bool {
	v := strings.TrimSpace(val)
	return strings.HasPrefix(v, "[REDACTED:") && strings.HasSuffix(v, "]")
}

func isAlphaNum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func registerOrReuseCounterVec(reg prometheus.Registerer, cv *prometheus.CounterVec) *prometheus.CounterVec {
	if reg == nil {
		return cv
	}
	if err := reg.Register(cv); err != nil {
		var are prometheus.AlreadyRegisteredError
		if errors.As(err, &are) {
			if existing, ok := are.ExistingCollector.(*prometheus.CounterVec); ok {
				return existing
			}
		}
	}
	return cv
}
