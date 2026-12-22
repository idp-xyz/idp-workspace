package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/transport"
)

func write(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoad(t *testing.T) {
	secret := write(t, "secret", strings.Repeat("s", 40))
	tok := write(t, "tok", "svc-token\n")
	f, err := Load(write(t, "c.yaml", `
targets:
  host: {endpoint: "https://host:8443"}
  eer: {endpoint: "https://eer:8080", auth: static, tokenFile: "`+tok+`", tenantId: "eer-tenant"}
webhooks: {secretFile: "`+secret+`"}
`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Targets.Host.Auth != "forward" || f.Targets.EER.TenantID != "eer-tenant" {
		t.Fatalf("%+v", f)
	}
	if v, err := f.Targets.EER.Token(); err != nil || v != "svc-token" {
		t.Fatalf("%q %v", v, err)
	}
	for _, bad := range []string{
		`targets: {host: {endpoint: "ftp://x"}}`,
		`targets: {host: {endpoint: "https://x", auth: magic}}`,
		`targets: {host: {endpoint: "https://x", auth: static}}`,
		`targets: {eer: {endpoint: "https://x"}}`,
		`targets: {host: {endpoint: "https://x", auth: exchange}}`,
		`targets: {host: {endpoint: "https://x", auth: exchange, exchange: {tokenUrl: "https://idp/token", clientId: "c"}}}`,
		`webhooks: {secretFile: "` + write(t, "short", "abc") + `"}`,
		`targets: {cmi: {endpoint: "ftp://x"}}`,
		`targets: {cmi: {endpoint: "https://x", auth: magic}}`,
		`targets: {cmi: {endpoint: "https://x", auth: static}}`,
		`targets: {cmi: {endpoint: "https://x", auth: exchange}}`,
		`targets: {cmi: {endpoint: "https://x", auth: exchange, exchange: {tokenUrl: "https://idp/token", clientId: "c", clientSecretFile: "/s"}}}`,
		`targets: {cmi: {auth: forward}}`,
		`unknown: 1`,
	} {
		if _, err := Load(write(t, "bad.yaml", bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	if f, err := Load(""); err != nil || f.Targets.Host != nil {
		t.Fatal(err)
	}
}

func TestLoadCMI(t *testing.T) {
	f, err := Load(write(t, "c.yaml", `
targets:
  cmi: {endpoint: "https://cmi:8443", auth: exchange, exchange: {tokenUrl: "https://idp/token", clientId: "idp-workspace", clientSecretFile: "/s", audience: "idp-cmi"}}
`))
	if err != nil || f.Targets.CMI == nil || f.Targets.CMI.Exchange.Audience != "idp-cmi" {
		t.Fatalf("%+v %v", f, err)
	}
	if f, err := Load(write(t, "d.yaml", `targets: {cmi: {endpoint: "https://cmi"}}`)); err != nil || f.Targets.CMI.Auth != "forward" {
		t.Fatalf("%+v %v", f, err)
	}
	if f, err := Load(write(t, "e.yaml", `targets: {host: {endpoint: "https://h"}}`)); err != nil || f.Targets.CMI != nil {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestLoadConnections(t *testing.T) {
	ex := `exchange: {tokenUrl: "https://idp/token", clientId: "idp-workspace", clientSecretFile: "/s", audience: "idp-mcp-bridge"}`
	f, err := Load(write(t, "c.yaml", `
targets:
  connections: {endpoint: "http://idp-mcp-bridge.idp-mcp-bridge.svc:8681", auth: exchange, `+ex+`, publicUrl: "https://workspace.example.com/"}
`))
	if err != nil || f.Targets.Connections == nil || f.Targets.Connections.Exchange.Audience != "idp-mcp-bridge" || f.Targets.Connections.PublicURL != "https://workspace.example.com" {
		t.Fatalf("%+v %v", f, err)
	}
	if f, err := Load(write(t, "off.yaml", `targets: {host: {endpoint: "https://h"}}`)); err != nil || f.Targets.Connections != nil {
		t.Fatalf("not configured is off: %+v %v", f, err)
	}
	// plain http for an origin the test settings name
	if _, err := Load(write(t, "t.yaml", `targets: {connections: {endpoint: "http://bridge:8681", auth: exchange, `+ex+`, publicUrl: "http://127.0.0.1:8560", testOrigins: ["127.0.0.1:8560"]}}`)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"forward auth (the bridge takes only an exchanged token)": `targets: {connections: {endpoint: "http://b:8681", publicUrl: "https://w.example"}}`,
		"static auth":                   `targets: {connections: {endpoint: "http://b:8681", auth: static, tokenFile: "/t", publicUrl: "https://w.example"}}`,
		"no public url":                 `targets: {connections: {endpoint: "http://b:8681", auth: exchange, ` + ex + `}}`,
		"public url with a path":        `targets: {connections: {endpoint: "http://b:8681", auth: exchange, ` + ex + `, publicUrl: "https://w.example/ws"}}`,
		"public url with user info":     `targets: {connections: {endpoint: "http://b:8681", auth: exchange, ` + ex + `, publicUrl: "https://u@w.example"}}`,
		"public url plain http":         `targets: {connections: {endpoint: "http://b:8681", auth: exchange, ` + ex + `, publicUrl: "http://w.example"}}`,
		"plain http for another origin": `targets: {connections: {endpoint: "http://b:8681", auth: exchange, ` + ex + `, publicUrl: "http://w.example", testOrigins: ["127.0.0.1:8560"]}}`,
		"test origin without a port":    `targets: {connections: {endpoint: "http://b:8681", auth: exchange, ` + ex + `, publicUrl: "https://w.example", testOrigins: ["127.0.0.1"]}}`,
		"no endpoint":                   `targets: {connections: {auth: exchange, ` + ex + `, publicUrl: "https://w.example"}}`,
		"no audience":                   `targets: {connections: {endpoint: "http://b:8681", auth: exchange, exchange: {tokenUrl: "https://idp/token", clientId: "c", clientSecretFile: "/s"}, publicUrl: "https://w.example"}}`,
	} {
		if _, err := Load(write(t, "bad.yaml", bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// T4 (ADR-0001 D80): the name of a credential's file is for the log. Whoever is told of the failure reads a fixed sentence.
func TestAnUnreadableCredentialDoesNotNameItsFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "token")
	for name, read := range map[string]func() (string, error){
		"the service token": (&Downstream{TokenFile: missing}).Token,
		"the client secret": (&Exchange{ClientSecretFile: missing}).Secret,
	} {
		_, err := read()
		if err == nil || err.Error() != "the credential could not be read" {
			t.Errorf("%s: a caller is told %v", name, err)
		}
		if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(transport.Cause(err), missing) {
			t.Errorf("%s: the log is told %q", name, transport.Cause(err))
		}
	}
}

// D87: how long a creation may take is idp-host's alone, and leaves this server the time to answer the page.
func TestLoadTheHostsCreateTimeout(t *testing.T) {
	f, err := Load(write(t, "c.yaml", `targets: {host: {endpoint: "https://h", timeout: 7s, createTimeout: 25s}}`))
	if err != nil || f.Targets.Host.CreateTimeout != 25*time.Second || f.Targets.Host.Timeout != 7*time.Second || f.Targets.Host.Auth != "forward" {
		t.Fatalf("%+v %v", f, err)
	}
	if f, err := Load(write(t, "d.yaml", `targets: {host: {endpoint: "https://h"}}`)); err != nil || f.Targets.Host.CreateTimeout != 0 {
		t.Fatalf("not set is the default of the dispatcher: %+v %v", f, err)
	}
	ex := `auth: exchange, exchange: {tokenUrl: "https://idp/token", clientId: "c", clientSecretFile: "/s", audience: "a"}`
	for _, bad := range []string{
		`targets: {host: {endpoint: "https://h", createTimeout: -1s}}`,
		`targets: {host: {endpoint: "https://h", createTimeout: 41s}}`,
		`targets: {host: {endpoint: "https://h", createTimeout: soon}}`,
		`targets: {eer: {endpoint: "https://e", tenantId: "t", createTimeout: 25s}}`,
		`targets: {cmi: {endpoint: "https://c", createTimeout: 25s}}`,
		`targets: {connections: {endpoint: "http://b:8681", ` + ex + `, publicUrl: "https://w.example", createTimeout: 25s}}`,
	} {
		if _, err := Load(write(t, "bad.yaml", bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
