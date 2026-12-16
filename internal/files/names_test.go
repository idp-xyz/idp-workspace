package files

import (
	"path"
	"strings"
	"testing"
	"unicode"
)

// The characters that make a name display as something else (bidi controls, zero-width and other format characters) are not kept, and a forced
// extension replaces the old one.
func TestSafeNameDropsBidiAndFormatCharacters(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"invoice‮fdp.exe", "invoicefdp.exe"},
		{"re​port\xef\xbb\xbf.docx", "report.docx"},
		{"a‌‍‎‏b.txt", "ab.txt"},
		{"x‪‫‬‭‮y.csv", "xy.csv"},
		{"p⁦q⁧r⁨s⁩t.md", "pqrst.md"},
		{"w⁠o؜rd.txt", "word.txt"},
		{"\xef\xbb\xbfplain.txt", "plain.txt"},
		// every format character (category Cf), not a list: the invisible operators, the interlinear marks, the soft hyphen, the Mongolian vowel
		// separator, the language tags
		{"a\u2061\u2062\u2063\u2064b.txt", "ab.txt"},
		{"c\u206a\u206b\u206c\u206d\u206e\u206fd.txt", "cd.txt"},
		{"e\ufff9\ufffa\ufffbf.txt", "ef.txt"},
		{"g\u00adh.txt", "gh.txt"},
		{"i\u180ej.txt", "ij.txt"},
		{"k\U000e0001\U000e0041\U000e007fl.txt", "kl.txt"},
	} {
		got := SafeName(c.in)
		if got != c.want {
			t.Errorf("SafeName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// the point of it: the name cannot display as a different extension than the one the file is checked by
	if got := SafeName("invoice‮fdp.exe"); path.Ext(got) != ".exe" || strings.ContainsRune(got, '‮') {
		t.Errorf("%q", got)
	}
	if SafeName("‮​") != "" {
		t.Errorf("a name of nothing but format characters is no name")
	}
}

func TestWithExtensionReplacesTheOldOne(t *testing.T) {
	for _, c := range []struct{ name, ext, want string }{
		{"report.docx", ".pdf", "report.pdf"},
		{"report.docx", "PDF", "report.pdf"},
		{"archive.tar.gz", ".zip", "archive.tar.zip"},
		{"noext", ".csv", "noext.csv"},
		{"invoice‮fdp.exe", ".pdf", "invoicefdp.pdf"},
		{"r​eport.exe", ".txt", "report.txt"},
		{"../../etc/passwd.sh", ".md", "passwd.md"},
		{"re\u00adport\u2062.exe", ".pdf", "report.pdf"},
		{"x.docx", ".p\u2061df", "x.pdf"},
	} {
		if got := WithExtension(c.name, c.ext); got != c.want {
			t.Errorf("WithExtension(%q, %q) = %q, want %q", c.name, c.ext, got, c.want)
		}
	}
	if WithExtension("​", ".pdf") != "" {
		t.Errorf("no name, no file")
	}
	if got := WithExtension(strings.Repeat("a", 300)+".exe", ".pdf"); len(got) > 200 || !strings.HasSuffix(got, ".pdf") {
		t.Errorf("%d %q", len(got), got[len(got)-10:])
	}
}

// D253 (idp-host): the characters that are not shown are the Unicode properties (Cf, Other_Default_Ignorable_Code_Point, Variation_Selector), not Cf alone,
// as in idp-host's check and idp-sandbox's cleaning: a name is delivered as the sandbox checked it.
func TestSafeNameDropsEveryCharacterThatIsNotShown(t *testing.T) {
	n := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !(unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r)) {
			continue
		}
		n++
		if got := SafeName("a" + string(r) + "b"); got != "ab" {
			t.Fatalf("U+%04X is kept: %q", r, got)
		}
	}
	if n < 400 {
		t.Errorf("only %d characters were looked at", n)
	}
}
