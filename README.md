# Gelato

Gelato is a self-hosted Git server forked from [Charm_](https://charm.sh/) [Soft Serve](https://github.com/charmbracelet/soft-serve). It keeps Soft Serve's Git-over-SSH, Git daemon, HTTP, LFS, repository browsing, mirroring, and hook behavior, and adds:

- OpenBao-signed SSH certificate authentication
- principal-driven authorization
- NATS admin commands
- NATS repository operation events
- optional push-on-update back to imported repository remotes
- Go and TypeScript packages for strongly typed NATS messages

## Quick Start

```bash
docker compose up --build
```

The demo stack starts:

- Gelato on SSH `localhost:23231`, HTTP `localhost:23232`, stats `localhost:23233`, and Git daemon `localhost:9418`
- NATS on `localhost:4222`
- OpenBao dev mode on `localhost:8200`
- an OpenBao setup job that enables the SSH secrets engine and creates a `gelato` signing role

## Configuration

Gelato accepts `GELATO_` environment variables. The upstream `SOFT_SERVE_` variables are still accepted for compatibility.

Important settings:

```yaml
openbao:
  enabled: true
  public_key_url: "https://openbao.example/v1/ssh/public_key"
  allow_insecure_http: false
  poll_interval: "1m"
  request_timeout: "5s"

nats:
  enabled: true
  url: "nats://nats:4222"
  subject_prefix: "gelato"
  admin_queue: "gelato-admin"
  request_max_skew: "5m"

remote_push:
  enabled: true
  # The longest a remote push may take, waiting for a running mirror sync of
  # the repository included.
  timeout: "5m"

remote_fetch:
  # The longest an import, or a mirror sync of one repository, may take, Git
  # LFS objects included. The default is 10 minutes.
  timeout: "10m"

lfs:
  # The largest Git LFS object, in bytes, an upload over HTTP or SSH may
  # store. The default is 1073741824 (1 GiB); with the postgres driver it can
  # be at most 2147483647. Imports and mirror syncs are not limited by it.
  max_object_bytes: 1073741824

ssh:
  # How the server's ssh client checks host keys of ssh remotes it imports
  # from, syncs or pushes to: "accept-new" (default) records a host key on
  # first contact and refuses a changed one; "yes" accepts only hosts already
  # in <data_path>/ssh/known_hosts. The system-wide known_hosts files are
  # not read.
  client_strict_host_key_checking: "accept-new"
  # The ssh hosts repositories may be imported from, mirrored from or pushed
  # to: hostnames, IP addresses or CIDR ranges, each with an optional port.
  # "git.internal.example" allows remotes naming that host on any port;
  # "10.0.0.0/8:2222" allows only remotes written as an address in 10.0.0.0/8
  # on port 2222, such as ssh://git@10.1.2.3:2222/repo.git, and no hostname.
  # When empty, only server admins may use ssh remotes.
  client_allowed_hosts:
    - "git.internal.example"
    - "10.0.0.0/8:2222"
```

When `openbao.enabled` is true, plain SSH public keys and keyboard-interactive login are rejected. SSH user certificates signed by the cached OpenBao CA are required.
The OpenBao public key URL must use HTTPS unless `allow_insecure_http` is explicitly enabled for a local demo or trusted private network.

Gelato refuses DSA (`ssh-dss`) keys. When loading an account with an unreadable stored key, Gelato skips the key and logs the username and key ID so that supported keys and access tokens can still be used. An administrator can remove the stored key with `user remove-pubkey USERNAME --id KEY_ID`, using the values from the warning.

## Remotes

Imports (`repo import` and NATS `repo.create` with a `remote`), scheduled mirror syncs and remote pushes reach other Git servers. Gelato checks each remote before git connects to it:

- `http`, `https` and `git` remotes must resolve to public addresses. Loopback, private, shared, link-local (including cloud metadata) and reserved addresses are refused for every user, server admins included, as are IPv6 addresses that carry an IPv4 address (6to4, NAT64, Teredo, IPv4-translated, IPv4-compatible) and deprecated site-local IPv6 addresses. Git does not follow HTTP redirects for these remotes, so name a moved repository by its new URL, and it connects to the address that was checked. An `http` or `https` remote is refused while git's configuration on the server holds an `http.<url>.followRedirects` setting other than `false`, or an `http.curloptResolve` or `http.<url>.curloptResolve` setting, which would take the place of the checked address.
- Connecting to the checked address holds only when the server reaches remotes directly. With an HTTP proxy (`http_proxy`, `https_proxy` or `all_proxy` in the server's environment, or git's `http.proxy` or `http.<url>.proxy`), the proxy looks the name up again and connects wherever it resolves. If the server must use a proxy, have the proxy refuse loopback, private, shared and link-local addresses.
- `ssh` remotes, including scp-style `user@host:path`, are reached with the server's client key. When `ssh.client_allowed_hosts` is set, they must match one of its entries, for everyone: a hostname entry matches remotes that name that host as written, letter case aside (a trailing dot counts: `git.example.com.` and `git.example.com` are different entries, since the resolver looks up a name ending in a dot without its search domains), and an address or network entry matches only remotes written as an IP address inside it, never a hostname, since nothing is looked up. When it is empty, only server admins may use them. Set `ssh.client_allowed_hosts` to use an ssh host inside your network.
- `file://`, `ext::` and local paths are refused, and so is a remote whose host part reads two ways: percent-encoding, `?` or `#` in the host part of a URL, a user in a `git://` URL, or brackets after an `@` anywhere but around the host.
- An LFS endpoint given with `--lfs-endpoint` or `lfsEndpoint` must be `http` or `https`, and is checked the same way.
- URL rewrites are not followed: an import, mirror sync, remote push or LFS fetch is refused when a `url.<base>.insteadOf` or `url.<base>.pushInsteadOf` rule in the repository's, the server user's global or the system git configuration would rewrite a URL it uses. A rule with an empty prefix rewrites every URL, as in git. The refusal does not repeat the URL.
- An import reads git's rewrite rules and redirect settings inside the new repository, as its clone does, so includes conditional on the repository's path or its remote's URL (`includeIf "gitdir:..."`, `includeIf "hasconfig:remote.*.url:..."`) and the configuration of `init.templateDir` are checked too. The clone creates a remote named by `clone.defaultRemoteName` (`origin` by default), and the import is refused while git's configuration has settings of its own for that remote, such as a `remote.origin.url` in the global configuration, which the clone would use.

An import fetches Git LFS objects only when it asks for them (`--lfs` or `--lfs-endpoint`, `lfs` or `lfsEndpoint` over NATS) and `lfs.enabled` is true. Only `http` and `https` endpoints can be fetched from. `--lfs` (`lfs`) derives the endpoint from the remote: the one under an `http` or `https` remote, or the `https` one for a `git://` remote. It cannot derive one from an `ssh` remote, so `--lfs` with an `ssh` remote is refused before cloning. An endpoint given with `--lfs-endpoint` (`lfsEndpoint`) is used in place of one derived from the remote; it must itself be `http` or `https`, and works with any remote, `ssh` included. The import fetches every object the repository points to, and fails, leaving no repository, LFS objects or LFS records behind, unless the LFS server returns each one once. With LFS off, the endpoint is recorded; for a mirror, a later sync fetches the objects once LFS is on, while a plain import does not fetch them later. A mirror sync fetches only the objects that are not stored yet. An object is stored and recorded only if it is one that was asked for and its content matches its ID; a stored file with no record, a stored file whose size differs from its record, and a record whose size differs from the pointer's all count as missing, and the object is fetched again.

A mirror sync fetches from the mirror's remotes, leaving out those whose `remote.<name>.skipDefaultUpdate` or `remote.<name>.skipFetchAll` is true, as git's remote update does. It names each remote on the git command line, so git fetches from those remotes only, and it is skipped while a `remotes.<group>` setting has the name of one of them. Each remote is fetched in turn, and git removes the refs that are gone from a remote (`--prune`, judged by what the remote advertised to that same fetch) in two cases. A mirror reproduces its source: when the repository's only remote has the mirror refspec `+refs/*:refs/*`, as a `--mirror` import sets it up, every ref the source no longer has is removed, tags included, and so is any ref that exists only in the mirror, such as one pushed to it (Gelato does not refuse pushes to a mirror). Any other remote is pruned only when nothing else writes its refs: tag pruning (`remote.<name>.pruneTags`, or else `fetch.pruneTags`) is off for it, every destination of its fetch refspecs lies under `refs/remotes/<name>/`, and no other remote's destination, as git reads it, and no symbolic ref from outside can reach there. Every other remote, a mirror remote beside another remote included, is fetched without pruning, so refs deleted at it stay in the repository until they are removed by hand. Syncs of one repository do not overlap: while one fetches, the next is skipped, and a remote push of the repository waits for the fetch to end; while a remote push runs, a sync of the repository is skipped. A sync's LFS objects are fetched after this, so a push can run while they are fetched. On Linux, macOS and the BSDs this holds between the server and the update hook's push worker, which runs in a process of its own; elsewhere it holds only within the server, so a push does not wait for a sync. A mirror sync checks those remotes again, and a remote push checks the remote it pushes to, with the repository owner's current access: a mirror owned by a user who is not a server admin syncs from an ssh remote only when `ssh.client_allowed_hosts` lists it. A repository with no owning user, created by a user signed in with a certificate, is treated as a server admin's: with no `ssh.client_allowed_hosts`, it may sync from and push to any ssh host, as a server admin's repository may. Its remote was checked with the importer's access when it was imported. A refused sync or push is skipped and logged.

These checks need git 2.37 or newer on the server, the first release that can pin a checked address for HTTP. With an older git, or one whose version cannot be read, imports answer `imports are disabled on this server`, and mirror syncs and remote pushes do not run; the server logs why at startup.

Imports, mirror syncs and remote pushes have a time limit, so a remote that accepts the connection and then stops answering cannot hold them. An import stops after `remote_fetch.timeout` (10 minutes by default), counted from before it checks the remote and the LFS endpoint, which looks their hostnames up, through the clone and any LFS fetch. It then answers `import timed out after <limit>`, over SSH and over NATS; nothing of it is left behind, so the name can be used again. While an import runs, the repository it creates cannot be deleted or renamed (`repository is being imported`), and no other repository can take its name. Raise the limit to import large repositories. Each server handles NATS admin commands one at a time, so a long import delays the commands after it by up to the limit. A mirror sync of one repository, from checking its remotes to fetching its LFS objects, stops after `remote_fetch.timeout` too, and is logged as stopped; refs already fetched from an earlier remote stay, and the next scheduled sync tries again. A remote push, from checking its remote through the wait for a running mirror sync to the push itself, stops after `remote_push.timeout`. At the limit Gelato stops git and the ssh or HTTP helper processes git started; on Windows it stops git alone, and closes git's output within 5 seconds even if a helper is still running.

## Certificate Principals

Gelato treats the OpenBao-signed SSH certificate as the identity token. The certificate `ValidPrincipals` field drives authorization.

Gelato refuses SSH certificates with an empty principal list because login requires an explicit principal. It also refuses unsupported critical options such as `source-address`, even with an unrestricted range, because Gelato cannot enforce them.

Supported principals:

- `admin`, `role:admin`, `team:admin`, `access-level:admin`, or `access-level:admin-access`: full server and repository administration, matched ignoring case
- `access-level:read` or `access-level:read-only`: read access
- `access-level:write`, `access-level:rw`, or `access-level:read-write`: read/write access
- `repo:<repository>:read`, `repo:<repository>:write`, or `repo:<repository>:admin`: repository-specific access
- `repo:<repository>:none` or `repo:<repository>:no-access`: sets aside global read and write grants for that repository. Server administrator principals still apply.
- `user:<name>`, `username:<name>`, or `email:<name>`: display/logging identity

Gelato applies the first matching row for the requested repository. Principal order does not matter.

| Certificate principals | Access level |
| --- | --- |
| A server administrator principal | Admin, including when the certificate lists `none` for the repository |
| A `none` grant for this repository and one or more access grants for the same repository | The highest access level granted for this repository |
| A `none` grant for this repository with no other grants for it | No access |
| Other combinations | The highest global or matching repository access level, or no access if there are no applicable grants |

Use the stored repository path in repository principals, without the transport's trailing `.git`. Gelato compares names ignoring case. For `none` and `no-access`, it also accepts a trailing `.git`, extra slashes, and surrounding spaces in the repository portion. A narrower repository grant leaves a higher global grant in effect unless the certificate also lists `none` for that repository.

Certificate identities have no access when no principal grants it. On public repositories, a signed-in database account without a collaborator entry gets read-only access regardless of `anon-access`. Gelato uses a collaborator's assigned level on both public and private repositories. Server administrators and repository owners have admin access.

On a public repository, an explicit collaborator level or certificate restriction below `anon-access` limits the account or certificate. The same person can still use any anonymous Git access the server allows. Anonymous Git over HTTP and the Git daemon requires `allow-keyless`. When `openbao.enabled` is false (the default), SSH gives `anon-access` to a key that belongs to no account. SSH also gives that level to a connection without a key when `allow-keyless` is on. By default, `allow-keyless` is on and `anon-access` is read-only. Make the repository private to restrict anonymous access to that repository, or lower `anon-access` to change anonymous access across the server.

`anon-access` grants anonymous callers Git access and read-only repository commands, never changes: clone and fetch over SSH, HTTP and the Git daemon, push over SSH and HTTP from `read-write` up, and the SSH repository commands that only read, such as `repo info` or `repo branch list`. Whatever its value, an anonymous caller cannot create a repository, change one or its settings by command, or manage its webhooks. Commands such as `repo create`, `repo delete`, `repo rename`, `repo private REPOSITORY true` and `repo collab add` need an account, a certificate identity or a configured admin key.

A key listed in `initial_admin_keys` makes its holder a server administrator, with admin access for every repository command. This holds whatever account the key belongs to, and also when it belongs to none, such as a key added to the configuration after the first start. A repository created or imported with a key that belongs to no account has no owner.

Traditional user, public key, JWT, and token SSH management commands are hidden when OpenBao auth is enabled.

## NATS Admin

Gelato subscribes to:

```text
gelato.admin.repo.*
```

Send each command to the subject of its action. Gelato refuses a command whose signed `action` is not the subject's, so NATS subject permissions can limit which actions a client may run.

Supported action subjects:

```text
gelato.admin.repo.create
gelato.admin.repo.rename
gelato.admin.repo.branch
gelato.admin.repo.tag
```

Every request must be a MessagePack `AdminEnvelope` with the NATS header:

```text
Content-Type: application/vnd.msgpack
```

Envelope:

```json
{
  "payload": "<raw JSON bytes>",
  "signature": {
    "format": "ssh-ed25519",
    "blob": "<signature bytes>"
  },
  "certificate": "<OpenBao-signed SSH public certificate in authorized_keys format>"
}
```

Gelato verifies that:

1. the certificate is signed by the cached OpenBao CA
2. the JSON payload includes a unique `requestId`
3. the JSON payload timestamp is inside `nats.request_max_skew`
4. the `requestId` has not already been used inside the skew window
5. the signature verifies against the certified public key
6. the certificate principals include admin access
7. the subject is that of the payload's `action`

The signed JSON payload contains `requestId`, `action`, `timestamp`, and action-specific fields. The signature covers exactly the UTF-8 bytes of that JSON payload; the outer NATS envelope is MessagePack.

Create repository:

```json
{
  "requestId": "01JY5JH7P3J6B6G9S0M4J9FJ9V",
  "action": "repo.create",
  "timestamp": "2026-06-19T00:00:00Z",
  "repository": "platform/api",
  "projectName": "Platform API",
  "remote": "git@github.com:wyrd-company/platform-api.git",
  "mirror": true
}
```

When `remote` is present, create is functionally an import. `mirror` imports as a mirror. Git LFS objects are fetched only when the request sets `lfs` or `lfsEndpoint` and LFS is enabled, and only from `http` or `https` endpoints. An import that fails while it runs (setting up or cloning the repository, recording it, or fetching its LFS objects) responds with the fixed error `import failed`, with the cause in the server log. A request refused before the import runs gets its own error, such as unauthorized, a refused remote or LFS endpoint, imports disabled, or repository already exists.

Rename repository:

```json
{
  "requestId": "01JY5JHAP7CN7R71MZ21R2CH4A",
  "action": "repo.rename",
  "timestamp": "2026-06-19T00:00:00Z",
  "repository": "platform/api",
  "newName": "platform/service-api"
}
```

Branch operations:

```json
{
  "requestId": "01JY5JHC9VDB70AFRDVKTTJQ36",
  "action": "repo.branch",
  "timestamp": "2026-06-19T00:00:00Z",
  "repository": "platform/api",
  "operation": "create",
  "branch": "main",
  "fromRef": "HEAD"
}
```

`operation` may be `list`, `default`, `create`, `delete`, `remove`, or `rm`.

Tag operations:

```json
{
  "requestId": "01JY5JHF0YA0FHMD3NVTBWN2BG",
  "action": "repo.tag",
  "timestamp": "2026-06-19T00:00:00Z",
  "repository": "platform/api",
  "operation": "create",
  "tag": "1.2.3",
  "ref": "main"
}
```

`operation` may be `list`, `create`, `delete`, `remove`, or `rm`.

## NATS Events

Events are MessagePack `RepositoryEvent` payloads with:

```text
Content-Type: application/vnd.msgpack
```

Each event is published twice:

```text
gelato.events.repo.<repo-path-tokens>.<event-type>
gelato.events.type.<event-type>.<repo-path-tokens>
```

For repository `platform/api` and event `repository.added`:

```text
gelato.events.repo.platform.api.repository.added
gelato.events.type.repository.added.platform.api
```

This allows subscribers to follow a repository nest path:

```text
gelato.events.repo.platform.>
```

or a specific event type:

```text
gelato.events.type.repository.added.>
```

Published event types:

- `repository.added`
- `branch.created`
- `repository.renamed`
- `repository.tagged`
- `repository.remote.pushed`
- `repository.remote.pulled`

## Webhooks

A repository's admins manage its webhooks with `repo webhook`. Each delivery carries the event, the repository and a `sender`: the user whose action caused the event.

- For a database account, `sender.id` and `sender.username` are the account's ID and username.
- For an OpenBao certificate identity, `sender.id` is negative and `sender.username` is the identity's username, taken from its `user:`, `username:` or `email:` principal or its key ID.
- For a caller with no stored user, the holder of a configured admin key that belongs to no account, the sender is empty: `sender.id` is 0 and `sender.username` is empty.

`repository.owner` is empty in the same way for a repository with no owner, such as one a certificate identity created.

## Remote Push On Update

When `remote_push.enabled` is true, Gelato's update hook pushes changed refs back to the first configured Git remote. The remote is checked first, as [Remotes](#remotes) describes.

- mirror repositories use `git push --mirror <remote>`
- non-mirror imported repositories push or delete the updated ref

Successful pushes publish `repository.remote.pushed`. Mirror pulls from the scheduled mirror job publish `repository.remote.pulled`.

## Message Packages

Go package:

```go
import "github.com/wyrd-company/gelato/pkg/messages"
```

TypeScript package:

```bash
npm install @wyrd-company/gelato-messages
```

The TypeScript package exports message types, MessagePack encode/decode helpers, media type constants, and NATS subject helper functions.

## Build And Test

```bash
task check                                  # everything CI runs, with the Go tests in containers
task test                                   # the Go tests in containers and the TypeScript tests
npm ci --prefix packages/gelato-messages
npm test --prefix packages/gelato-messages
docker build -t gelato:local .
```

In this devcontainer, Go commands may need `GOSUMDB=off` if the shared `/go/pkg/sumdb` cache is not writable.

### Run the Go tests in a container

In a shared workspace, never run `go test` on the host. The suites start many Git, SSH and database processes and can exhaust a shared machine's process limit. `task test` and `task check` therefore run the Go tests through `task test:container`, which needs only Docker and Python 3. Hosted CI is a disposable machine: its workflow sets `GELATO_TEST_HOST=1`, which makes `task test` run `go test ./...` there directly, on SQLite. Set it yourself only on a machine you may load that way.

Runner options (`--suite`, `--timeout`, `--pids-limit`) come first, and a second `--` ends them. Everything else goes to `go test` unchanged and in order, so give the packages there. With no `go test` arguments, the packages are `./...`.

```bash
task test:container                                   # both full suites
task test:container -- ./pkg/git                      # one package
task test:container -- ./pkg/git/... -run TestLFS -count=5
task test:container -- --suite postgres -- ./pkg/db/...
task test:container -- --timeout 10m -- -v ./pkg/backend
```

A run does the following:

- Builds two images from [scripts/test-container/Dockerfile](scripts/test-container/Dockerfile) the first time, and again when that file changes: a Go 1.27 image with Git LFS, and PostgreSQL 17.
- Creates a private Docker network and starts PostgreSQL 17 on it with `max_connections=1000` and its data in memory. Nothing is published to the host.
- Runs `go test` in a Go container on that network, first on SQLite and then on PostgreSQL (`GELATO_DB_DRIVER=postgres` and `GELATO_DB_DATA_SOURCE`, which the test fixtures read). The network allows outbound connections, so Go modules download.
- Mounts the repository read-only and runs as your user, so the Go module and build cache it writes, in `~/.cache/gelato-test-container` (set `GELATO_TEST_CACHE` to move it), belongs to you.
- Stops each Go container `--timeout` after it starts (default 30 minutes): the tests get `TERM` then, and `KILL` 10 seconds later, so a suite ends at most 10 seconds after the limit. Building the images and starting PostgreSQL are outside the limit. Use `--timeout` rather than `go test -timeout`, which the runner refuses.
- Caps each container, the Go one and PostgreSQL, at 4096 processes (`--pids-limit`).
- On exit, including a failure, a timeout, Ctrl-C or a `TERM` signal, removes its containers, network and volumes. Everything it creates carries the label `dev.wyrd.gelato.test-container=<run id>`. After a `kill -9`, the first line of output gives the commands that remove a run's resources.

`-count=1` is the default, so results are never cached; an explicit `-count` overrides it. `--suite sqlite` or `--suite postgres` runs one suite. The command exits non-zero when a suite fails, and prints each suite's result at the end.

## Release

Push a semver tag on `main` without a `v` prefix:

```bash
git tag 1.2.3
git push origin 1.2.3
```

The CD workflow publishes:

- container image `ghcr.io/wyrd-company/gelato:<version>`
- `@wyrd-company/gelato-messages` to npmjs
- `@wyrd-company/gelato-messages` to GitHub Packages

## A Love Letter

While this project solves our own needs for Git server hosting, it is a labor of love that deeply appreciates the work it is based off:

- [Charm_ Soft Serve](https://github.com/charmbracelet/soft-serve)
- [OpenBao](https://openbao.org)
- [NATS.io](https://nats.io)
