// Package files is what the workspace knows about a member's files (ADR-0001 D23; platform ADR-0002 F1-F4): which
// types it keeps and how it checks them, and the tickets it signs so that a run can read a file the member attached or
// deliver one to them. A ticket is the only credential the sandbox presents; it names the member, the run and the file
// (read) or the run and its limits (write), and expires.
package files

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"

	"idp-workspace/internal/apptoken"
)

// Audience of the tickets.
const Audience = "idp-workspace-files"

// Ticket kinds.
const (
	KindRead  = "read"
	KindWrite = "write"
	// KindView lets idp-host fetch a small image to show it to a model that can see (D40). It is not a read ticket: it
	// never reaches the sandbox, and /content refuses it as /view refuses a read ticket.
	KindView = "view"
)

// Ticketer signs and opens tickets with the workspace's key (the app tokens' key, D15).
type Ticketer struct {
	Signer *apptoken.Signer
	TTL    time.Duration
	// ViewTTL is how long a view ticket lives (D40); 0 = as long as TTL.
	ViewTTL time.Duration
	Now     func() time.Time
}

// Ticket is an opened ticket. Caller is the token subject the platform forwards for the member (the ticket's sub, which
// idp-sandbox compares with the caller of the tool call); Owner is the member as the workspace names them (the files' owner).
type Ticket struct {
	ID        string    // jti: what a use of the ticket is recorded under (D27)
	Expires   time.Time // after which the ticket is refused anyway
	Tenant    string
	Caller    string
	Owner     string
	Kind      string
	File      string // read: the file
	Run       string
	Workspace string // write: where a delivered file belongs
	MaxFiles  int    // write
	MaxBytes  int64  // write: per file
	// Sensitivity (write): the level a delivered file gets, the highest among the files the run was given (D28); "" = internal.
	Sensitivity string
}

// Sensitivity levels, lowest first (the CMI's). An unknown or absent level counts as internal.
var levels = map[string]int{"public": 0, "internal": 1, "confidential": 2, "restricted": 3}

// ValidSensitivity reports whether s names a level.
func ValidSensitivity(s string) bool { _, ok := levels[s]; return ok }

// HigherSensitivity returns the higher of two levels. An absent level is internal, so folding files' levels from ""
// never ends below internal: what a run delivers also holds what the member typed.
func HigherSensitivity(a, b string) string {
	rank := func(s string) int {
		if r, ok := levels[s]; ok {
			return r
		}
		return levels["internal"]
	}
	if rank(b) > rank(a) {
		return b
	}
	if !ValidSensitivity(a) {
		return "internal"
	}
	return a
}

// Above reports whether level a is higher than level b; an absent or unknown level counts as internal.
func Above(a, b string) bool {
	rank := func(s string) int {
		if r, ok := levels[s]; ok {
			return r
		}
		return levels["internal"]
	}
	return rank(a) > rank(b)
}

func (t *Ticketer) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Ticketer) ttl() time.Duration {
	if t.TTL == 0 {
		return time.Hour
	}
	return t.TTL
}

func (t *Ticketer) viewTTL() time.Duration {
	if t.ViewTTL == 0 {
		return t.ttl()
	}
	return t.ViewTTL
}

// Longest is the longest lifetime of any ticket this ticketer signs.
func (t *Ticketer) Longest() time.Duration {
	if v := t.viewTTL(); v > t.ttl() {
		return v
	}
	return t.ttl()
}

// Keep is how long the end of a run has to be remembered: the longest ticket lifetime plus a minute, so that no ticket
// of an ended run is still good when the row that refuses it goes (D27, D40).
func Keep(t *Ticketer) time.Duration { return t.Longest() + time.Minute }

func (t *Ticketer) sign(c jwt.MapClaims) (string, error) {
	return t.signFor(c, t.ttl())
}

func (t *Ticketer) signFor(c jwt.MapClaims, ttl time.Duration) (string, error) {
	now := t.now()
	jti := make([]byte, 12)
	_, _ = rand.Read(jti)
	c["iss"], c["aud"], c["iat"], c["nbf"], c["exp"], c["jti"] = t.Signer.Issuer, Audience, now.Unix(), now.Unix(), now.Add(ttl).Unix(), base64.RawURLEncoding.EncodeToString(jti)
	return t.Signer.Sign(c)
}

// Read signs a ticket that lets run (acting for caller) read one of owner's files.
func (t *Ticketer) Read(tenant, caller, owner, file, run string) (string, error) {
	return t.sign(jwt.MapClaims{"tenant_id": tenant, "sub": caller, "owner": owner, "kind": KindRead, "file": file, "run": run})
}

// View signs a ticket that lets idp-host fetch one of owner's files to show it, as an image, to a model (D40). It says what a
// read ticket says, and the level the file had when the ticket was signed ("" = internal, left out like a write ticket's).
func (t *Ticketer) View(tenant, caller, owner, file, run, sensitivity string) (string, error) {
	c := jwt.MapClaims{"tenant_id": tenant, "sub": caller, "owner": owner, "kind": KindView, "file": file, "run": run}
	if sensitivity != "" && sensitivity != "internal" {
		if !ValidSensitivity(sensitivity) {
			return "", errors.New("unknown sensitivity " + sensitivity)
		}
		c["sensitivity"] = sensitivity
	}
	return t.signFor(c, t.viewTTL())
}

// Write signs a ticket that lets run (acting for caller) deliver up to maxFiles files of up to maxBytes each to owner in
// workspace. What it delivers is classified at least as sensitivity ("" = internal): the level of what the run read.
func (t *Ticketer) Write(tenant, caller, owner, workspace, run string, maxFiles int, maxBytes int64, sensitivity string) (string, error) {
	c := jwt.MapClaims{"tenant_id": tenant, "sub": caller, "owner": owner, "kind": KindWrite, "run": run, "workspace": workspace, "max_files": maxFiles, "max_bytes": maxBytes}
	if sensitivity != "" && sensitivity != "internal" {
		if !ValidSensitivity(sensitivity) {
			return "", errors.New("unknown sensitivity " + sensitivity)
		}
		c["sensitivity"] = sensitivity
	}
	return t.sign(c)
}

// ErrTicket: the ticket is not one this workspace signed, is expired, or is incomplete.
var ErrTicket = errors.New("invalid or expired file ticket")

// Open verifies a ticket and returns what it allows.
func (t *Ticketer) Open(token string) (Ticket, error) {
	c, err := t.Signer.Verify(token, Audience)
	if err != nil {
		return Ticket{}, ErrTicket
	}
	s := func(k string) string { v, _ := c[k].(string); return v }
	n := func(k string) int64 { v, _ := c[k].(float64); return int64(v) }
	out := Ticket{ID: s("jti"), Expires: time.Unix(n("exp"), 0), Tenant: s("tenant_id"), Caller: s("sub"), Owner: s("owner"), Kind: s("kind"), File: s("file"), Run: s("run"), Workspace: s("workspace"), MaxFiles: int(n("max_files")), MaxBytes: n("max_bytes"), Sensitivity: s("sensitivity")}
	switch {
	case out.Tenant == "" || out.Caller == "" || out.Owner == "" || out.Run == "" || out.ID == "":
		return Ticket{}, ErrTicket
	case out.Sensitivity != "" && !ValidSensitivity(out.Sensitivity):
		return Ticket{}, ErrTicket
	case out.Kind == KindRead && out.File != "":
	case out.Kind == KindView && out.File != "":
	case out.Kind == KindWrite && out.Workspace != "" && out.MaxFiles > 0 && out.MaxBytes > 0:
	default:
		return Ticket{}, ErrTicket
	}
	return out, nil
}

// Types the platform keeps, by extension, with what their content must begin with (the same list as idp-sandbox's).
var types = map[string]struct {
	mediaType string
	magic     []string // one of these prefixes; empty = text
	ooxml     bool
}{
	".docx": {"application/vnd.openxmlformats-officedocument.wordprocessingml.document", []string{"PK\x03\x04"}, true},
	".xlsx": {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", []string{"PK\x03\x04"}, true},
	".pptx": {"application/vnd.openxmlformats-officedocument.presentationml.presentation", []string{"PK\x03\x04"}, true},
	".pdf":  {"application/pdf", []string{"%PDF-"}, false},
	".png":  {"image/png", []string{"\x89PNG\r\n\x1a\n"}, false},
	".jpg":  {"image/jpeg", []string{"\xff\xd8\xff"}, false},
	".jpeg": {"image/jpeg", []string{"\xff\xd8\xff"}, false},
	".csv":  {"text/csv", nil, false},
	".txt":  {"text/plain", nil, false},
	".md":   {"text/markdown", nil, false},
}

// Accepted lists the extensions, for messages and the shell's file picker.
const Accepted = ".docx .xlsx .pptx .pdf .png .jpg .jpeg .csv .txt .md"

const macroExtensions = ".docm .xlsm .pptm .dotm .xltm .potm .ppsm .xlsb .xlam .ppam"

// MediaType returns the media type of a name the platform accepts ("" when it does not).
func MediaType(name string) string { return types[strings.ToLower(path.Ext(name))].mediaType }

// Check refuses what the platform does not keep: a type outside the list, a macro-enabled format, content that is not
// what its name says, a zip bomb, a part whose name climbs out, or a macro project inside a .docx/.xlsx/.pptx.
func Check(name string, data []byte) error {
	ext := strings.ToLower(path.Ext(name))
	if ext != "" && strings.Contains(" "+macroExtensions+" ", " "+ext+" ") {
		return fmt.Errorf("%s files can carry macros and are not accepted", ext)
	}
	t, ok := types[ext]
	if !ok {
		return fmt.Errorf("only these file types are accepted: %s", Accepted)
	}
	if t.magic == nil {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return fmt.Errorf("%s is not a text file", name)
		}
		return nil
	}
	okMagic := false
	for _, m := range t.magic {
		okMagic = okMagic || bytes.HasPrefix(data, []byte(m))
	}
	if !okMagic {
		return fmt.Errorf("%s is not a %s file", name, ext)
	}
	if !t.ooxml {
		return nil
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("%s is not a valid %s package", name, ext)
	}
	if len(zr.File) > 10000 {
		return fmt.Errorf("%s has too many parts", name)
	}
	var unpacked uint64
	for _, f := range zr.File {
		n := strings.ToLower(f.Name)
		if len(n) > 512 || strings.HasPrefix(n, "/") || strings.Contains(n, "\\") || strings.Contains("/"+n+"/", "/../") {
			return fmt.Errorf("%s has a part with an unsafe name", name)
		}
		if strings.Contains(n, "vbaproject.bin") || strings.HasSuffix(n, ".bin") && strings.Contains(n, "vba") {
			return fmt.Errorf("%s carries a macro project and is not accepted", name)
		}
		unpacked += f.UncompressedSize64
		if f.CompressedSize64 > 0 && f.UncompressedSize64/f.CompressedSize64 > 200 && f.UncompressedSize64 > 1<<20 {
			return fmt.Errorf("%s has a part that unpacks to far more than its size", name)
		}
	}
	if unpacked > 256<<20 {
		return fmt.Errorf("%s unpacks to more than 256 MiB", name)
	}
	return nil
}

// displayControl is a character that changes how a name is displayed, or is not displayed at all: every format character (Unicode category
// Cf) and the other default-ignorable ones (variation selectors, the combining grapheme joiner, the Hangul fillers, the Khmer inherent vowels: D253 of
// idp-host), which covers the bidirectional controls (a name such as invoice<RLO>fdp.exe displays as invoiceexe.pdf), the zero-width and mark
// characters, the word joiner, the invisible operators, the interlinear marks, the soft hyphen, the Mongolian vowel separator, the language
// tags and the byte order mark.
func displayControl(r rune) bool {
	return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r)
}

// SafeName keeps a file's name to one path element of printable characters (at most 200 bytes); "" when nothing is left.
func SafeName(name string) string {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0) && r != 0x2028 && r != 0x2029 && !displayControl(r) && !strings.ContainsRune(`/:*?"<>|`, r) {
			b.WriteRune(r)
		}
	}
	out := strings.TrimLeft(strings.TrimSpace(b.String()), ".")
	if len(out) > 200 {
		ext := path.Ext(out)
		if len(ext) > 20 {
			ext = ""
		}
		cut := 200 - len(ext)
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + ext
	}
	if out == "." || out == ".." {
		return ""
	}
	return out
}

// WithExtension forces a file's extension (an export's, say): the name is made safe, its old extension is taken off, and ext is put on, so
// the extension the file is checked and served by is the one the name ends in. ext is lower-cased and may be given with or without the dot;
// "" when no name is left.
func WithExtension(name, ext string) string {
	base := SafeName(name)
	ext = path.Ext(SafeName("x." + strings.TrimPrefix(strings.TrimSpace(ext), ".")))
	if base == "" || ext == "" {
		return ""
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	if stem == "" {
		return ""
	}
	ext = strings.ToLower(ext)
	if len(stem)+len(ext) > 200 {
		cut := 200 - len(ext)
		for cut > 0 && !utf8.RuneStart(stem[cut]) {
			cut--
		}
		stem = stem[:cut]
	}
	return stem + ext
}
