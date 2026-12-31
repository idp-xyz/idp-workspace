// Package scheduletest holds the doubles of the scheduled runs' tests: an identity provider that gives, refreshes, rotates and revokes offline grants
// as the measured one does, and an idp-host that keeps runs by their conversation and their key.
package scheduletest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"idp-workspace/adapters/identity"
)

// Client is the client the double knows.
const (
	ClientID     = "idp-workspace-schedules"
	ClientSecret = "schedules-client-secret"
	Callback     = "https://workspace.example/schedules/callback"
)

// User is a member as the identity provider knows them.
type User struct {
	Name     string // preferred_username
	Sub      string // "" = the name
	Tenant   string
	Roles    []string
	Disabled bool
}

type session struct {
	user    string
	sid     string
	refresh map[string]bool // the refresh tokens of the session, true for the one that may be used
	ended   bool
}

type code struct{ user, sid, challenge string }

// IDP is an identity provider. Its fields may be set while it runs, under Set.
type IDP struct {
	URL     string
	Profile identity.Profile
	Secret  []byte // signs the tokens (the development verifier takes them)

	mu    sync.Mutex
	n     int
	users map[string]*User
	codes map[string]code
	all   []*session
	Knobs Knobs
	// what was asked
	Refreshes, Revocations, Exchanges int
	exchanged                         map[string]string // host token -> subject token
	Forms                             []map[string]string
}

// Knobs are what a test turns.
type Knobs struct {
	Rotate        bool          // every refresh gives a new refresh token and ends the one before
	Down          bool          // no answer: the connection is cut
	Status        int           // everything is answered with this status, and with what a grant that is refused is answered with
	RevokeStatus  int           // the revocation endpoint answers this and takes nothing back
	NoRefresh     bool          // the code brings no refresh token
	NoSub         bool          // the access token has no sub (the client lacks the scope basic)
	Forged        bool          // the access token is signed with another key
	Scope         string        // what the token answer says was granted
	RefreshAs     string        // a refresh brings this user's token
	Before        func()        // runs before a refresh is answered
	Life          time.Duration // of an access token; 0 = an hour
	ExchangeFails bool
}

// NewIDP starts one.
func NewIDP(t testing.TB, p identity.Profile, secret []byte) *IDP {
	i := &IDP{Profile: p, Secret: secret, users: map[string]*User{}, codes: map[string]code{}, exchanged: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(i.serve))
	t.Cleanup(srv.Close)
	i.URL = srv.URL
	return i
}

// Set changes the double under its lock.
func (i *IDP) Set(f func(k *Knobs)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	f(&i.Knobs)
}

// Put makes or replaces a user.
func (i *IDP) Put(u User) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if u.Sub == "" {
		u.Sub = u.Name
	}
	i.users[u.Name] = &u
}

// Consent is the consent page: the user, signed in under a session, agrees, and the browser is sent back with the code.
func (i *IDP) Consent(user, sid, challenge string) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.n++
	c := fmt.Sprintf("code-%d", i.n)
	i.codes[c] = code{user, sid, challenge}
	return c
}

// Withdraw ends every offline session of a user, as withdrawing the consent or signing out everywhere does.
func (i *IDP) Withdraw(user string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, s := range i.all {
		if s.user == user {
			s.ended = true
		}
	}
}

// Alive counts the offline sessions of a user that have not ended.
func (i *IDP) Alive(user string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	n := 0
	for _, s := range i.all {
		if s.user == user && !s.ended {
			n++
		}
	}
	return n
}

// Counts are the refreshes, revocations and exchanges that were asked for.
func (i *IDP) Counts() (refreshes, revocations, exchanges int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.Refreshes, i.Revocations, i.Exchanges
}

// RefreshTokens are all refresh tokens that were ever given.
func (i *IDP) RefreshTokens() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	var out []string
	for _, s := range i.all {
		for t := range s.refresh {
			out = append(out, t)
		}
	}
	return out
}

// LastForm is the last form of a grant type.
func (i *IDP) LastForm(grantType string) map[string]string {
	i.mu.Lock()
	defer i.mu.Unlock()
	for n := len(i.Forms) - 1; n >= 0; n-- {
		if i.Forms[n]["grant_type"] == grantType {
			return i.Forms[n]
		}
	}
	return nil
}

// Token is a token of a user's own sign-in, as the shell has it.
func (i *IDP) Token(user, sid string) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.token(i.users[user], sid)
}

func (i *IDP) token(u *User, sid string) string {
	life := i.Knobs.Life
	if life == 0 {
		life = time.Hour
	}
	i.n++
	now := time.Now()
	c := jwt.MapClaims{"iss": i.Profile.Issuer, "aud": i.Profile.Audience, "sub": u.Sub, "preferred_username": u.Name, i.Profile.TenantClaim: u.Tenant, i.Profile.RolesClaim: u.Roles,
		"iat": now.Unix(), "exp": now.Add(life).Unix(), "sid": sid, "azp": ClientID, "jti": fmt.Sprintf("jti-%d", i.n)}
	if i.Knobs.NoSub {
		delete(c, "sub")
	}
	key := i.Secret
	if i.Knobs.Forged {
		key = []byte("another key, of the same length as the right one")
	}
	s, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(key)
	return s
}

func (i *IDP) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := map[string]string{"path": r.URL.Path}
	for k := range r.PostForm {
		form[k] = r.PostForm.Get(k)
	}
	i.mu.Lock()
	before, down := i.Knobs.Before, i.Knobs.Down
	i.mu.Unlock()
	if down {
		if h, ok := w.(http.Hijacker); ok {
			if c, _, err := h.Hijack(); err == nil {
				_ = c.Close()
			}
		}
		return
	}
	if before != nil && form["grant_type"] == "refresh_token" {
		before()
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.Forms = append(i.Forms, form)
	answer := func(status int, body map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	refuse := func(why string) {
		answer(400, map[string]any{"error": why, "error_description": "Offline user session not found"})
	}
	if form["grant_type"] != "urn:ietf:params:oauth:grant-type:token-exchange" && (form["client_id"] != ClientID || form["client_secret"] != ClientSecret) {
		answer(401, map[string]any{"error": "invalid_client"})
		return
	}
	switch {
	case i.Knobs.Status != 0:
		answer(i.Knobs.Status, map[string]any{"error": "invalid_grant"})
	case r.URL.Path == "/revoke":
		i.Revocations++
		if i.Knobs.RevokeStatus != 0 {
			answer(i.Knobs.RevokeStatus, map[string]any{"error": "temporarily_unavailable"})
			return
		}
		for _, s := range i.all { // any refresh token of the session ends the session, an older one too
			if _, ok := s.refresh[form["token"]]; ok {
				s.ended = true
			}
		}
		w.WriteHeader(200)
	case form["grant_type"] == "authorization_code":
		c, ok := i.codes[form["code"]]
		delete(i.codes, form["code"])
		sum := sha256.Sum256([]byte(form["code_verifier"]))
		if !ok || c.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || form["redirect_uri"] != Callback {
			refuse("invalid_grant")
			return
		}
		out := map[string]any{"access_token": i.token(i.users[c.user], c.sid), "expires_in": 600, "token_type": "Bearer", "scope": "openid basic offline_access"}
		if i.Knobs.Scope != "" {
			out["scope"] = i.Knobs.Scope
		}
		if !i.Knobs.NoRefresh {
			i.n++
			t := fmt.Sprintf("offline-%s-%d-abcdefghij", c.user, i.n)
			var in *session // measured: a consent given again in the same session is the same offline session
			for _, s := range i.all {
				if s.user == c.user && s.sid == c.sid && !s.ended {
					in = s
				}
			}
			if in == nil {
				in = &session{user: c.user, sid: c.sid, refresh: map[string]bool{}}
				i.all = append(i.all, in)
			}
			in.refresh[t] = true
			out["refresh_token"] = t
		}
		answer(200, out)
	case form["grant_type"] == "refresh_token":
		i.Refreshes++
		for _, s := range i.all {
			usable, ok := s.refresh[form["refresh_token"]]
			if !ok {
				continue
			}
			u := i.users[s.user]
			if s.ended || !usable || u == nil || u.Disabled {
				refuse("invalid_grant")
				return
			}
			as := u
			if i.Knobs.RefreshAs != "" {
				as = i.users[i.Knobs.RefreshAs]
			}
			out := map[string]any{"access_token": i.token(as, s.sid), "expires_in": 600, "refresh_token": form["refresh_token"]}
			if i.Knobs.Rotate {
				i.n++
				t := fmt.Sprintf("offline-%s-%d-rotated", s.user, i.n)
				s.refresh[form["refresh_token"]], s.refresh[t] = false, true
				out["refresh_token"] = t
			}
			answer(200, out)
			return
		}
		refuse("invalid_grant")
	default: // the exchange for idp-host
		i.Exchanges++
		if i.Knobs.ExchangeFails {
			answer(500, map[string]any{"error": "server_error"})
			return
		}
		if form["requested_token_type"] != "urn:ietf:params:oauth:token-type:access_token" { // measured: an offline session cannot be exchanged into a session-bound token
			answer(400, map[string]any{"error": "invalid_request"})
			return
		}
		var claims jwt.MapClaims
		if _, err := jwt.ParseWithClaims(form["subject_token"], &claims, func(*jwt.Token) (any, error) { return i.Secret, nil }); err != nil {
			answer(400, map[string]any{"error": "invalid_token"})
			return
		}
		name, _ := claims["preferred_username"].(string)
		i.n++
		t := fmt.Sprintf("host:%s:%d", name, i.n)
		i.exchanged[t] = form["subject_token"]
		answer(200, map[string]any{"access_token": t, "expires_in": 600})
	}
}
