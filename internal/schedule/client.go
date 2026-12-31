package schedule

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// CallbackPath is the page the identity provider sends the member's browser back to.
const CallbackPath = "/schedules/callback"

const (
	refreshTimeout = 10 * time.Second // one request to the identity provider
	verifyTimeout  = 5 * time.Second  // the check of the token it gave
	refreshHold    = 16 * time.Second // the lease of a refresh: both, and a moment to write
	maxAnswer      = 1 << 20
)

// Client is this service at the identity provider for the offline grants (D129): a confidential client of its own that does nothing but the authorization
// code flow with PKCE. Plain OpenID Connect; nothing of one provider.
type Client struct {
	AuthorizeURL, TokenURL, RevokeURL string
	ID                                string
	Secret                            func() (string, error)
	Scope                             string
	RedirectURL                       string
	// Issuer, when set, is what an iss parameter of the callback must be (RFC 9207).
	Issuer  string
	HTTP    *http.Client
	Timeout time.Duration // of one request; 0 = 10 seconds
}

// errRefused says that the identity provider takes the grant no more (invalid_grant). Everything else, no answer included, says nothing about the grant.
var errRefused = errors.New("the identity provider refuses the grant")

type tokens struct{ access, refresh string }

func (c *Client) authorizeURL(state, challenge string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {c.ID}, "redirect_uri": {c.RedirectURL}, "scope": {c.Scope}, "state": {state},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "prompt": {"consent"}}
	sep := "?"
	if strings.Contains(c.AuthorizeURL, "?") {
		sep = "&"
	}
	return c.AuthorizeURL + sep + q.Encode()
}

// post sends one form with the client's own credentials. An error names no token, no address and nothing the provider wrote but its error code.
func (c *Client) post(ctx context.Context, address string, form url.Values) (status int, body []byte, err error) {
	secret, err := c.Secret()
	if err != nil {
		return 0, nil, transport.Hide("no client secret", err)
	}
	form.Set("client_id", c.ID)
	form.Set("client_secret", secret)
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = refreshTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, transport.Hide("the identity provider could not be asked", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, transport.Hide("the identity provider did not answer", err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return 0, nil, transport.Hide("the identity provider's answer broke off", err)
	}
	return resp.StatusCode, body, nil
}

func errorCode(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Error
}

func (c *Client) grant(ctx context.Context, form url.Values) (out tokens, scope string, err error) {
	status, body, err := c.post(ctx, c.TokenURL, form)
	if err != nil {
		return out, "", err
	}
	if status != http.StatusOK {
		code := errorCode(body)
		if status == http.StatusBadRequest && code == "invalid_grant" {
			return out, "", errRefused
		}
		return out, "", fmt.Errorf("the token endpoint answered %d %s", status, workspace.RelayedCode(code, status))
	}
	var in struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Scope   string `json:"scope"`
	}
	if json.Unmarshal(body, &in) != nil || in.Access == "" {
		return out, "", errors.New("the token endpoint gave no access token")
	}
	return tokens{in.Access, in.Refresh}, in.Scope, nil
}

func (c *Client) exchangeCode(ctx context.Context, code, verifier string) (tokens, string, error) {
	return c.grant(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.RedirectURL}, "code_verifier": {verifier}})
}

// refresh asks for no scope: naming one would make the provider begin a new session.
func (c *Client) refresh(ctx context.Context, token string) (tokens, error) {
	out, _, err := c.grant(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}})
	return out, err
}

// revoke takes a refresh token back (RFC 7009). A token the provider does not know, or knows no more, is taken back.
func (c *Client) revoke(ctx context.Context, token string) error {
	status, body, err := c.post(ctx, c.RevokeURL, url.Values{"token": {token}, "token_type_hint": {"refresh_token"}})
	if err != nil {
		return err
	}
	code := errorCode(body)
	if status == http.StatusOK || status == http.StatusBadRequest && (code == "invalid_token" || code == "invalid_grant") {
		return nil
	}
	return fmt.Errorf("the revocation endpoint answered %d %s", status, workspace.RelayedCode(code, status))
}

// sidOf reads the session id out of a token whose signature was checked already; "" when it has none.
func sidOf(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var c struct {
		SID string `json:"sid"`
	}
	_ = json.Unmarshal(raw, &c)
	if len(c.SID) > 256 || !workspace.Storable(c.SID) {
		return ""
	}
	return c.SID
}
