package main

import (
	"regexp"
	"strings"
	"unicode"

	waTypes "go.mau.fi/whatsmeow/types"
)

var (
	reNonDigits   = regexp.MustCompile(`[^0-9]`)
	reValidID     = regexp.MustCompile(`^08[0-9]{8,12}$`)
	reAllZerosID  = regexp.MustCompile(`^080+$`)
	reValidIntl   = regexp.MustCompile(`^[1-9][0-9]{7,14}$`)
	reSafeFileChr = regexp.MustCompile(`[^a-zA-Z0-9._-]`)
)

// NormalizePhoneWA matches public.normalize_valid_pos_whatsapp in Supabase:
// Indonesian numbers become 08xxxxxxxxxx, international numbers become +<digits>.
func NormalizePhoneWA(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "(NONE)") {
		return ""
	}

	hasIntlPrefix := strings.HasPrefix(trimmed, "+") || strings.HasPrefix(trimmed, "00")
	digits := reNonDigits.ReplaceAllString(trimmed, "")
	if digits == "" {
		return ""
	}

	if strings.HasPrefix(trimmed, "00") && strings.HasPrefix(digits, "00") {
		digits = digits[2:]
	}

	var candidateID string
	switch {
	case strings.HasPrefix(digits, "628"):
		candidateID = "0" + digits[2:]
	case !hasIntlPrefix && strings.HasPrefix(digits, "08"):
		candidateID = digits
	case !hasIntlPrefix && strings.HasPrefix(digits, "8"):
		candidateID = "0" + digits
	}

	if candidateID != "" {
		if reValidID.MatchString(candidateID) && !reAllZerosID.MatchString(candidateID) {
			return candidateID
		}
		return ""
	}

	if hasIntlPrefix && reValidIntl.MatchString(digits) && !allSameDigit(digits) {
		return "+" + digits
	}

	// Also allow plain 62... or international digits from WhatsApp JIDs (no '+' prefix)
	if reValidIntl.MatchString(digits) && !allSameDigit(digits) {
		return "+" + digits
	}

	return ""
}

func allSameDigit(s string) bool {
	if len(s) == 0 {
		return false
	}
	first := s[0]
	for i := 1; i < len(s); i++ {
		if s[i] != first {
			return false
		}
	}
	return true
}

// PhoneFromJID extracts normalized phone if the JID is a phone-based WhatsApp user JID.
func PhoneFromJID(jid waTypes.JID) string {
	if jid.IsEmpty() {
		return ""
	}
	if jid.Server != waTypes.DefaultUserServer {
		return ""
	}
	return NormalizePhoneWA("+" + jid.User)
}

// ParseTargetJID converts either a raw JID string (e.g. 62812...@s.whatsapp.net or ...@lid)
// or a phone number into a valid whatsmeow JID.
func ParseTargetJID(raw string) (waTypes.JID, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "@") {
		jid, err := waTypes.ParseJID(trimmed)
		if err != nil {
			return waTypes.EmptyJID, err
		}
		return jid.ToNonAD(), nil
	}

	digits := reNonDigits.ReplaceAllString(trimmed, "")
	if strings.HasPrefix(digits, "08") {
		digits = "62" + digits[1:]
	} else if strings.HasPrefix(digits, "8") {
		digits = "62" + digits
	}
	return waTypes.NewJID(digits, waTypes.DefaultUserServer), nil
}

func SanitizeFilename(name string) string {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return "lampiran"
	}
	clean = reSafeFileChr.ReplaceAllString(clean, "_")
	clean = strings.Trim(clean, "._-")
	if clean == "" {
		return "lampiran"
	}
	if len(clean) > 120 {
		clean = clean[len(clean)-120:]
	}
	return clean
}

func ValidateOutletCode(code string) string {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" || len(trimmed) > 16 {
		return ""
	}
	for _, r := range trimmed {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' {
			return ""
		}
	}
	return trimmed
}

func TruncatePreview(s string, maxLen int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(clean)
	if len(runes) <= maxLen {
		return clean
	}
	return string(runes[:maxLen-1]) + "…"
}
