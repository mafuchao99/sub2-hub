package probe

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	reBearerSecret = regexp.MustCompile(`(?i)\bbearer\s+[a-z0-9._\-+/=]{6,}`)
	// Require delimiter boundary before sk- so valid SVG IDs like "mask-background" or "task-panel" never false-positive (R2-M03).
	reSkSecret    = regexp.MustCompile(`(?i)(^|[^a-z0-9_-])(sk-[a-z0-9._\-]{8,})`)
	reKVSecret    = regexp.MustCompile(`(?i)\b((?:api[_-]?key|token|password|secret|dsn)\s*[=:]\s*)([^\s,;'"&]+)`)
	reURLUserInfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://)([^/\s@:]+):([^/\s@]+)@`)
)

// EvaluateMetaScore centralizes response model fingerprint and reasoning_tokens verification
// so Candy and Panda suites share identical meta-scoring and red-flag semantics (P2-03).
func EvaluateMetaScore(expectedModel, responseModel, reasoningEffort string, reasoningTokens, minReasoningTokens int) (float64, []string) {
	metaScore := 100.0
	redFlags := make([]string, 0, 2)

	if strings.TrimSpace(responseModel) == "" {
		metaScore -= 20
		redFlags = append(redFlags, "model_missing")
	} else if !IsModelFamilyMatch(expectedModel, responseModel) {
		metaScore -= 60
		redFlags = append(redFlags, "model_mismatch")
	}

	requireReasoning := reasoningEffort != "" && reasoningEffort != "none"
	if requireReasoning {
		if reasoningTokens == 0 {
			metaScore -= 50
			redFlags = append(redFlags, "reasoning_tokens_zero")
		} else if minReasoningTokens > 0 && reasoningTokens < minReasoningTokens {
			metaScore -= 25
			redFlags = append(redFlags, "reasoning_tokens_low")
		}
	}
	if metaScore < 0 {
		metaScore = 0
	}
	return metaScore, redFlags
}

// ValidateOutboundURL enforces shared protocol and internal billing-gateway protection
// across both upstream probes and the independent Vision Judge (P1-18).
func ValidateOutboundURL(rawURL string, allowInsecureHTTP, allowInternalGateway bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("invalid outbound base_url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && allowInsecureHTTP) {
		return fmt.Errorf("outbound scheme %q rejected (HTTPS required)", scheme)
	}
	host := strings.ToLower(u.Hostname())
	if !allowInternalGateway {
		if _, blocked := blockedGatewayHosts[host]; blocked {
			return fmt.Errorf("refusing to probe internal billing gateway host %q", host)
		}
	}
	return nil
}

func stripWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// findIgnoringSpace searches s for compactNeedle (which must contain no unicode.IsSpace runes)
// ignoring any unicode.IsSpace characters inside s, with ZERO heap allocations (R4-B01, R4-M01).
// Returns the exact byte span [start, end) in s of the first match, or (0, 0, false).
func findIgnoringSpace(s, compactNeedle string) (int, int, bool) {
	if compactNeedle == "" || s == "" {
		return 0, 0, false
	}
	firstRune, firstSize := utf8.DecodeRuneInString(compactNeedle)
	restNeedle := compactNeedle[firstSize:]

	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == firstRune {
			if restNeedle == "" {
				return i, i + sz, true
			}
			si := i + sz
			ni := 0
			matched := true
			for ni < len(restNeedle) {
				if si >= len(s) {
					matched = false
					break
				}
				sr, ssz := utf8.DecodeRuneInString(s[si:])
				if unicode.IsSpace(sr) {
					si += ssz
					continue
				}
				nr, nsz := utf8.DecodeRuneInString(restNeedle[ni:])
				if sr != nr {
					matched = false
					break
				}
				si += ssz
				ni += nsz
			}
			if matched {
				return i, si, true
			}
		}
		i += sz
	}
	return 0, 0, false
}

// scrubWhitespaceSplit replaces every span in s whose non-whitespace runes match compactSecret
// (using unicode.IsSpace semantics) with "[REDACTED]" (R3-B01, R4-B01, R4-M01).
// Zero heap allocations when compactSecret does not occur in s!
func scrubWhitespaceSplit(s, compactSecret string) string {
	if compactSecret == "" || s == "" {
		return s
	}
	start, end, ok := findIgnoringSpace(s, compactSecret)
	if !ok {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	cursor := 0
	for {
		out.WriteString(s[cursor : cursor+start])
		out.WriteString("[REDACTED]")
		cursor += end
		if cursor >= len(s) {
			break
		}
		start, end, ok = findIgnoringSpace(s[cursor:], compactSecret)
		if !ok {
			out.WriteString(s[cursor:])
			break
		}
	}
	return out.String()
}

func secretVariants(secret string) []string {
	sec := strings.TrimSpace(secret)
	if sec == "" {
		return nil
	}
	variants := []string{sec}
	addUnique := func(v string) {
		if v == "" {
			return
		}
		for _, existing := range variants {
			if existing == v {
				return
			}
		}
		variants = append(variants, v)
	}
	if q := url.QueryEscape(sec); q != sec {
		addUnique(q)
	}
	if p := url.PathEscape(sec); p != sec {
		addUnique(p)
	}
	if strings.Contains(sec, "://") {
		if u, err := url.Parse(sec); err == nil && u.User != nil {
			if pwd, ok := u.User.Password(); ok && strings.TrimSpace(pwd) != "" {
				addUnique(pwd)
				if q := url.QueryEscape(pwd); q != pwd {
					addUnique(q)
				}
				if p := url.PathEscape(pwd); p != pwd {
					addUnique(p)
				}
			}
		}
	}
	return variants
}

// containsKnownSecretValue is the unified detector used by BOTH ContainsKnownSecret and ScrubSecrets (R3-B01, R4-B01).
// Covers ALL non-empty known secrets regardless of length, across exact, URL-encoded, and unicode.IsSpace-split forms,
// with zero heap allocations on non-matching inputs (R4-M01).
func containsKnownSecretValue(raw string, knownSecrets ...string) bool {
	if raw == "" {
		return false
	}
	for _, secret := range knownSecrets {
		for _, v := range secretVariants(secret) {
			if strings.Contains(raw, v) {
				return true
			}
			compactV := stripWhitespace(v)
			if compactV != "" {
				if _, _, found := findIgnoringSpace(raw, compactV); found {
					return true
				}
			}
		}
	}
	return false
}

// ContainsKnownSecret checks whether raw text contains any live credential value (exact,
// URL-encoded, or split across Unicode whitespace, of ANY non-empty length) or unmistakable credential pattern
// (R1-B02, R2-B01, R2-M03, R3-B01, R4-B01).
// Heuristic matching requires token boundaries so legitimate SVG identifiers like "mask-background" never false-positive.
func ContainsKnownSecret(raw string, knownSecrets ...string) bool {
	if raw == "" {
		return false
	}
	if containsKnownSecretValue(raw, knownSecrets...) {
		return true
	}
	return reURLUserInfo.MatchString(raw) || reBearerSecret.MatchString(raw) || reSkSecret.MatchString(raw)
}

// ScrubSecrets removes exact, URL-encoded, AND Unicode-whitespace-split known secret values of ANY non-empty length
// as well as common token/credential patterns from error logs and stored diagnostic payloads
// (P0-02, R1-B02, R2-M03, R3-B01, R4-B01, R4-M01).
// For very short known secrets (< 4 runes) where safe partial substitution is ambiguous, any match degrades the
// diagnostic field cleanly to "[REDACTED]" (fail-closed).
func ScrubSecrets(raw string, knownSecrets ...string) string {
	if raw == "" {
		return ""
	}
	s := raw
	for _, secret := range knownSecrets {
		for _, v := range secretVariants(secret) {
			compactV := stripWhitespace(v)
			if compactV == "" {
				continue
			}
			if utf8.RuneCountInString(compactV) < 4 {
				if strings.Contains(s, v) {
					return "[REDACTED]"
				}
				if _, _, found := findIgnoringSpace(s, compactV); found {
					return "[REDACTED]"
				}
				continue
			}
			if strings.Contains(s, v) {
				s = strings.ReplaceAll(s, v, "[REDACTED]")
			}
			s = scrubWhitespaceSplit(s, compactV)
		}
	}
	s = reURLUserInfo.ReplaceAllString(s, "${1}${2}:[REDACTED]@")
	s = reBearerSecret.ReplaceAllString(s, "[REDACTED]")
	s = reSkSecret.ReplaceAllString(s, "${1}[REDACTED]")
	s = reKVSecret.ReplaceAllString(s, "${1}[REDACTED]")
	// Fail-closed invariant: if any known secret variant is still recoverable after Unicode whitespace normalization,
	// replace the entire field with a fixed placeholder so plaintext credentials can NEVER be persisted (R3-B01, R4-B01).
	if containsKnownSecretValue(s, knownSecrets...) {
		return "[REDACTED]"
	}
	return s
}
