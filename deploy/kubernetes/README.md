# idp-workspace on Kubernetes

`kubectl apply -k deploy/kubernetes` after creating the Secrets of `secrets.example.yaml` with your secret
management and pointing `kustomization.yaml`'s image at the image `deploy/build.sh` built (by digest).

- Run the `idp-workspace-migrate` Job before rolling out a new version; create the service login
  (`idp-workspace ensure-login idp_ws_svc`) and tenants (`idp-workspace seed-tenant`) as the schema owner.
- `workspace-shell` (the shell's public OIDC client), `idp-workspace` (the token-exchange client) and the
  audiences `idp-host` / `eer-runtime` must exist at the IdP (see idp-telos-go `deploy/keycloak/realm.py`).
- The NetworkPolicies assume namespaces `databases`, `ingress`, `observability`, `idp-host`, `idp-eer`;
  replace the ipBlock placeholders with your IdP and webhook addresses.
- A proxy or ingress in front of the Workspace must allow 50 s for `POST /v1/workspaces/{ws}/runs/{run}/surface/refresh`
  (a surface's data is fetched anew within the request, ADR-0001 D53).

`go test ./tests/deploy` keeps the manifests consistent; the platform repository applies them to a kind
cluster in its CI.

## Connected services (ADR-0001 D30; optional)

Off unless `targets.connections` is in `IDP_WORKSPACE_CONFIG`: then there is no page, no route (`/oauth/*` answers 404) and
`/v1/me` says `"connections": false`. To turn it on, after `idp-mcp-bridge` is deployed (its RUNBOOK 5):

```yaml
targets:
  connections:
    endpoint: http://idp-mcp-bridge.idp-mcp-bridge.svc.cluster.local:8681   # the bridge's INTERNAL API port, not the MCP port 8680
    auth: exchange                                                          # the only mode: the bridge names the member from an exchanged token and from nothing else
    exchange: {tokenUrl: https://idp.example/realms/idp/protocol/openid-connect/token, clientId: idp-workspace, clientSecretFile: /run/secrets/exchange, audience: idp-mcp-bridge}
    publicUrl: https://workspace.example                                    # the Workspace's public base URL: scheme and host, no path; https
```

| Setting | What it is |
|---|---|
| `endpoint` | The bridge's internal API (port 8681). Reachable only from the Workspace: add an egress rule to `networkpolicy.yaml` for it (the policy is default-deny and does not have one). |
| `exchange.audience` | The bridge's `IDP_BRIDGE_API_AUDIENCE`. `exchange.clientId` must be the bridge's `IDP_BRIDGE_WORKSPACE_CLIENT` (its `azp` check). The member's token carries the tenant claim the bridge reads. |
| `publicUrl` | How members' browsers reach the Workspace. Used for the two addresses below; normally the same as `IDP_WORKSPACE_PUBLIC_URL`. |
| `testOrigins` | Acceptance only, never in a deployment: exact `host:port` pairs that may be plain http (a test third party's authorization page, an http `publicUrl`). |

What the operator sets on the **bridge** so that it matches:

| On the bridge | Value |
|---|---|
| `IDP_BRIDGE_REDIRECT_URI` | `<publicUrl>/oauth/callback`, for example `https://workspace.example/oauth/callback`. Register the same address at every pre-registered client at the third party. |
| `client.document` of a `cimd` connection | `<publicUrl>/oauth/client/<connection id>.json`, for example `https://workspace.example/oauth/client/github.json`. The Workspace serves the bridge's document there, and only if the document's `client_id` is exactly that address. |

The Workspace routes (the shell is the same-origin page; the API is behind the member's token):
`GET /oauth/callback` (the shell, public, `no-store`), `GET /oauth/client/{id}.json` (public), `GET /v1/me/connections`,
`POST /v1/me/connections/{id}/authorization`, `POST /v1/me/connections/callback`, `DELETE /v1/me/connections/{id}/grant`,
`DELETE /v1/me/connections/{id}/reviewer/grant`. Pending connects (a member's started authorization, kept 10 minutes, the hash
of the state only) live in the table `connection_pending` (migration 0007: run the migrate Job before rolling out); the
Workspace itself never stores a token, code or state. Upgrade order: the bridge first, then the Workspace; roll back the other
way (an old Workspace ignores the table).

## Scheduled runs (ADR-0001 D129 to D132; optional)

Off unless `IDP_WORKSPACE_SCHEDULES` is `on`: then there is no route and no page, `/v1/me` says `"schedules": false`, and nothing starts on its own. With it
on, the service does not start when one of the settings below is missing or wrong, and says which. Every replica runs the worker; they share the work through
the database.

**Before it is turned on**: idp-host knows `idp.telos.host` 1.28.0 (an older one refuses every start with a 422), the migrate Job has run (0012), and the
identity provider has

- a client of its own, `idp-workspace-schedules`: confidential, the authorization code flow and nothing else, PKCE `S256`, consent required, the one redirect
  address `<IDP_WORKSPACE_PUBLIC_URL>/schedules/callback`, the default scope `basic` (without it the token has no `sub`) and the audience `idp-workspace` in
  its tokens. Not `idp-workspace` itself: that one exchanges tokens and has no browser flow;
- the realm role `offline_access` for the members who may use it, which is also the way to take it from them one by one;
- an idle limit of offline sessions well above 7 days (Keycloak: "Offline Session Idle", 30 days by default). The worker refreshes every consent at least once
  in 7 days; a shorter limit ends the consents of members whose tasks run once a month.

| Setting | Default | What it is |
|---|---|---|
| `IDP_WORKSPACE_SCHEDULES` | `off` | `on` or `off`, read at the start |
| `IDP_WORKSPACE_GRANT_KEY[_FILE]` | none, required | 64 hexadecimal digits (`openssl rand -hex 32`): seals the members' consents in the database. Losing it ends them all, and they cannot be taken back at the identity provider any more |
| `IDP_WORKSPACE_GRANT_KEY_PREVIOUS[_FILE]` | none | the key of before, while a new one takes over |
| `IDP_WORKSPACE_GRANT_CLIENT_ID` | `idp-workspace-schedules` | the client above |
| `IDP_WORKSPACE_GRANT_CLIENT_SECRET[_FILE]` | none, required | its secret; the file is read again at every request, so it can be replaced |
| `IDP_WORKSPACE_GRANT_AUTHORIZE_URL` | none, required | the authorization endpoint **as the members' browsers reach it** |
| `IDP_WORKSPACE_GRANT_TOKEN_URL`, `IDP_WORKSPACE_GRANT_REVOKE_URL` | none, required | the token and the revocation endpoint (RFC 7009) as this service reaches them; `IDP_IDENTITY_CA_FILE` is trusted for both |
| `IDP_WORKSPACE_GRANT_SCOPE` | `openid offline_access` | must have `offline_access` |
| `IDP_WORKSPACE_GRANT_TTL` | `90d` | how long a consent lasts before the member is asked again, `1h` to `365d`; they are reminded 7 days before |
| `IDP_WORKSPACE_SCHEDULES_PER_MEMBER` | 10 | active schedules of a member, in every workspace together (100 with the paused ones) |
| `IDP_WORKSPACE_SCHEDULE_STARTS_PER_DAY`, `IDP_WORKSPACE_SCHEDULE_STARTS_PER_TENANT_DAY` | 24, 200 | runs started in 24 hours, of a member and of the tenant |
| `IDP_WORKSPACE_SCHEDULE_ACTIVE_PER_MEMBER`, `IDP_WORKSPACE_SCHEDULE_ACTIVE_PER_TENANT` | 2, 5 | runs at the same time, those that wait for their member included. Keep the second well below idp-host's own limit of a tenant, or schedules take the places of the members who are there |

It also needs `IDP_WORKSPACE_PUBLIC_URL` and `targets.host` with `auth: exchange`. Mount the key and the secret as files, as `exchange` is mounted in
`workspace.yaml`:

```yaml
IDP_WORKSPACE_SCHEDULES: "on"
IDP_WORKSPACE_GRANT_KEY_FILE: "/etc/idp/grant/key"
IDP_WORKSPACE_GRANT_CLIENT_SECRET_FILE: "/etc/idp/grant/client-secret"
IDP_WORKSPACE_GRANT_AUTHORIZE_URL: "https://idp.example.com/realms/idp/protocol/openid-connect/auth"
IDP_WORKSPACE_GRANT_TOKEN_URL: "https://idp.example.com/realms/idp/protocol/openid-connect/token"
IDP_WORKSPACE_GRANT_REVOKE_URL: "https://idp.example.com/realms/idp/protocol/openid-connect/revoke"
```

- **Replacing the key** takes two rollouts, because both keys open and only `IDP_WORKSPACE_GRANT_KEY` seals. First: `IDP_WORKSPACE_GRANT_KEY` stays the old one,
  the new one goes into `IDP_WORKSPACE_GRANT_KEY_PREVIOUS`. Then, when every replica has both, the two change places. A consent is sealed with the new key at its
  next refresh, within 7 days; after that, and when nothing waits to be revoked (`SELECT count(*) FROM schedule_members WHERE revoke <> '[]'` is 0), the old
  one can go.
- **Turning it off** stops the starts at once, and it is what to do in an incident. Runs that go on end when their credential does (about 10 minutes); what became
  of them is written down when it is on again. Leave the grant settings in place: with them the erasure of a member can still take their consent back, and without
  them such an erasure fails and says so. Consents that members stop are taken back only while it is on.
- **Stopping one member**: `PUT /v1/admin/schedules/members/{subject}` `{"held": true}` (role `ws-admin`), or their account at the identity provider: every start
  and every renewal of a run's credential asks it anew.
- **Upgrade**: idp-host first, then this service and its migration, then the switch. **Rollback**: the switch off first, wait until no scheduled run goes on
  (`SELECT count(*) FROM schedule_firings WHERE status IN ('starting', 'running')`), then idp-host. This service itself is not rolled back past 0012: an older
  one does not start on a newer schema.
