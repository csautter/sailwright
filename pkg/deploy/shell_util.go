package deploy

import "strings"

func defaultIfEmpty(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func bashSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// powershellSingleQuoteChars are the characters PowerShell accepts as a
// single-quote string delimiter: the ASCII apostrophe and the typographic
// single quotes U+2018, U+2019, U+201A and U+201B.
const powershellSingleQuoteChars = "'\u2018\u2019\u201A\u201B"

// powershellSingleQuote renders value as one PowerShell single-quoted literal.
// Every single-quote character is doubled, which PowerShell reads back as that
// one character, so the value is preserved.
func powershellSingleQuote(value string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range value {
		if strings.ContainsRune(powershellSingleQuoteChars, r) {
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}
