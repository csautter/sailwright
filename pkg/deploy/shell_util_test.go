package deploy

import "testing"

func TestPowershellSingleQuote(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value string
		want  string
	}{
		{"plain", `C:\app`, `'C:\app'`},
		{"empty", ``, `''`},
		{"space", `C:\John Doe\app`, `'C:\John Doe\app'`},
		{"ascii apostrophe", `C:\O'Brien\app`, `'C:\O''Brien\app'`},
		{"left single quotation mark", "C:\\O\u2018Brien", "'C:\\O\u2018\u2018Brien'"},
		{"right single quotation mark", "D:\\O\u2019Brien\\app", "'D:\\O\u2019\u2019Brien\\app'"},
		{"single low-9 quotation mark", "a\u201Ab", "'a\u201A\u201Ab'"},
		{"single high-reversed-9 quotation mark", "a\u201Bb", "'a\u201B\u201Bb'"},
		{"double quotes stay literal", `a"b` + "\u201C", `'a"b` + "\u201C'"},
		{"mixed", "'\u2019'", "'''\u2019\u2019'''"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := powershellSingleQuote(tt.value); got != tt.want {
				t.Fatalf("powershellSingleQuote(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}
