# User service

Profile and RBAC source of truth. It owns the `users` and
`user_roles` tables and a small route surface: self/service routes
plus cross-user profile routes (see
[Shared profile routes](#shared-profile-routes)). The auth service
calls it on every login to find-or-create the profile and on every
token refresh to re-read roles, so its availability gates logins for
the whole stack even though no browser ever talks to it directly.
Roles travel as JWT claims minted by auth from this service's answers;
downstream RBAC is stateless.

The developer view (packages, data model, flows, configuration
defaults) is [services/user/README.md](../../services/user/README.md).

What an operator sees it doing:

- Create a profile when a first-seen identity signs in
  (`POST /internal/users/upsert`, service role with subject `svc:auth`
  only). Returning logins skip the upsert: auth re-reads roles with
  `GET /users/{id}` instead.
- Seed `preferred_currency` for new accounts from the login request's
  Accept-Language hint (`de-DE` becomes EUR); unmapped or absent hints
  default to USD. The SPA converts market values into this currency.
- Serve profile reads (`GET /users/{id}`: self, service, or admin) and
  self-service edits (`PATCH`: handle, avatar URL, preferred currency,
  profile visibility, landing-page preference).
- Store roles (`user`, `admin`) and hand them to auth at mint and
  refresh time. Admin grants are a psql lever, not an API (see
  [Admin levers](#admin-levers)); they land in the JWT at the next
  login or refresh.
- Serve cross-user profile lookup, batch hydration, and search over
  listed handles (`/shared/profiles/*`; any authenticated caller, not
  just self) for bff and social (see
  [Shared profile routes](#shared-profile-routes)).
- Delete the profile row as the last leg of account deletion
  (`DELETE /users/{id}`, self only, idempotent). The bff orchestrates
  the other legs first, in order: collection purge, social graph
  purge, then auth identity wipe.

## Architecture

```mermaid
graph LR
    browser[browser SPA] -->|:8090| gw[APISIX gateway]
    gw --> bff
    bff -->|user bearer: get, patch, delete /users/id| user
    auth -->|service token: upsert at login, get at refresh| user
    social[social] -->|bearer: followee validation, profile cards| user
    user -->|TLS verify-full :5432| pg[(user-pg)]
    exp[postgres-exporter sidecar] -->|loopback| pg
    prom[Prometheus] -.->|scrape :9187| exp
    user -.->|OTLP :4317| otel[otel-agent]
    css[ClusterSecretStore vg-fake] --> es[ExternalSecret user-pg-credentials]
    es -.->|password| user
    es -.->|password| pg
    cm[cert-manager ClusterIssuer vg-ca] -.->|user-pg-tls secret| pg
```

No external providers, no cron workloads, no cache. One deployment
(`user`), one StatefulSet (`user-pg`) with a postgres-exporter sidecar.
NetworkPolicies restrict ingress: `user:8080` accepts only auth, bff,
and social pods; `user-pg:5432` accepts only user pods; `user-pg:9187` accepts
only Prometheus from `vg-platform`.

The login hot path, because it explains most incidents involving this
service:

```mermaid
sequenceDiagram
    participant B as bff
    participant A as auth
    participant U as user
    participant P as user-pg
    B->>A: login callback (or refresh)
    A->>U: POST /internal/users/upsert (first-seen identity) / GET /users/id (returning login, refresh)
    U->>P: INSERT ... ON CONFLICT DO NOTHING + role grant + role read
    P-->>U: profile row + roles
    U-->>A: id + roles
    A-->>B: JWT with role claims
```

Note only the first-seen-identity leg writes (the conflicting insert
plus an idempotent role grant); returning logins and refreshes read.
A read-only Postgres therefore fails first-time sign-ins while
returning logins, refreshes, and profile reads stay green. Failure
mode 1 below covers it.

## Shared profile routes

The routes under `/shared/profiles` serve cross-user reads: any
valid bearer may call them, with no self-scoping, so the caller can be
looking up anyone.

- `GET /shared/profiles/{handle}` resolves a handle to its
  `ProfileCard` (user id, handle, avatar URL, profile_visibility).
  Private profiles answer the same 404 as an unknown handle, so
  resolution is never an existence oracle.
- `GET /shared/profiles/by-ids` batch-loads cards for hydration, up to
  100 ids, regardless of visibility - actions are signed, so page
  access is gated by the caller, not by this route.
- `GET /shared/profiles/search` substring-matches listed profiles'
  folded handles, up to 20 results, folded-key order; `unlisted` and
  `private` profiles are both excluded from results.

Callers: bff uses all three (the profile page, card hydration, and the
people-search box). social uses only `by-ids`, for followee validation
and the profile cards it attaches to posts and comments; it never
resolves a bare handle or searches.

The 429 `handle_cooldown` response an operator might expect to find
here lives on `PATCH /users/{id}` (self-service rename), not on any of
these three - none of the shared routes can answer 429.

## Running it

Tilt resource `user` (label `services`), image rebuilt on changes under
`libs/go/` or `services/user/`, depends on `secret-store` and
`user-pg`. Auth depends on user, so user comes up first; expect 401s
from bearer routes until auth serves its JWKS.

| Surface            | Where                                                                                                                                                                      |
| ------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Service in-cluster | `user:8080` (vgkeep namespace)                                                                                                                                             |
| Direct dev port    | `localhost:8081` (Tilt port-forward; the 8090 gateway fronts only the bff)                                                                                                 |
| Postgres           | `localhost:5433` -> `user-pg:5432`                                                                                                                                         |
| Liveness           | `GET /healthz`, static ok, no auth                                                                                                                                         |
| Readiness          | `GET /readyz`, pings the pg pool, no auth; JWKS is deliberately not checked                                                                                                |
| Bruno              | `bruno/user/` (`get-self`, `update-self`); run `auth/dev-token` first to fill `access_token` and `user_id`; `user_url` is `http://localhost:8081` in the local environment |

Task targets that touch this module:

- `task user:gen` regenerates `internal/gen/api/server.gen.go` from
  `api/user.yaml` (also runs inside root `task gen`; CI fails on drift).
- `task user:db:migrate` runs `go run ./cmd/user migrate` against
  `DATABASE_URL` (also runs under root `task migrate`, alongside every
  other migrate-capable service).
- Root `task build`, `task lint`, `task test:short`, `task test:cover`,
  `task tidy`, `task check` iterate over this module like every other.
  Coverage gate: `scripts/coverage.sh 80`, excluding `/internal/gen/`
  and `/cmd/`.
- `task grant-fixture-admin` grants the dev admin fixture its role by
  inserting into this service's database (see Admin levers).

Migrate mode: `user migrate` applies embedded SQL migrations and exits.
The deployment runs it as the `migrate` init container on every
rollout; concurrent runs serialize on golang-migrate's advisory lock
and a no-change run succeeds.

## Configuration

All config is environment variables parsed at startup
(`internal/config`); a missing required variable is a fatal error
before the listener opens.

| Variable                      | Required       | Default       | Source                                                                                              | Notes                                                                                                     |
| ----------------------------- | -------------- | ------------- | --------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| `HTTP_ADDR`                   | no             | `:8080`       | binary default                                                                                      |                                                                                                           |
| `DATABASE_URL`                | yes            | none          | composed in `deploy/charts/user/templates/deployment.yaml` from chart values plus `$(PG_PASSWORD)`  | carries `sslmode=verify-full&sslrootcert=/etc/vg/pg-ca/ca.crt`                                            |
| `PG_PASSWORD`                 | chart-internal | none          | secret `user-pg-credentials`, key `password`                                                        | filled by the ExternalSecret; only ever referenced inside `DATABASE_URL`                                  |
| `HANDLE_CHANGE_COOLDOWN`      | no             | `24h`         | chart value `env.handleChangeCooldown`; Tilt overrides it to `5s` for the dev loop                  | minimum wait between handle changes per user                                                              |
| `JWKS_URL`                    | yes            | none          | chart value `env.jwksUrl`, default `http://auth:8080/.well-known/jwks.json`                         | keys fetched lazily and cached by kid; unknown-kid refetch at most every 30s                              |
| `JWT_ISSUER`                  | no             | `vgkeep-auth` | chart value `env.jwtIssuer`                                                                         |                                                                                                           |
| `JWT_AUDIENCE`                | no             | `vgkeep`      | chart value `env.jwtAudience`                                                                       |                                                                                                           |
| `SERVICE_VERSION`             | no             | `dev`         | chart sets it to the image tag                                                                      | stamped onto telemetry as `service.version`                                                               |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | no             | unset         | chart value `otel.exporterEndpoint`, default `http://otel-agent.vg-platform.svc.cluster.local:4317` | empty disables all export: logs stay on stdout as JSON, every metric and trace in this document goes dark |

Secret chain in dev: `.env` `PG_USER_PASSWORD` (listed in
`.env.example`) -> Tiltfile publishes it into ClusterSecretStore
`vg-fake` under key `user/pg-password` -> ExternalSecret
`user-pg-credentials` (refreshInterval 1m) -> pod env. The deployment
re-rolls when the ExternalSecret shape changes (checksum annotation);
rotating only the value needs a Tilt re-apply.

There are no provider or mode flags. When auth is absent or its JWKS is
unreachable, every bearer route answers 401 (`missing_token` or
`invalid_token` problem codes) while `/healthz` and `/readyz` stay
green; the service never crashes over JWKS.

## Datastore: user-pg

One Postgres 19 instance, database `user`, user `user`. Schema at a
glance: `users` (uuid id, citext unique email, handle with a generated
`handle_key` fold column backing a unique index, handle_changed_at,
avatar_url, profile_visibility checked to `private | unlisted |
listed`, preferred_currency with a `^[A-Z]{3}$` check, landing_page
checked to `collection | feed | explore`, timestamps) and `user_roles`
(user_id FK cascade-delete, role checked to `user | admin`, composite
PK). The migrations so far (`000001_init`, `000002_preferred_currency`,
`000003_handle`, `000004_landing_page`, `000005_listed_index`),
embedded in the binary and applied by the init container or
`task user:db:migrate`.

Connection facts: TLS `verify-full` against the cert-manager-issued
`user-pg-tls` cert (ClusterIssuer `vg-ca`, 90-day duration, renewed
automatically; the client mounts only the CA). The app pool is pgxpool
with no explicit ceiling, so the max is pgxpool's default (the greater
of 4 and the pod's visible CPU count); `vg_pgkit_pool_connections_max`
is the live truth. Server-side `max_connections` is the postgres image
default of 100. The exporter sidecar connects over pod-local loopback
without TLS and serves `:9187`, scraped through the `user-pg`
ServiceMonitor; its series carry `service="user-pg"` (a target label),
while everything the app exports carries the resource attribute
`service_name="user"`. Use the right one per query.

## Telemetry

### Metrics

Everything below reaches Prometheus through the OTLP pipeline
(otel-agent -> otel-gateway -> remote write); nothing here adds a
scrape endpoint. All app series: `service_name="user"`.

Shared plumbing, already emitted today:

| Metric (Prometheus name)                                             | Instrument           | Unit          | Labels                                                                                                                                          | Answers                                                                       |
| -------------------------------------------------------------------- | -------------------- | ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| `http_server_request_duration_seconds_{count,sum,bucket}`            | histogram (otelhttp) | s             | `http_route` (matched mux pattern including the method, e.g. `POST /internal/users/upsert`, `GET /users/{userId}`), `http_response_status_code` | RED for every route: rate, errors, duration; exemplars link buckets to traces |
| `go_goroutine_count`, `go_memory_used_bytes` (among the runtime set) | gauge (otel runtime) | short / bytes | none                                                                                                                                            | leak or runaway-allocation checks                                             |

PG pool, emitted since pgkit gained pool instrumentation (no labels;
`service_name` scopes them):

| Prometheus name                            | Instrument         | Unit         | Answers                                                |
| ------------------------------------------ | ------------------ | ------------ | ------------------------------------------------------ |
| `vg_pgkit_pool_connections`                | observable gauge   | {connection} | connections held (constructing + acquired + idle)      |
| `vg_pgkit_pool_connections_idle`           | observable gauge   | {connection} | idle headroom right now                                |
| `vg_pgkit_pool_connections_max`            | observable gauge   | {connection} | configured ceiling; saturation denominator             |
| `vg_pgkit_pool_acquires_total`             | observable counter | {acquire}    | pool demand rate; mean-wait denominator                |
| `vg_pgkit_pool_empty_acquires_total`       | observable counter | {acquire}    | acquires that had to wait on a drained pool            |
| `vg_pgkit_pool_acquire_wait_seconds_total` | observable counter | s            | total wait; divided by acquires = mean acquire latency |

Domain metrics, meter `github.com/levonn-dev/vgkeep/services/user`
(this service has no Valkey, so no `vg_valkeykit_*` series exist for
it):

| Metric                    | Prometheus name                 | Instrument | Unit     | Labels (bounded)                    | Answers                                                                                                                                                                        |
| ------------------------- | ------------------------------- | ---------- | -------- | ----------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `vg.user.account.upserts` | `vg_user_account_upserts_total` | counter    | {upsert} | `outcome` = `created` \| `existing` | signup rate from the profile side (`created`); `existing` is an upsert converging on an already-present row. Only first-seen identities upsert - returning logins read instead - so a quiet counter under steady login traffic is normal; zero `created` while first-time sign-ins are happening means the auth-to-user leg is broken |
| `vg.user.currency.seeds`  | `vg_user_currency_seeds_total`  | counter    | {seed}   | `source` = `locale` \| `fallback`   | is the Accept-Language to preferred_currency plumbing alive; a fallback share of 100 percent means auth stopped forwarding locale hints or the mapping regressed               |
| `vg.user.account.deletes` | `vg_user_account_deletes_total` | counter    | {delete} | `outcome` = `deleted` \| `noop`     | account-deletion leg health; a noop is a retry converging on an already-deleted row                                                                                            |

Emission sites, precisely: every counter is a field on
`server.Handlers`, created in `server.New` (registration failure is
logged and does not stop startup, matching the bff's counter).
`UpsertUser` increments `account.upserts` after the store call, with
`outcome=created` exactly when the store reports the insert took (the
store's created/existing branch is surfaced to the handler);
`currency.seeds` increments only on the created branch, `source=locale`
when the hint parsed and mapped to a currency (a US hint mapping to USD
counts as `locale`), `fallback` for absent, unparseable, or unmapped
hints. `DeleteUser` increments `account.deletes` with `outcome` from
the delete's rows-affected count. No user ids, emails, or other
unbounded values ever become label values.

### Logs

JSON on stdout plus OTLP to Loki, label `service_name="user"`, trace
and span ids attached by the shared slog handler. Existing events:
`http request` (INFO: method, path, status, duration_ms, once per
request), `user service listening` (INFO: addr), `panic recovered`
(ERROR: panic, path), `fatal` (ERROR: err, then exit).

Additions, closing the gap that a 500 today leaves no server-side
cause anywhere:

| Event             | Level | Fields                                                                                                             | Emission site                                                                                      |
| ----------------- | ----- | ------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| `handler error`     | ERROR | `op` = `upsert` \| `get` \| `update` \| `delete` \| `shared_profile` \| `shared_by_ids` \| `shared_search`, `err` | each handler path that answers a 500, logged with the request context before the problem response |
| `account created` | INFO  | `user_id`, `preferred_currency`, `currency_source`                                                                | `UpsertUser`, created branch only                                                                  |
| `account deleted` | INFO  | `user_id`, `outcome`                                                                                              | `DeleteUser`                                                                                       |

Emails stay out of log fields.

### Traces

otelhttp server spans (named `user`, route attribute from the matched
mux pattern), otelpgx client spans per query, and both callers wrap
their clients in otelhttp transports, so a login trace in Jaeger
(service `user`) runs browser -> bff -> auth -> user -> pg unbroken.
Latency panels carry exemplars into these traces.

## Dashboard: vg-user

File `deploy/charts/platform/files/dashboards/user.json`, uid
`vg-user`, title `User Service`, provisioned into Grafana's
`vgkeep` folder. Open it at http://localhost:3000/d/vg-user while
`task run` holds the Grafana port-forward. Structural conventions
are the ones shared by every vgkeep dashboard: schemaVersion 39,
tags `["vgkeep"]`, timezone
`browser`, refresh `30s`, an explicit datasource object on every target
(`prometheus` or `loki` by uid), timeseries for rates and durations,
stat only for headline values, default palette, no dual-axis anywhere;
`legendFormat` from a label on every multi-series panel; latency
targets set `"exemplar": true`.

Overview:

1. Availability. timeseries, unit `short`, legend
   `{{pod}}`.

    ```promql
    up{namespace="vgkeep", pod=~"user-.*"}
    ```

2. Request rate. stat, unit `reqps`.

    ```promql
    sum(rate(http_server_request_duration_seconds_count{service_name="user"}[5m]))
    ```

3. 5xx ratio. stat, unit `percentunit`; state thresholds green
   under 0.05 / red at 0.05 (the vg-service-5xx page objective).

    ```promql
    sum(rate(http_server_request_duration_seconds_count{service_name="user",http_response_status_code=~"5.."}[5m])) / sum(rate(http_server_request_duration_seconds_count{service_name="user"}[5m]))
    ```

4. p99 latency. stat, unit `s`; state thresholds green under 0.5 /
   yellow at 0.5 (the vg-service-p99 warn objective).

    ```promql
    histogram_quantile(0.99, sum by (le) (rate(http_server_request_duration_seconds_bucket{service_name="user"}[5m])))
    ```

HTTP:

5. Request rate by route. timeseries, unit `reqps`, legend
   `{{http_route}}`.

    ```promql
    sum by (http_route) (rate(http_server_request_duration_seconds_count{service_name="user"}[$__rate_interval]))
    ```

6. 5xx ratio (5m). timeseries, unit `percentunit`.

    ```promql
    sum(rate(http_server_request_duration_seconds_count{service_name="user",http_response_status_code=~"5.."}[5m])) / sum(rate(http_server_request_duration_seconds_count{service_name="user"}[5m]))
    ```

7. Latency by route (p95/p99). timeseries, unit `s`, exemplars on,
   legends `p95 {{http_route}}` / `p99 {{http_route}}`.

    ```promql
    histogram_quantile(0.95, sum by (le, http_route) (rate(http_server_request_duration_seconds_bucket{service_name="user"}[$__rate_interval])))
    histogram_quantile(0.99, sum by (le, http_route) (rate(http_server_request_duration_seconds_bucket{service_name="user"}[$__rate_interval])))
    ```

8. 4xx and 5xx by route and status. timeseries, unit `reqps`, legend
   `{{http_route}} {{http_response_status_code}}`. This is where 401
   floods (JWKS trouble) and 403 spikes (authz regressions) show up
   without their own metric.

    ```promql
    sum by (http_route, http_response_status_code) (rate(http_server_request_duration_seconds_count{service_name="user",http_response_status_code=~"4..|5.."}[$__rate_interval]))
    ```

Accounts:

9. Account upserts by outcome (5m). timeseries, unit `short`, legend
   `{{outcome}}`.

    ```promql
    sum by (outcome) (increase(vg_user_account_upserts_total[5m]))
    ```

10. New-account currency seed source (5m). timeseries, unit `short`,
    legend `{{source}}`.

    ```promql
    sum by (source) (increase(vg_user_currency_seeds_total[5m]))
    ```

11. Account deletions by outcome (5m). timeseries, unit `short`, legend
    `{{outcome}}`.

    ```promql
    sum by (outcome) (increase(vg_user_account_deletes_total[5m]))
    ```

PostgreSQL:

12. PG pool connections. timeseries, unit `short`,
    legends `in pool` / `idle` / `max`.

    ```promql
    vg_pgkit_pool_connections{service_name="user"}
    vg_pgkit_pool_connections_idle{service_name="user"}
    vg_pgkit_pool_connections_max{service_name="user"}
    ```

13. PG pool mean acquire wait. timeseries, unit `s`.

    ```promql
    rate(vg_pgkit_pool_acquire_wait_seconds_total{service_name="user"}[5m]) / rate(vg_pgkit_pool_acquires_total{service_name="user"}[5m])
    ```

14. PG pool empty acquires. timeseries, unit `short`.

    ```promql
    increase(vg_pgkit_pool_empty_acquires_total{service_name="user"}[5m])
    ```

15. PG server connections vs max. timeseries, unit
    `short`, legends `connections` / `max` (exporter side; same names
    the Datastores dashboard proves).

    ```promql
    sum(pg_stat_activity_count{service="user-pg"})
    max(pg_settings_max_connections{service="user-pg"})
    ```

16. PG transactions. timeseries, unit `ops`, legends `commit` /
    `rollback`.

    ```promql
    sum(rate(pg_stat_database_xact_commit{service="user-pg",datname!~"template.*"}[$__rate_interval]))
    sum(rate(pg_stat_database_xact_rollback{service="user-pg",datname!~"template.*"}[$__rate_interval]))
    ```

Runtime:

17. Goroutines. timeseries, unit `short`, legend `goroutines`.

    ```promql
    go_goroutine_count{service_name="user"}
    ```

18. Heap used. timeseries, unit `bytes`, legend `heap`.

    ```promql
    go_memory_used_bytes{service_name="user"}
    ```

Pods (query shapes match pod-details.json; the `container="user"`
selector scopes to the app container and keeps user-pg and the init
container out):

19. CPU by pod. timeseries, unit `short`, legend `{{pod}}`.

    ```promql
    sum by (pod) (rate(container_cpu_usage_seconds_total{namespace="vgkeep", container="user"}[$__rate_interval]))
    ```

20. Working-set memory by pod. timeseries, unit `bytes`, legend
    `{{pod}}` (limit is 128Mi; read this panel against it).

    ```promql
    sum by (pod) (container_memory_working_set_bytes{namespace="vgkeep", container="user"})
    ```

21. Restarts and OOM kills by pod (15m). timeseries, unit `short`, legends
    `restarts {{pod}}` / `oom {{pod}}`; `container="user"` keeps user-pg
    out, matching the panels above.

    ```promql
    sum by (pod) (increase(kube_pod_container_status_restarts_total{namespace="vgkeep", container="user"}[15m]))
    sum by (pod) (kube_pod_container_status_last_terminated_reason{reason="OOMKilled", namespace="vgkeep", container="user"})
    ```

Logs:

22. Recent error and warn logs. logs panel, Loki datasource.

    ```logql
    {service_name="user"} | severity_text=~"ERROR|WARN"
    ```

## Failure modes and triage

### 1. Logins fail at the upsert leg

Symptom: first-time sign-ins fail; auth logs upsert errors. Only a
first-seen identity runs the upsert write, so a read-only or
disk-full Postgres fails those sign-ins while returning logins,
refreshes, and profile reads (`GET /users/{id}`) stay green and the
whole-service 5xx ratio can stay under the service-wide alert
threshold. Confirm on "4xx and 5xx by route and
status" with

```promql
sum(rate(http_server_request_duration_seconds_count{service_name="user", http_route="POST /internal/users/upsert", http_response_status_code=~"5.."}[5m]))
```

and in "Recent error and warn logs" by `handler error` lines with `op=upsert`.
The vg-user-upsert-5xx rule pages when 5xx exceed 20 percent of
upsert requests:

```promql
sum(rate(http_server_request_duration_seconds_count{service_name="user", http_route="POST /internal/users/upsert", http_response_status_code=~"5.."}[5m])) / sum(rate(http_server_request_duration_seconds_count{service_name="user", http_route="POST /internal/users/upsert"}[5m]))
```

Then check user-pg: `kubectl -n vgkeep exec statefulset/user-pg
-- psql -U user -d user -c "SHOW transaction_read_only;"` and disk on
its PVC.
Broader 5xx triage:
[stack.md](stack.md#1-service-5xx-ratio-above-5-percent).

### 2. Every route answers 401

"4xx and 5xx by route and status" shows 401 across all routes with
normal rates. Causes in order of likelihood: auth is down (JWKS
unreachable; the validator
starts empty and refetches on unknown kid at most every 30s), or a
signing-key rotation outpaced the refetch window. Check the auth pod,
then `curl -s http://localhost:8082/.well-known/jwks.json` (auth's dev
port-forward). Not a user-service defect; readiness stays green by
design so the pod will not restart its way out.

### 3. PG pool contention

p95 climbs on all routes together on "Latency by route (p95/p99)"
while user-pg looks idle. "PG pool mean acquire wait" and "PG pool
empty acquires" confirm it: the wait rising and

```promql
rate(vg_pgkit_pool_empty_acquires_total{service_name="user"}[5m]) / rate(vg_pgkit_pool_acquires_total{service_name="user"}[5m])
```

above roughly 0.25 sustained means callers queue behind a drained
pool. "PG pool connections" shows the ceiling being
hit. Either traffic outgrew the default pool max (raise it with an
explicit `pool_max_conns` in the chart's `DATABASE_URL`, watching the
server-side budget on "PG server connections vs max") or a query
got slow (check otelpgx spans in
Jaeger). Server-side saturation:
[stack.md](stack.md#6-postgres-connections-above-80-percent-of-max);
latency objective:
[stack.md](stack.md#2-service-p99-latency-above-500ms).

### 4. user-pg down or restarting

`/readyz` fails (it pings the pool), the pod leaves endpoints, auth
logins and bff `/api/me` return 5xx until pg is back. On vg-user,
"4xx and 5xx by route and status" shows `GET /readyz` answering 503
(the kubelet probes are instrumented like every route) while
bearer-route traffic on "Request rate by route" falls to zero once the
pod leaves endpoints. Confirm with
`kubectl -n vgkeep get pods` (user-pg not ready, user pod Running
but not Ready) and `curl -s localhost:8081/readyz` returning a
`not_ready` problem. No manual action on recovery: the pool
re-establishes on demand and readiness flips back. A deleted user-pg
PVC is account and role data loss; in dev the fixture admin grant must
then be re-run.

### 5. An admin grant did not take effect

Not an outage. Roles land in JWTs only at the next login or refresh,
so a fresh grant is invisible to an existing access token. Verify the
row exists (see Admin levers inspection query), then have the user
refresh or re-login. `GET /users/{id}` (Bruno `get-self`) shows the
live roles straight from the database.

### 6. Every new account seeds USD

"New-account currency seed source (5m)" shows `source=fallback` at
100 percent while signups continue. Either auth stopped forwarding
Accept-Language (its `bestLanguageTag` parse yields empty) or the
region map no longer covers what users
send. `account created` log lines carry `currency_source` per account.
Existing accounts are untouched either way; the seed applies only at
creation.

### 7. Restart churn or OOM kills

"Restarts and OOM kills by pod (15m)", and the platform-wide rule already
covers it: [stack.md](stack.md#4-pod-restart-churn-or-oom-kill). The
app limit is 128Mi with no CPU limit; check "Working-set memory by pod"
against the limit before raising it.

### 8. Dashboard blank, service healthy

Requests succeed via Bruno but every vg-user panel is empty. Either
`OTEL_EXPORTER_OTLP_ENDPOINT` is empty (export disabled by
configuration; check the pod env) or the collector pipeline is
dropping data:
[stack.md](stack.md#telemetry-pipeline-operations) walks the pipeline
end to end, the Loki leg included, so lagging or vanished logs follow
the same trail.

## Admin levers

This service exposes no admin HTTP endpoints; roles are data on
purpose, so every lever is psql-level and idempotent.

Grant admin (the documented lever; roles reach the JWT at next login
or refresh):

```bash
kubectl -n vgkeep exec statefulset/user-pg -- \
  psql -U user -d user -c \
  "INSERT INTO user_roles (user_id, role) \
   SELECT id, 'admin' FROM users WHERE email = 'someone@example.com' \
   ON CONFLICT DO NOTHING;"
```

For the dev fixture specifically, `task grant-fixture-admin` runs a dev
login (so the row exists) followed by exactly this insert for
`admin@example.com`; `task e2e` depends on it.

Revoke admin (same propagation rule):

```bash
kubectl -n vgkeep exec statefulset/user-pg -- \
  psql -U user -d user -c \
  "DELETE FROM user_roles WHERE role = 'admin' \
   AND user_id = (SELECT id FROM users WHERE email = 'someone@example.com');"
```

Inspect a user's roles:

```bash
kubectl -n vgkeep exec statefulset/user-pg -- \
  psql -U user -d user -c \
  "SELECT u.email, r.role FROM users u \
   LEFT JOIN user_roles r ON r.user_id = u.id \
   WHERE u.email = 'someone@example.com';"
```

Re-run migrations (safe anytime; no-change is success):

```bash
task user:db:migrate
```

## Capacity and rollout

One replica, requests 50m CPU / 64Mi, limit 128Mi memory, no CPU
limit. user-pg: one replica, 50m / 128Mi, limit 256Mi, 1Gi PVC. Both
PDBs set `minAvailable: 1`, which with single replicas means a
voluntary drain blocks instead of silently dropping the only copy;
scale first if a node must be emptied.

Probes: liveness `GET /healthz` and readiness `GET /readyz` at kubelet
defaults (10s period, 3 failures to act); user-pg readiness is
`pg_isready` every 5s.

A rollout runs in this order: the new pod's `migrate` init container
applies migrations against the live database (advisory-lock
serialized), the app container starts, readiness gates traffic until
the pg ping succeeds, then the old pod gets SIGTERM and 10 seconds of
graceful drain before force-close. The old code serves against the new
schema for that window, so migrations stay backward-compatible for one
release. A user-pg restart mid-flight behaves like failure mode 4:
readiness drops, callers see errors, everything reconverges without
intervention when Postgres returns.
