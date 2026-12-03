package files

import (
	"path"
	"strings"
	"testing"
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
