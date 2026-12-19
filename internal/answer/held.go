package answer

import "strings"

// RawDecoderHeldReason is the one sentence a held-answer note gives when the raw JSON decoder rejected
// the candidate: it never repeats the candidate text or a parser-quoted character.
const RawDecoderHeldReason = "it was not one valid JSON answer object (malformed JSON, an unknown or misplaced field, or text around the object)"

// SafeToken reduces an interpolated id or field token to a bounded, note-safe form: only
// letters, digits, underscore, dot, colon and hyphen survive; anything else becomes '?'.
func SafeToken(token string) string {
	var b strings.Builder
	count := 0
	for _, r := range token {
		if count >= 128 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
		count++
	}
	return b.String()
}

// CanonicalHeldReason formats a held-answer reason for every reader (receipt, Inbox card, held note, retry note,
// lead recovery note). class is the stored parse-error class ("json_decode" or "semantic"); an empty class is a
// legacy receipt and is classified from the detail's decoder signatures. The internal invalid_answer prefix is
// stripped, control characters and spacing are normalised, and the result is bounded.
func CanonicalHeldReason(raw, class string) string {
	detail := strings.TrimSpace(raw)
	detail = strings.TrimSpace(strings.TrimPrefix(detail, "invalid_answer:"))
	if class == "json_decode" || class == "" && looksLikeRawDecoderDetail(detail) {
		return RawDecoderHeldReason
	}
	if detail == "" {
		return RawDecoderHeldReason
	}
	detail = strings.Join(strings.Fields(detail), " ")
	runes := []rune(detail)
	if len(runes) > 480 {
		return string(runes[:480]) + "…"
	}
	return detail
}

// LegacyErrorClass classifies a stored held reason from a receipt that predates error_class:
// the raw decoder's signatures mean json_decode, everything else semantic.
func LegacyErrorClass(detail string) string {
	if looksLikeRawDecoderDetail(strings.TrimSpace(strings.TrimPrefix(detail, "invalid_answer:"))) {
		return "json_decode"
	}
	return "semantic"
}

// looksLikeRawDecoderDetail recognises the Go JSON decoder's own error signatures in legacy receipts that
// stored no error class.
func looksLikeRawDecoderDetail(detail string) bool {
	for _, marker := range []string{"json: ", "invalid character ", "unexpected end of JSON input", "cannot unmarshal "} {
		if strings.Contains(detail, marker) {
			return true
		}
	}
	return false
}
