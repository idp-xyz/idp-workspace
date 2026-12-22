package workspace

import (
	"regexp"
	"strconv"
	"strings"
)

// What another system says of a refusal, as a caller of the workspace is given it (ADR-0001 D93, D94). Its words are written for that caller and name
// the caller's objects, so the rule here is narrower than NoAddress: it takes out only what cannot be anything else, and leaves
// office-assistant:10 and order:1001. The shell has no copy: it has none of these messages that did not come through here, and applies NoAddress to
// what it shows. The cases are under "strict" in testdata/addresses.json.
const (
	hiddenAddress = "（地址已隐去）"
	hiddenToken   = "（凭据已隐去）"
	knowledgeURI  = "kb://" // a document's name in idp-cmi, not an address
)

var (
	// scheme:// and everything up to white space, a closing bracket, a quote or Chinese punctuation
	strictURL = regexp.MustCompile("[A-Za-z][A-Za-z0-9+.-]{0,30}://[^\\s)\"'`<>，。；：！？、（）「」『』《》【】“”‘’]+")
	// two or more parts of a JWT: the first is a JSON object in base64url, which begins with eyJ
	strictJWT = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}(?:\.[A-Za-z0-9_-]{5,}){1,4}\.?`)
	// Bearer and something as long as a token; "bearer token required" is a sentence
	strictBearer = regexp.MustCompile(`(?i)\b(bearer )[A-Za-z0-9._~+/-]{20,}=*`)
	strictLocal  = regexp.MustCompile(`(?i)\blocalhost:[0-9]{1,5}\b`)
	hostWithDot  = regexp.MustCompile(`[A-Za-z0-9-]\.[A-Za-z0-9-]`)
	relayedCode  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// Relayed is the message of another system's refusal on one line, without addresses and tokens, at most max characters. The order matters: the
// characters nobody sees are removed first, because an address can be hidden behind them, and the cut is last, because half an address is still one.
func Relayed(s string, max int) string { return Shorten(strict(oneLine(s)), max) }

func strict(s string) string {
	s = strictURLs(s)
	s = strictJWT.ReplaceAllLiteralString(s, hiddenToken)
	s = strictBearer.ReplaceAllString(s, "${1}"+hiddenToken)
	s = addressIPv6.ReplaceAllLiteralString(s, hiddenAddress)
	s = addressIPv4.ReplaceAllLiteralString(s, hiddenAddress)
	s = strictLocal.ReplaceAllLiteralString(s, hiddenAddress)
	return addressHost.ReplaceAllStringFunc(s, func(m string) string {
		if host := m[:strings.LastIndexByte(m, ':')]; hostName(host) && hostWithDot.MatchString(host) {
			return hiddenAddress
		}
		return m
	})
}

func strictURLs(s string) string {
	return strictURL.ReplaceAllStringFunc(s, func(m string) string {
		if rest, ok := strings.CutPrefix(m, knowledgeURI); ok { // what is behind it may still hold an address
			return knowledgeURI + strictURLs(rest)
		}
		return hiddenAddress
	})
}

// RelayedCode is another system's code for a refusal when it is one (idp-eer writes its own in lower case), and HTTP_<status> when it is not: too
// long, a sentence, or an address or a token in a code's place.
func RelayedCode(code string, status int) string {
	if !relayedCode.MatchString(code) || strict(code) != code {
		return "HTTP_" + strconv.Itoa(status)
	}
	return code
}
