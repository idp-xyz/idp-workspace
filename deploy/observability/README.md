# idp-workspace observability

`alerts.yaml` holds Prometheus rules (plain rule-file format); `alerts_test.yaml` is their unit test. CI runs it with the mirror's Prometheus image:

    bash deploy/pull-image.sh ghcr.io/idp-xyz/mirror:docker.io__prom__prometheus__v3.14.0@sha256:5ce7540c3c00ef4ab0c9d2c995c6a5b9c421f44b4a115d97a2c7af3b1c21cbb0
    docker run --rm -v "$PWD/deploy/observability:/r:ro" -w /r --entrypoint promtool ghcr.io/idp-xyz/mirror:docker.io__prom__prometheus__v3.14.0@sha256:5ce7540c3c00ef4ab0c9d2c995c6a5b9c421f44b4a115d97a2c7af3b1c21cbb0 test rules alerts_test.yaml

`go test ./tests/deploy` checks that every metric, label, route, outcome and target the rules and their test series name is one the service has.

**Load the rules after the release that exports `idp_workspace_info` is rolled out**, or `IdpWorkspaceMetricsMissing` fires. Before a rollback to an
older release, take them out for the same reason.

## Metrics

Served at `/metrics` on `IDP_METRICS_LISTEN` (9566 in `deploy/kubernetes`; off when unset), never on the port of the API.

| Metric | Meaning |
|---|---|
| `idp_workspace_http_requests_total{route,status}` | requests. `route` is the route's pattern (`GET /v1/workspaces/{ws}/inbox`), never a path. A request refused for its token has the pattern of the route it asked for; `unmatched` is what no route takes (a wrong method, an unknown POST). An unknown GET is `GET /`, the shell's catch-all |
| `idp_workspace_http_request_duration_seconds{route}` | how long they took. Event streams and 401s are counted above and not timed here |
| `idp_workspace_http_in_flight_requests` | requests being answered now, open event streams among them |
| `idp_workspace_http_open_streams` | event streams open now. A stream is counted as a request when it ends; one that is open when the process stops never is |
| `idp_workspace_invocations_total{target,status,outcome}` | actions put to a target. `status` is what the record says (`succeeded`, `failed`); `outcome` says what it means: `succeeded`; `refused` (the target said no, or the workspace could not put it to the target); `unavailable` (no answer, or a 5xx, an app backend's too; also a target that is not configured or whose address is none); and, when the target was not called, `internal` (the workspace itself failed: its key did not sign a run's file ticket) or `credential` (nothing to call it with: the identity provider gave no token, a credential's file cannot be read, no webhook secret is configured). It is in the metric and in the log line of a failed action, not in the record and not in the answer |
| `idp_workspace_db_up` | 1 when this process reaches PostgreSQL, asked at each scrape |
| `idp_workspace_schedule_firings_total{state,code}` | scheduled runs by what became of them: `running` (started), `done`, `skipped`, `failed`; `code` says why one was left out or failed (`missed`, `still_running`, `limit`, `busy`, `unavailable`, `grant_refused`, `run_failed` ...; the list is `ScheduleFiring.code` of the contract) and is empty otherwise. Counted by the replica that did it |
| `idp_workspace_schedule_lag_seconds` | how long the scheduled run that waits longest has been due without having been started, 0 when none waits. Read from the database, so the same on every replica; one that waits for a place is in it |
| `idp_workspace_schedule_grants{state}` | members by the state of their consent to scheduled runs: `none`, `active`, `refused`, `revoking`. One that stays `revoking` is a consent that the identity provider has not taken back |
| `idp_workspace_info{version}` | always 1 |

The three of the schedules are only there where `IDP_WORKSPACE_SCHEDULES` is on.

The internal file endpoint (`IDP_WORKSPACE_INTERNAL_LISTEN`, for idp-sandbox and idp-host) is another server with another mux: its requests are in none
of these.

### What a status means here

| `status` | Whose it is |
|---|---|
| 500 | the workspace's own failure, a panic included, and a run's file ticket that its key did not sign (`INTERNAL`, `outcome="internal"`). One exception: `.../runs/{run}/surface` and `.../surface/refresh` pass on idp-host's own 5xx, so a 500 of these two may be idp-host's |
| 502 | a system behind it failed, did not answer or is not configured, or there was no credential to call it with (`outcome="credential"`: look at the identity provider first): idp-host, idp-eer, idp-cmi, idp-mcp-bridge. An app backend's 5xx is a 409 here (`TARGET_REJECTED`) and shows only in `outcome="unavailable"` |
| 503 | a part that is not configured, or `/readyz` while the database is gone |
| 499 | never an answer: the caller had left, and what the handler then said was a 5xx. No alert reads it, but many of them at once mean that callers give up waiting |

## Alerts

| Alert | Fires when | Severity |
|---|---|---|
| `IdpWorkspaceMetricsMissing` | nothing exports `idp_workspace_info` for 5 minutes | critical |
| `IdpWorkspaceDatabaseDown` | a replica's `idp_workspace_db_up` is 0 for 2 minutes | critical |
| `IdpWorkspaceErrorBudgetBurnFast` | more than 7% of the requests of 5 minutes are 500, above 0.05 requests a second, for 5 minutes | critical |
| `IdpWorkspaceErrorBudgetBurnSlow` | fewer than 99% of the requests of an hour are not 500, with the same traffic, for 30 minutes | warning |
| `IdpWorkspaceDownstreamErrors` | more than half of a route's requests of 15 minutes are 502, and at least 5, for 10 minutes | warning |
| `IdpWorkspaceTargetFailing` | more than half of the actions of 15 minutes put to a kind of target are `unavailable`, of at least 5, for 10 minutes; those that are `internal` or `credential` are not counted on either side | warning |
| `IdpWorkspaceSigningFailed` | one action of the last 15 minutes is `internal`: the workspace's signing key | warning |
| `IdpWorkspaceInvokeSlow` | the p95 of starting an action over 15 minutes is above 5 s, of at least 10, for 15 minutes | warning |
| `IdpWorkspaceSchedulesLate` | a scheduled run was due more than 10 minutes ago and is not started, for 5 minutes. A member whose runs all wait for a confirmation can cause it, for an hour at most: the description says how to tell | warning |

The probes (`GET /healthz`, `GET /readyz`, `GET /version`) are in neither side of the two budget alerts: a replica gets one every few seconds, which would
hide the errors of a quiet service and always meet the traffic floor. When idp-host is down, expect one `IdpWorkspaceDownstreamErrors` per route that
needs it, `IdpWorkspaceTargetFailing` for `host.run`, and no page for the workspace. When the identity provider is down, expect
`IdpWorkspaceDownstreamErrors` and no `IdpWorkspaceTargetFailing`.

## What the log says of a failed request

Any route can end in one of two lines: `request failed` (a 500 of the workspace's own, with `error`) and `a call to another system failed` (a 502, with
`code` and `cause`). They name the `method` and the `route` (the pattern, as in the metrics; `unmatched` without one), not the path: the field was `path`
before D104, so a search for it finds nothing in the new lines. `error` and `cause` say which system was called by scheme and host (`Get
http://idp-host:8450: dial tcp ...`), without the path and the query; so does every other line about a call that failed. Only the operator's own fixed
addresses are told in full: the object store's bucket when the start fails, and the trace collector. What a database error says is unchanged.

So **neither line says which run, file or member it was about, and the trace does not either** (its spans have the route, the method and the
status). To find the object, use the lines that carry ids as fields of their own: `an action was not taken by its target` (`invocation`, with `target`,
`code`, `outcome` and `cause`), `a run's events cannot be relayed`, `a run's event stream broke off` and `the run could not be followed` (`run`),
`file ticket refused` (`run`), `file view refused` (`file`, `run`) and `erasure not complete` (`erasure`). A file whose content the object store did not
give is in no line; the route and the time are what there is.

## Service level objectives (30 days)

| SLI | Objective | Where |
|---|---|---|
| Requests that are not a 500 / all requests but the probes | 99.5 % | `idp_workspace:availability:ratio_rate1h`, the budget alerts |
| p95 latency of `POST /v1/workspaces/{ws}/actions/invoke` | under 5 s | `idp_workspace:invoke_latency_p95:15m` |

The objectives and thresholds are starting values chosen without production traffic; revisit them after a month of real data.
