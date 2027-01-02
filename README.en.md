# Gateway v1.5.52

## v1.5.52

Hourly cleanup keeps configured, running and current versions, 5 historical releases per app by default (set `gateway.VersionRetentionCount` to a positive integer on all nodes, zero selects the default) and required cluster delta bases. Once history is full, unreferenced trees older than the oldest retained release and their package manifests expire, including unused uploads. Orphan chunks have a 24-hour grace period from upload.

## v1.5.51

Requires Go 1.25.0 or newer. golang.org/x/crypto v0.55.0, golang.org/x/net v0.58.0, golang.org/x/sys v0.47.0, golang.org/x/text v0.41.0.


v1.5.50 · DNS rules are cluster-wide and require a listener on each participating node. HTTPS attempts HTTP/3 by default. Uses DNS v1.5.0, Discover v1.5.33 and Service v1.5.70.

With the updated Service, `Listen: ":80,http|:443,https"` attempts HTTP/3 by default. HTTPS survives UDP bind failures and retries on reload. Set `DisableHTTP3: true` under service to disable it. UDP 443 terminates QUIC using the same certificates, Host rules, ACLs, limits and reverse routes. Keep TCP 443 for fallback. Forward UDP at the firewall and load balancer and keep each QUIC connection on its owning node. Matching public and listener ports on the same binding advertise Alt-Svc for five minutes. The UDP binding is unavailable to raw forwarding. HTTP/3 serves origin requests only, excluding forward proxy, CONNECT-UDP and WebSocket tunnels.

Built with Discover v1.5.31. Supports Docker and supervised foreground processes.

In the service graph and list, select a red count to inspect current probe failures, calls and error logs. The latest failed release has a separate history button with its time, nodes and error. It does not count as a live alert. A failed deployment without probe data does not inherit a shared service’s online count. The `canceled` count leaves call health unchanged.

When proxying by application name over HTTP/1.1 or h2c, anonymous requests no longer inherit another user’s cookies. No route changes are required.

## Deployment health checks

Deployments support TCP health checks and still default to HTTP GET /healthz. Choose TCP in the deployment editor or set `healthProtocol: tcp`. Leave `healthURL` empty. Set `healthPort` or publish a port. The first host port is the fallback. The protocol has no instance ID for matching dynamic Discover ports.

Gateway sends the first line. The service returns one of the next two lines. Each `\n` represents a single LF byte.

```text
PING\n
PONG {"v":1,"service":"penreceiver","status":"ok"}\n
PONG {"v":1,"service":"penreceiver","status":"unavailable"}\n
```

The PONG line must fit in 4096 bytes. The minimum response is `PONG\n`. The PONG token must be followed by whitespace or the line ending. Non-JSON payloads and JSON without status pass. An explicit status must be the string `"ok"`. Version and service name are optional and ignored. Rollout probes allow three seconds per attempt. Monitoring and scaling allow two seconds.

The console uses a single api-go/ui navigation bar. Host and node lists scroll independently of their details. Monitoring keeps the time header in place as rows scroll. Select the lightbulb in the toolbar for check details and the legend.

When enabled, log-collector follows the service instance policy with a /healthz check every 60 seconds. Standard alert messages include the event time and UTC offset.

Rolling releases preserve artifact file modification times. Files inherited by a delta retain their base version timestamps.

The visible Services page subscribes to call topology over SSE and falls back to HTTP every five seconds when disconnected. The Services badge opens application alerts and failed call details.

Service discovery uses Discover v1.5.27 and Service v1.5.64.

[中文文档](README.md)

Dynamic HTTP gateway built on `github.com/api-go/service`, with Host drafts, publication and rollback, adaptive HTTPS, quotas, service discovery, monitoring and signed robot alerts.

## Container deployment and node monitoring

The Services workspace manages Docker nodes, applications, artifacts and releases. The service graph includes read-only Discover instances. Monitoring shows node snapshots and history, with configurable thresholds and an optional alert channel.


## Host trash

Deleting a Host now moves its complete record into trash: draft, publication, history, creation time and encrypted credentials are retained with DeletedAt/DeletedBy. Managed routing stops; existing local/legacy fallback behavior remains. Normal Host lists and exports exclude trash. The Hosts toolbar opens trash for restoration or separately confirmed permanent deletion. There is no automatic expiry.

Restore reactivates the previous publication with increasing revision/version, while retaining unpublished draft changes separately. A draft-only Host stays unpublished. Domain conflicts, expired certificates or invalid configuration reject restoration without removing the retained record. IDs in trash cannot be recreated directly. Purge only accepts trashed Hosts; audit history and independent operations backups remain.

API: `Manager.Trash() []DeletedHost`, `Manager.Restore(id, expected, actor) (HostRecord, error)`, `Manager.Purge(id, expected, actor) error`; `Manager.Delete` is now soft deletion. DeletedHost contains Record, DeletedAt and DeletedBy; returned records are redacted. State.Trash shares existing Redis CAS, notifications, reconciliation and local snapshots. Mutations use the retained Record.Revision. GET `/api/trash`, POST `/api/restore`, POST `/api/purge` are session endpoints; corresponding `/api/v1/` endpoints require read, publish and delete permissions respectively, with existing Host scoping. Existing POST delete remains available with its new soft-delete behavior.

Upgrade all cluster writers before using trash; older binaries do not preserve the new persisted field when writing configuration. Downgrade with continued trash writes is unsupported.

## ACL access control

Set `HealthHostID: gateway-probe` in `gateway.yaml` to serve local `GET /healthz` on the published, enabled Host with ID `gateway-probe`. Requests use that Host's domains and pass through its ACL and rate limits before receiving `200 OK`. Use an exact `/healthz` ACL scope to configure access. An empty ID disables the local endpoint. Other Hosts route `/healthz` according to their own rules. Gateway ingress returns `404` for `/_discover/health`.

Reverse and forward policies on a Host each have a DefaultAction (allow if absent). The first matching enabled enforce row wins. Observe rows record matches and continue. Drag or move rows to reorder. New rows suggest the opposite of the default. Publish both policies with the Host draft.

```yaml
DefaultAction: deny
ACL:
  - ID: office
    Enabled: true
    Action: allow
    Conditions:
      - {Source: ip, Operator: cidr, Value: 192.0.2.0/24}
      - {Source: path, Operator: directory, Value: /admin}
      - {Source: method, Operator: equals, Value: GET, AdditionalValues: [HEAD]}
```

Omit either source or destination to match any. All conditions must match, with any one of Value and AdditionalValues accepted per condition. Use ip, ua, header, cookie or session for sources and host, port, proxy, path or method for targets. Operators include equals, prefix, contains, regex, exists, directory for paths and cidr for IPs. Limits are 100 rows, 20 conditions per group and 100 values per condition. An optional boolean Script runs after conditions. False continues, errors deny and TimeoutMS defaults to 10 (1–100). The request includes host, path, method, ip, ua, session, headers and cookies. NewACLWithDefault selects the fallback explicitly. NewACL defaults to allow.

Startup converts Scope/Allow entries in active records, drafts, history, trash and the forward proxy into leading deny rows with Except grants. A matching exception skips just that row, preserving overlapping scopes. Existing action rows retain relative order. Protect the pre-migration backup in the data directory. Offline Redis snapshots are evaluated without writing shared state. Upgrade all instances together. Before downgrade stop writes and restore the prior authoritative configuration including Redis when applicable.

## Session affinity

`Host.AffinityRules []AffinityRule` contains ordered rules with ID, incoming Path (exact or trailing /*), optional Methods and AffinityConfig. The first matching rule applies; existing Host.Affinity remains a legacy fallback. The editor has a separate affinity tab. Each mode includes a one-line scenario hint and a clickable lightbulb with use cases, benefits and costs: off for stateless services, auto for retaining established sessions during expansion, hash for rebuildable state with acceptable membership drift, and manual for explicit business partitions and backup chains. Fixed HTTP(S) targets retain their fixed address.

Modes: off, auto (local mappings with asynchronous replication), hash (Rendezvous), manual (value-to-primary/backup chains). Legacy redis means auto and no longer performs per-request Redis operations. Sources: header/query/cookie with Name, session (Header → Cookie → Query, default sessionid), ip. Missing: balance or reject; no implicit IP fallback. Transform: full, last (ASCII byte, case-sensitive), lastDigit (unsigned decimal input). TTLSeconds: fixed lifetime, default3600, maximum604800, no renewal on hits. Manual Mappings contain Values and ordered Nodes matching discovery addresses; unmatched values and exhausted chains fail with proxy502.

HashStrategy selects direct (default, stateless Rendezvous) or gradual (a shared 4096-shard table, without per-session mappings). Gradual uses local lookup and counters only on the request path. Background updates reuse the affinity Pub/Sub channel, bounded journal and encrypted peer snapshots. Replay cursors carry both an ID and a content fingerprint to detect stream recreation with reused IDs. A five-second Redis lease elects one scheduling master; CAS checks the lease and previous table before atomically storing and publishing a newer version. Versions are internal and require no client cookies or version headers. Business traffic and management requests do not pass through the master.

Gradual publishes approximately one load report per second using a 30-second decaying window. Reports have a ten-second Redis fallback; missing reports and inconsistent discovery views pause voluntary migration. Active bounded tables renew a one-hour Redis TTL and also participate in local checkpoints and peer recovery. Once topology and load reports agree, the coordinator computes and broadcasts the required low-load-first shard allocation in one update, without a migration timer or batch quota. Shard counts are allocated without forcing equal traffic; a stable topology does not continually reshuffle owners. Internal revisions reject stale synchronization data; forwarding only reads the current local table. Discovery, roughly one-second background reporting, and asynchronous propagation still take time. Failed owners use deterministic live fallback. Initial table readiness returns503; an existing ready table keeps forwarding during Redis/master outages. Up to64 active rule/application tables and1024 upstream addresses per table are supported.

Low load does not mean no live session. Gradual migration can move existing sessions and cannot identify new clients by hashing alone; choose auto when live bindings must survive expansion unchanged. NodeID must be unique and cluster protocol/configuration must match. A dead Gateway's retained management heartbeat can temporarily delay migration; simultaneous loss of all copies, Redis and checkpoints cannot restore the original table. Direct hash still needs no shared table.

An established WebSocket tunnel or in-flight HTTP/SSE stream stays on its existing upstream. Subsequent requests multiplexed over the same HTTP/2 connection use the current routing table. Removing the former migration budget settings preserves the previous development build's normalized routing digest, so existing mappings and shard scopes remain addressable; upgrade all cluster instances together to use the new allocation behavior.

Auto selects a deterministic primary and up to two backups locally, stores the first live mapping and immediately forwards. Expansion preserves recorded chains. Conflicting simultaneous first assignments are deliberately not overwritten and may differ across gateways until expiration; this is not strong consistency. Primary recovery uses the original chain order. If all recorded candidates disappear, current-node hashing provides an escape, without guaranteeing that later expansion preserves that emergency choice. Business session data is not replicated.

Proxy requests, including first assignments, never access Redis for affinity. GatewayApp flushes batches roughly every100ms, applies Pub/Sub updates and polls an independent replay cursor roughly every second when idle. Redis6.2+ Stream Prefix:affinity-journal retains at most512 batches of256 entries, trimmed to five minutes using Redis time and expiring after inactivity. It is a bounded incremental journal, not a complete per-session Redis table.

New or lagging nodes obtain encrypted, authenticated paginated snapshots from a ready Gateway management endpoint and replay subsequent increments. Config.AffinityAdvertise overrides the advertised management base URL for NAT/port mapping. Prefix, encryption key and protocol must match, and NodeID must be unique. Auto requests receive503 while initial synchronization is pending. A lone node can only recover its own checkpoint; lost exclusive state cannot be recreated.

Local maps default to one million entries (Config.MaxAffinityEntries), rejecting new sessions at capacity rather than evicting live mappings. AffinityStatus exposes readiness, entries, pending records, conflicts and capacity rejection counts. Private local checkpoints are written approximately every30seconds and on normal Close. There is no cold disk lookup tier. Simultaneous loss of all live copies can lose changes after the last checkpoint. Redis outages allow already-ready nodes to continue local processing and queue changes, but may prevent newcomers from becoming ready.

Direct Manager users call SyncAffinity(ctx) before auto traffic and periodically afterward; GatewayApp manages this lifecycle. Hash mode needs no session table or fixed logical target count; additions move keys only to the added node, removals affect its former keys. Positive-weight nodes participate equally. Discovery convergence still matters. HTTP/2 connection reuse does not guarantee session affinity across multiple connections or upstream calls.

Management Redis defaults to Service.Register. Shared Redis/Prefix with separate persistent DataDir and unique NodeID supports L4 ingress and uploaded certificates; HTTP-01 issuance remains single-node. State/key recovery retains the previously documented first-valid-snapshot policy and requires backups; affinity maps use their independent checkpoints/snapshots/journal.

## Run

```sh
go build -o gateway .
./gateway admin-password
./gateway start
./gateway status
```

The management UI is enabled by default on `0.0.0.0:81`. Startup adds the management port Host (normally `*:81`) with a disabled direct-access blocking ACL. Enable and publish it to block direct connections while preserving the local reverse proxy and authenticated affinity synchronization. Set `Gateway.AdminListen` explicitly when needed; `AdminDisabled: true` disables the management listener. The sole administrator password is configured through the CLI, never command arguments. Host ACLs apply to requests routed through the configured HTTPS Host. Requests directly to port 81 use management authentication and the ACL of a published Host matching the listener destination IP, when configured. No default password is provided.

```yaml
service:
  Listen: "127.0.0.1:8080,http|127.0.0.1:8443,https"
gateway:
  AdminListen: "192.168.1.10:81"
  DataDir: "data/gateway"
  ClientIP:
    Mode: direct
```

## PROXY Protocol

Business listeners accept PROXY Protocol v1/v2. Only TCP peers in ClientIP.TrustedProxies can supply a client address. An empty list ignores both the advertised address and client IP headers. Send the preamble before the TLS handshake. Replace the direct setting above with the following configuration to trust a proxy network.

```yaml
gateway:
  ClientIP:
    TrustedProxies: ["10.20.0.0/24"]
```

Omitting Mode selects trusted mode with a nonempty list. Explicit direct mode always uses the socket peer. A PROXY address takes precedence. UNKNOWN and LOCAL retain the peer address. Without a preamble, trusted peers supply X-Real-IP first and X-Forwarded-For if it is absent or empty. Edge proxies must overwrite or strip incoming X-Real-IP. Existing explicit Header settings still take precedence. ExternalAddress controls host and scheme separately.

Gateway builds independently with Service v1.5.64.

## Management and program access

The UI provides Hosts, certificates, read-only service discovery, monitoring, management logs, API access and settings. A Host can contain multiple domains, proxy/rewrite/redirect/static rules and quotas. Saving a draft does not affect traffic; publication validates and activates it. Concurrent edits use revision checks. Certificate secrets are encrypted using a persistent key, generated automatically unless explicitly configured.

Configuration tests run immediately without an upstream request. The business test tab performs a bounded GET without following redirects or consuming quotas. Only domain, path and User Agent preferences are stored in browser LocalStorage; request credentials are not retained there.

The management listener accepts `Authorization: Bearer <API_KEY>` at `/api/v1/`. Scoped keys can manage authorized Hosts and use `read` to query monitor status, history and matrix data. A key with `admin` permission and a wildcard Host scope can call all dashboard operations, including certificate and ACME management, alert channels, diagnostics, audit events, discovery, exports and key rotation. Bootstrap the first admin key from the dashboard. Permissions and Host scope can be updated in place. The write permission groups draft and publish. Admins can copy stored tokens. See the [integration guide](core/web/api-guide.txt) for routes and request bodies. Browser sessions use Cookie and CSRF authentication.

## Discovery, monitoring and alerts

Gateway acts as a discovery client and removes its own service registration. The registry page lists native registered services and their addresses, weights and heartbeat status. Protocol labels describe Gateway's configured calling protocol because native registration does not advertise a protocol.

Published, enabled proxy Hosts are monitored automatically at startup and every 60 seconds by default. Without an explicit target, all Host domains are checked; a failed domain fails the round. The admin UI pre-fills new Hosts with `GET /healthz` and requires HTTP 200. When saving a new Host with the default proxy monitor, the editor probes `/healthz` first and saves `/` only if every upstream response is 404 and the root probe succeeds for every target. API callers can explicitly set `monitor.path: /healthz` and `monitor.expectedStatus: 200`. Legacy omitted settings probe `/` and accept HTTP 2xx/3xx. Probes do not follow redirects. An explicit expected status, response substring or low-code predicate can further constrain success. Request headers are encrypted. Monitoring samples upstream availability rather than proving public ingress TLS or every replica healthy.

Use **Test monitoring** in the Host editor to probe the current form settings. For the default `/healthz` routed through a proxy without custom monitor headers, an upstream HTTP 404 from every checked domain triggers one extra test of `/`. Both results are shown. If the root test passes, **Use /** fills the form with `/` and accepts 2xx/3xx. Publish to activate it. Scheduled checks use the published path and treat a missing or failing health endpoint as a failed check.

The matrix shows the last 24 hourly periods or 30 daily periods. Each cell follows the latest check in its period: green mean latency after success, red successful/total checks after failure. Five dots below the number show that period's last five results, oldest to newest, within the existing cell height. Missing results leave blank space; mixed legacy periods without a known latest result stay gray. Hover text includes period totals and failures. Period details show checks, average latency, failures and one representative response: the latest failure takes priority, otherwise the latest success is retained. Response bodies are capped at 4096 bytes. Missing legacy counts and outputs are marked explicitly. Hosts and monitoring share creation order; older timestamps are inferred from retained history.

Each Host uses one Redis Hash, `<Prefix>:monitor:<HostID>`, with at most 30 daily fields, 24 hourly fields and 10 recent slots for failure streaks and alert delivery state. Daily/hourly values contain total latency, checks, sticky failure reason, failure count, a legacy-count marker, representative output and up to five recent boolean results. Recovery changes the cell status while retaining past failure counts and the representative failed response. Hashes expire 30 days after their last update; old buckets are pruned incrementally. Standalone mode uses the same bounded structure in DataDir and retains recent checks in write order while preserving their probe timestamps. Native application date logs default to 30 days of retention; unrelated files are preserved.

Alert channels support DingTalk, WeCom and Feishu robot Webhooks, with native DingTalk/Feishu signatures. Configure Host scope (all by default, including future Hosts), consecutive failure threshold (default3), enablement, repeat reminders and quiet hours in channel dialogs. Selected scope with no HostIDs sends to no Hosts. Alerts consume the same samples shown by monitoring; there is no separate alarm sampling interval. Host monitoring defaults to60seconds. Changing channels, thresholds or cadence preserves the streak, including during upgrade; an eligible existing fault is handled on the next check. Actual probe changes start a new streak and recent-dot series while retaining period totals. Lease contention retries on the next scheduler tick. Deprecated MonitorConfig.ChannelIDs/FailureThreshold no longer select channels or thresholds; AlertChannel.HostMode/HostIDs/FailureThreshold control them. Advanced `(event, http)` functions control HTTP requests, signing and payloads directly; the UI supplies a DingTalk example. See the [low-code guide](core/web/lowcode-guide.txt). Scripts are trusted administrator code, not an OS sandbox. Delivery records cannot guarantee exactly-once external delivery across process or storage failures. Real robot delivery requires environment-specific verification; automated signing and receipt checks use local receivers.

Back up DataDir and Redis state together with their persistent encryption keys. Redacted configuration exports are not complete credential backups.

## Go API

The reusable package is `github.com/api-go/gateway/core`; the module root remains the CLI.

| API | Purpose |
| --- | --- |
| `Config`, `GatewayConf`, `Run`, `NewGatewayApp` | Application configuration and lifecycle |
| `GatewayApp.Start`, `Stop`, `Reload`, `Status`, `Manager`, `AdminAddr` | Service lifecycle and embedded access |
| `NewManager`, `Manager.Close`, `Handler`, `AdminHandler` | Embed business and management handlers |
| `Manager.SaveDraft`, `Publish`, `Rollback`, `Delete` | Revision-checked Host changes |
| `Manager.Hosts`, `Events`, `Nodes`, `Services`, `Settings`, `Reconcile` | Redacted state, runtime information and reconciliation |
| `Manager.SyncAffinity`, `AffinityStatus` | Synchronize embedded affinity state and inspect readiness/capacity |
| `AffinityConfig`, `AffinityRule`, `AffinityMapping` | Modes, path/method rules and primary/backup mappings |
| `Manager.Preview`, `CheckHost`, `TestUpstream`, `ValidateHost` | Preview, publication validation and bounded upstream GET |
| `Manager.Certificates`, `SaveCertificate`, `DeleteCertificate`, `SetCertificate`, `CertificateCache` | Encrypted certificate management and legacy compatibility |
| `Manager.ACMESettings`, `SetACMESettings`, `IssueCertificate` | Single-node HTTP-01 configuration and issuance |
| `SetAdminPassword`, `DefaultAdminListen`, `WriteDefaultAdminConfig` | Administrator and initial configuration |
| `NewLimiter`, `Limiter.Evaluate`, `Sweep` | Standalone request quotas |
| `Manager.RegistryServices`, `ReadRegistryServices` | Read-only native registry |
| `Manager.MonitorStatuses`, `MonitorHistory`, `MonitorMatrix` | Current status, bounded recent state and period summaries |
| `Manager.MonitorTick`, `RunMonitorCheck`, `SendAlert` | Context-aware monitoring and alert delivery |
| `PruneGatewayLogs` | Retention cleanup for matching dated application logs |

Public state and result models include `Host`, `HostRecord`, `HostVersion`, `State`, `Event`, `HTTPSConfig`, `LimitRule`, `MatchCondition`, `GroupDimension`, `LimitDecision`, `PreviewInput`, `PreviewResult`, `NodeStatus`, `ServiceStatus`, `CertificateInfo`, `CertificateRecord`, `DomainTLSStatus`, `ACMESettings`, `APIKey`, `MonitorConfig`, `MonitorSample`, `MonitorDomainResult`, `MonitorOutput`, `MonitorBucket`, `MonitorMatrixRow`, `HostMonitorStatus`, `AlertChannel`, `AlertEvent`, `RegisteredService`, `RegistryNode` and `UpstreamTestResult`. `ErrConflict` identifies stale revisions. Raw state can contain internal credential digests/ciphertexts; use redacted management outputs for external consumers.

`GatewayApp` manages monitoring automatically. Embedded `NewManager` users must schedule `MonitorTick` and propagate cancellation themselves. Static/proxy configuration and detailed quota semantics are documented in the [Chinese guide](README.md).

## Validation

```sh
GOWORK=off GATEWAY_REDIS_INTEGRATION=1 go test -v ./...
GOWORK=off go test -bench=. ./...
GOWORK=off GATEWAY_REDIS_INTEGRATION=1 go test -race ./...
```

See [TEST.md](TEST.md) for test coverage, benchmarks and environment limits. Redis tests use isolated prefixes. Browser test fixtures are under `testdata/browser` and are not production runtime dependencies.

- Permanent API keys recognize both the zero instant and legacy timezone-free zero wall-clock after persistence and restart; finite expirations remain enforced across UTC, Asia/Shanghai and America/New_York.

Established WebSocket tunnels and in-flight HTTP/SSE streams are not moved by table updates. Later requests on the same HTTP/2 connection still select from the current table. Shared shards do not guarantee zero session movement; use automatic per-key mappings when that is required, within their TTL, capacity, and failure limits.

## HTTP/2 WebSocket (v1.5.20)

Ingress supports RFC 8441 when the process starts with GODEBUG=http2xconnect=1 (required by Go/x/net). Upstream automatically prefers H2 for WSS, falling back only when ALPN/SETTINGS lack support. Plain WS stays on H1 unless H2C is explicitly configured. No WebSocketProxy.HTTP2 switch is required. HTTP rejections, certificate failures and timeouts do not trigger fallback. Independent Gorilla proxy dialers preserve their H1 network policy. Default proxy clients share H2 pools and bounded capability caches, without a shared cookie jar; Stop cleans idle default pools.

Depends on published HTTP v1.5.19 and Service v1.5.64; standalone checks run with GOWORK=off. TLS measurements and raw results: http/testdata/websocket/20261022-tls-compare.md.

## External addressing / 外部地址（v1.5.22）

Business ingress `Config.ExternalAddress` and management `Config.AdminExternalAddress` are independent HTTP `ExternalAddressPolicy` values. Default behavior (v1.5.22): business ingress uses direct mode and regenerates address headers, including requests with client-provided IDs. The independent AdminHandler defaults to the existing internal Request-ID relay convention, so Gateway HTTPS → HTTP admin self-proxy works with no configuration. Optional CIDR policies can strengthen either entry. Preserve the public request Host for business routing. Each trusted relay must overwrite single-value paired headers rather than append lists.

```yaml
ExternalAddress:
  TrustedProxies: ["192.0.2.10/32"]
AdminExternalAddress:
  TrustedProxies: ["192.0.2.20/32"]
```

The normal Gateway self-proxy needs no management trust configuration. For optional explicit source restrictions choose the actual proxy source, e.g. `127.0.0.1/32` or `::1/128`. The proxy must overwrite X-Forwarded-Host and X-Forwarded-Proto from its trusted ingress state (or use X-Host/X-Scheme). Both groups, when present, must agree. Forwarded alone is unsupported. Invalid trusted metadata returns 400; untrusted forwarding headers cannot alter security decisions.

The independent AdminHandler pins the HTTP result before dispatch. Login and subsequent Cookie-authenticated writes compare Origin structurally with this result; Cookie Secure uses its external HTTPS flag. Origin is never rewritten or invented, no X-Origin or domain bypass is introduced, CSRF tokens remain required on writes. Missing Origin retains existing non-browser compatibility; empty/null, lists, duplicates, credentials and URL paths/queries/fragments are rejected. Actual request TLS is never fabricated. API-key and affinity RPC authentication remain independent of browser addressing.

Gateway self-proxy TLS termination works by default; a separate third-party frontend can use the existing internal relay contract or optionally configure its source. A direct HTTP IP:port management connection remains supported. Recreate Manager to change its management policy; business policy is restored on GatewayApp.Reload from the manager configuration.

Release dependencies: HTTP v1.5.16, Discover v1.5.19 and Service v1.5.50; GOWORK=off without local replacements.

## 默认可用 / Zero-configuration default (v1.5.22)

Controlled Gateway → Service/Discover chains preserve the first external address by the existing Request-ID convention; no per-service trusted-source configuration is required. The public Gateway business boundary defaults to direct and overwrites client address headers regardless of client ID. Its own proxy creates/relays Request-ID, and the independent management handler consumes that context by default for same-origin checks and Secure Cookie. CSRF, Origin preservation and RPC authentication remain intact.

Optional `ExternalAddress.Mode` and `AdminExternalAddress.Mode`: legacy (internal default), direct (always use connection), trusted (require explicit direct-peer addresses). An address list with omitted Mode retains the released explicit-policy behavior. Settings can be left entirely absent for the normal self-proxy topology. Released dependencies need no local replace.

## AES-GCM configuration compatibility

Released dependencies select crypto v1.5.9. Shared Symmetric.Decrypt/DecryptBytes authenticate `12-byte IV || ciphertext || 16-byte tag` first, then try the configured legacy IV. Existing APIs remain unchanged. Prefer EncryptBytesAutoIV for new data and upgrade readers before enabling writers. CBC/SM4 formats are unchanged.

## v1.5.24

已升级服务发现依赖至 Discover v1.5.21、Service v1.5.52、Redis v1.5.22，以获得 Redis 长时间故障后的异步恢复。

### Logs

Gateway enables compact ProxyLog for proxies instead of duplicate RequestLog. Static files and non-proxy ingress results retain request logs. Bounded redacted diagnostics describe failures, including streams failing after status 200, with the original RequestID as TraceID. `gateway log` defaults to -tail 100 -f and supports ranges, explicit files and JSON/raw output; logv formats stdin or restores .gz plus .dict. Retention removes expired data/dictionary pairs while preserving active files and unrelated backups. Log commands do not start gateway services.

### Realtime log integration (2026-11-12)

Released in v1.5.28 with published dependencies and no development replacements. File logs use paired .gz/.dict files; read through logv or embedded commands. Keep both files together; NoCompress retains plaintext.


### Release v1.5.28 — 2026-11-12

Released GitHub dependencies; no local development replacements. Full tests and benchmarks validated with GOWORK=off.

v1.5.29: dependency alignment with safe v1.5.6 / crypto v1.5.11. Development uses explicit local replacements; remove before release. Public API unchanged.

Release v1.5.29: verified with published dependencies and GOWORK=off; all temporary replacements have been removed. Earlier development-validation notes describe historical local checks.

### Deployment artifacts (in development)

Gateway opens the LAN-only h2c peer listener at startup. It defaults to the detected private address and an OS-assigned port. Set `DeploymentListen` to override the address. Deployment artifact APIs use the existing administrator session or the wildcard admin Bearer API under `/api/v1/`.

- `PUT /api/deployment/versions/diff` returns the paths to bundle in the delta ZIP. Send `app`, `tag`, optional `base`, and a complete `files` manifest. Each file lists its `path`, lowercase SHA-256 `digest`, `size`, and optional `executable` flag.
- `PUT /api/deployment/chunks/<sha256>` uploads a ZIP segment. Segments are 5 MiB, with a shorter final segment allowed.
- `PUT /api/deployment/versions` accepts the manifest with ordered `chunks` and reconstructs a complete version. With Redis, submission is asynchronous.
- `GET /api/deployment/versions?app=...&tag=...` reports the complete replicas and readiness. Redis mode requires a strict majority of the members recorded at submission.

Use the deployment page to add Docker nodes and manage applications. Before publishing, record and verify the node fingerprint. The installer prints the fingerprint for nodes initialized during onboarding. The installer link expires after 15 minutes and can be redeemed once. Set `DeploymentInstallURL` when nodes need a specific reachable management origin.

The deployment page supports complete ZIP uploads, and the API supports delta archives. Rollouts deploy one instance at a time and probe its published port directly at `/healthz` by default. A custom path or URL such as `http://{address}/ready` can override the probe. Code packages mount at `/app`, configuration files are published into the application working directory, and logs mount at `/logs`. Applications continue registering themselves through Discover.

### Concurrency-based autoscaling

Set `replicas` for the minimum, `maxReplicas` for the maximum, and `concurrency` for the per-instance target. Each autoscaled application needs a dedicated Discover service name and can run one instance per Docker host. Omit `maxReplicas` for a fixed instance count. Use `cpuMilli` (1000 per logical core) and `memoryMiB` to configure Docker limits and scheduling capacity reservations. Zero leaves a resource unlimited.

Gateway samples concurrent Discover proxy requests every five seconds. A scale-up instance must pass its direct health probe. Scale-down starts after one minute of low load, one instance at a time. Active Gateways acknowledge that they have stopped routing new requests to the draining instance and wait for in-flight requests before the container stops. Missing Gateway samples suspend scale-down. The controller restores the minimum healthy count when eligible hosts can fit the configured quotas. Traffic that bypasses Gateway does not contribute to the concurrency signal. The external load balancer is responsible for removing failed Gateway endpoints.

Docker node capacity defaults to 150% CPU and 100% memory. Node management can override either ratio. The ratios govern scheduling, while Docker enforces the configured container limits. The management form prefills 1000 millicores and 2048 MiB for new apps and loads saved quotas for existing apps. Selecting nodes restricts placement to that pool.

App configuration files accept relative paths. They overlay the artifact directory for code packages or mount individually under the image working directory for image-only applications. Existing configuration mount paths remain available. Managed containers are deployed with the Docker restart policy enabled.

The monitor shows container CPU, memory, throttling, OOM, restarts, and cumulative disk and network I/O. Host-network containers have no isolated network byte counts. Discover traffic shows upstream attempts through Gateway, including retries, with observed concurrency, bucketed P95, and the rate of connection errors or HTTP 5xx.

Managed containers receive api-go/log defaults for daily compressed archives under `/logs/service.log`. The service's `./server log` command reads these archives. Images that do not read the log configuration environment variables retain their own logging behavior.

### Managed application logs

In Application Logs settings, select a registered Docker node to run one collector. Collection is disabled by default. Use an absolute storage path on that node or leave it blank for a named Docker volume. The collector binds the node address on port 18182. Stop the collector before selecting another node. Stopping preserves stored logs. The Gateway Linux executable must support the selected node's architecture.

Redeploy applications built with a compatible api-go/service version to inject the collector URL, write token, and application ID. The log page shows the latest 50 records with search and warning/error filters. Configure application log alerts in Services and select a channel from Monitoring. By default, three consecutive one-minute error windows trigger an alert and two healthy windows resolve it.

Use `gateway import-topology --config=FILE < topology.json` to import display-only relations into the shared Gateway state.

### Node alerts in v1.5.40

Resource warnings, critical alerts and recoveries use the configured node name. If it differs from the original hostname, both appear. Custom channels receive the display name in event.domain and the unchanged node ID in event.hostID. Renaming preserves registration, discovery, deduplication and metric history.

Red badges show active alerts in lists and navigation. Each confirmed node metric counts once until recovery. Counts refresh with operational status. Monitoring and the affected module can both show the same event.

Local development supports a built-in gw-local node and image=process for trusted, foreground ZIP executables. Go parallelism and memory targets are advisory. This mode provides no container isolation.

Use GET /api/v1/deployment/versions?packages=1 to list reusable full ZIP manifests.

URL proxy rules (including private IP targets) omit Discover metadata by default. Enable discoverHeaders only for trusted destinations. Changing the target resets this option. Named services automatically relay metadata.

Automatic affinity advertisement accepts a loopback internal H2C listener with a loopback Redis registry. The admin listener and remote registries remain excluded.

### Managed deployments and socket activation

Local process deployments may use a Discover service name. DeploymentRegistry lets a standalone Gateway subscribe to deployed services while keeping its local management database. For macOS with cgo, scripts/launchd.plist shows how to assign named listeners through SERVICE_LAUNCHD. Replace example paths and match each configured address exactly. A replacement Gateway verifies the process identity and release before adopting managed local processes. Connections beyond the shutdown deadline may close.

Published grants are delivered to compatible Service instances over private Unix sockets. Remote deployments use the existing SSH identity, a pinned host fingerprint, a per-revision mount and curl on the host. Redeploy older instances once to enable delivery. The worker checks published grants every five seconds, retries failed deliveries after ten seconds and refreshes remote instances every minute. CertificateInfo.Fingerprint reports the SHA-256 digest of the leaf DER. Certificate changes can include ifFingerprint alongside the expected revision.

### Remote foreground execution

Pin a single process replica to a verified SSH host. Use a foreground command such as ./server or an executable script with a shebang. Gateway manages local processes. Remote Linux hosts require user systemd with lingering enabled for the docker deployment account, an executable home filesystem, tar, flock and Python 3 for port checks. The registry must be reachable from the host. Runtime data lives in ~/.gateway-process/<app>/work. A failed health check triggers restoration of the previous revision. Fixed ports may briefly interrupt service.

### Per-Host forward proxy

Both proxy editors start with an empty Request source section. Request target includes only the path by default. The reverse default is `/*` and the forward default is empty. Existing `path` and `to` fields are supported, and split `toApp` and `toPath` fields are preserved until the destination changes. Proxy destination identifies the receiving service or address. Reverse path mapping preserves suffix and capture handling. Other path filters only select requests. Leave the forward path empty to include CONNECT.
An HTTPS listener accepts HTTP/1.1 and HTTP/2 proxy requests. A single HTTP/2 connection can carry reverse requests, plain HTTP destinations and multiple independently authorized CONNECT streams. CONNECT carries TCP only. CONNECT-UDP is unsupported.


Publish rules and an optional default proxy on an HTTPS Host. TLS SNI selects the Host. Absolute HTTP requests and CONNECT are recognized automatically. Both reverse and forward rules accept source and target conditions and an optional compiled JavaScript predicate. CONNECT does not expose a URL path. An unmatched forward request without a default target is denied. Place a reverse catch-all `/*` last.

Set `Host.Forward` using `ForwardConfig.Rules` (`[]ForwardRule`) and `DefaultTarget`. Rules support `Path`, `Target`, `Match` and `Disabled`. Both `service.ProxyRule.Match` and `ForwardRule.Match` accept `Conditions`, `Script` and `TimeoutMS`. Gateway removes client-supplied forwarding context. Legacy authentication callbacks no longer run. Requests relying on one return 403 until migrated.

Host ACL and rate rules can cover both directions or only one. Forward access defaults to deny. A service such as `orders:http` or a fixed HTTP(S) proxy handles credentials and returns 407 challenges. Protect inter-host credentials with HTTPS or a grant-protected Discover stream. Use the migration action after moving authentication to the upstream service and upgrading the cluster. Publishing the first enabled Host proxy retires the legacy global proxy.

## v1.5.47

Uses log v1.5.26 with a shared queue and ordered writes per file. Local foreground processes can inherit a listener on fd 3. Signal readiness with byte 1 on fd 4 and wait for byte 1 on fd 5 before accepting. A restart without a retained listener can interrupt traffic. Origin connections to an active gateway listener are blocked and logged.

## v1.5.48

Uses Service v1.5.68 with log and the separate log/collector module at v1.5.27. Existing collection settings remain valid.

## Layer 4 forwarding (v1.5.49)

Use Service v1.5.69 and Discover v1.5.32. Declare only local sockets in `service.Listen`, for example `:80|:443,https|:1080,tcp|:5353,udp`. Manage rules in Layer 4. One cluster rule applies to every declared listener matching its protocol and port, regardless of IP. Use the local port after any load balancer mapping. Missing listeners are skipped. Publishing never opens a socket. Preview counts matching gateways. Inspect local bindings and counters with `GET /api/v1/layer4`. Upgrade all cluster members before publishing.

Use `Manager.ChangeLayer4(Layer4Change, actor)` to write a `Layer4Rule`. `POST /api/v1/layer4` supports `preview`, `draft`, `publish`, `rollback` and `delete`. GET returns `Layer4Record` entries keyed by binding and `Layer4Status` entries grouped by node.

To change a protocol or port, keep the original `key` and send `draftKey` with the preview or draft. A saved draft reserves the new binding without moving live traffic. Publish against the original key and latest `revision`, then use the new key. Rollback restores `Layer4Version.Key` with its rule. Conflicts with another rule or its draft return 409. The revision sequence is shared across gateway configuration. Draft saves advance `revision`, while publish and rollback also set `version`. Other configuration changes can leave gaps in the release history.

Select a fixed endpoint or a Discover app with an optional named port. An absent named port excludes that instance. Scheduling supports round robin and least active connections. A failed TCP dial can try another candidate before data is sent. UDP has no application-level health check. New rules start disabled. The UI suggests `*` to allow all IPv4 and IPv6 sources. Store it alone or enter specific IPs and CIDRs. An empty source list blocks activation. The gateway matches the peer address it sees after any source NAT. Defaults are 1024 sessions per node and rule, 5 seconds to connect and 300 seconds TCP or 60 seconds UDP idle time. UDP preserves datagram boundaries and routes by source endpoint. Target changes drain established flows. ACL changes affect new TCP sessions and subsequent UDP packets. History retains 20 published versions.

For raw HTTP and TLS, set `service.Listen` to `:443,tcp|:80,tcp` and publish `tcp/443` and `tcp/80`. The backend terminates TLS. Each TCP socket has one owner. The management listener stays independent.

Use one target, such as `orders`, `orders:rpc`, `tcp://192.0.2.1:80` or `udp://[2001:db8::1]:53`. Optional source IP affinity uses a stable endpoint ranking. Discover SOCKS5 UDP capabilities enable UDP associations on the chosen TCP instance. Use `socks5://host:port` for a fixed SOCKS5 endpoint. Standard TCP remains transparent to server-first protocols. Clients need access to the returned temporary UDP port. No fixed UDP 1080 listener is required.

## Internal DNS

Manager.ServeDNS handles queries. Pass DNSSettings with the current Revision and the actor to Manager.ChangeDNS. Stale revisions return ErrConflict.

DNS is off by default. Add `:53,dns` to service.Listen on selected nodes for TCP and UDP. Publish ordered cluster policies on the DNS page. Empty access lists allow only loopback. Restrict recursive queries and service addresses to trusted clients.

Rules support static records, the node address (SERVICE_IP or Discover LAN selection), CNAME rewrites, NXDOMAIN blocking, conditional forwarding and Discover. Use numeric upstreams and avoid forwarding loops. Queries try UDP then TCP on truncation. Logging is optional and keeps 200 local entries. With Discover, * as both domain and target resolves registered single labels. Query _http._tcp.orders for the primary SRV port or _metrics._tcp.orders for orders:metrics. Map short names to a gateway Host for ordinary HTTP clients when backend ports vary. Docker DNS addresses and the Service process resolver are opt-in at the next rollout. Hosts entries and application-specific resolvers can take precedence.
