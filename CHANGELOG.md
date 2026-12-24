# Changelog

## 0.3.1

### Features

- Gelato can sign in to NATS with a `.creds` file (user JWT and NKey seed). `nats.creds.file` names the file, and `nats.creds.vault` names an OpenBao or Vault KV version 2 secret that holds its content, read over HTTPS or a Unix socket, with a token from a file or none. Gelato reads the credentials again each time it connects to NATS, so rotating them needs no restart.

## 0.3.0

### Breaking

- Gelato's configuration has one schema, which the file, the environment variables and the new command line flags all follow. An existing configuration still loads, with a warning that names the replacement for each old name. [Update an older configuration](https://wyrd.foo/docs/gelato/update-an-older-configuration/) gives the steps.
  
  **Breaking changes.**
  
  - The file is `config.yml` in the data path, with keys such as `ssh.listen-addr`. Gelato still reads `config.yaml` and keys with underscores, with a warning.
  - A key Gelato does not know stops it. Gelato ignored such a key before.
  - A file named by `GELATO_CONFIG_LOCATION` must exist. Gelato fell back to the file in the data path before.
  - `GELATO_INITIAL_ADMIN_KEYS` or `SOFT_SERVE_INITIAL_ADMIN_KEYS` replaces `initial-admin-keys` in the file. Gelato combined the two before, so put every administrator's key in one of them.
  - A `GELATO_` variable that is set but empty sets a string to the empty string, and is an error for any other type. Gelato ignored it before.
  - A string in the file that looks like a number or a boolean needs quotes: `name: "123"`. Gelato converted it before.
  - A key in the file needs a value. `null`, or nothing after the colon, counted as not set before. Remove or comment out such a key or section.
  - `nats.url` and the `openbao` URLs must be well formed also while NATS and OpenBao are off. The servers in `nats.url` must each name a host, and must all use WebSocket or all not use it.
  - `ssh.public-url`, `git.public-url` and `http.public-url` must each be a URL for that server, such as `ssh://git.example.com`, unless they are empty. Each of `http.cors.allowed-origins` must be an origin such as `https://app.example.com`, with no path or trailing slash, or `*`. Gelato accepted any text before, and gave clients links that did not work.
  - In a file that sets `db.driver` to `postgres`, `db.data-source` must be a PostgreSQL connection string, also when a variable replaces it.
  - Each `listen-addr` must be `host:port`, also while its server is off. An empty one meant a default port before, or a random one for `git.listen-addr`. Write `:0` for a random port.
  - A schedule in `jobs.mirror-pull` that Gelato cannot read stops it. Gelato logged a warning and never pulled before.
  - Git hooks receive the server's settings as `GELATO_` variables instead of `SOFT_SERVE_` ones. `SOFT_SERVE_REPO_NAME`, `SOFT_SERVE_REPO_PATH` and `SOFT_SERVE_USERNAME` stay.
  - A relative `log.path` is resolved against the data path, and a `log.path` from any source also receives the hook log.
  
  **Deprecated.** `SOFT_SERVE_` variables for settings, `GELATO_CONFIG_LOCATION`, lists separated by commas or newlines, connection timeouts without a unit, an upper-case or empty `log.format`, an empty `ssh.client-strict-host-key-checking`, `http.tls-key-path` and `http.tls-cert-path` with no value, and `yes`, `no`, `on` and `off` for booleans. Use `GELATO_` variables, `GELATO_CONFIG`, JSON arrays such as `["a","b"]`, and durations such as `10m`, and `true` and `false`.
  
  **New.** `--config` (`-c`) and `GELATO_CONFIG` name the configuration file. Every setting has a flag, such as `--ssh-listen-addr`, except `db.data-source` and `nats.url`, which can hold a password. `gelato config validate` reports every mistake at once, unknown flags included, and `gelato config show` prints the settings in effect with the source of each one, hiding passwords. Startup errors and logs do not repeat a password in `nats.url` or `db.data-source` either. `NO_COLOR` turns off colour whatever `no-color` says. `data-path`, `debug`, `verbose` and `no-color` can be set in the file. A path in `initial-admin-keys` can start with `~/`.

### Fixes

- Relative Markdown links in the terminal browser display their paths without an extra leading slash and preserve parent prefixes such as `../`.
- Mirror syncs store available Git LFS objects even when the remote refuses or fails to provide other objects. Gelato reports the failed objects and retries them on the next sync.
- Gelato images are built with Go 1.27.5 to include its security fixes. Building from source requires Go 1.27.5 or later.
- Gelato publishes the `repository.added` event for an imported repository only after the import has finished, including the Git LFS objects it was asked to fetch. An import that fails no longer publishes the event.
- Repository webhook updates now succeed when changing the URL, secret, content type, or active status, or when adding events without removing any.

## 0.2.0

### Breaking

- Gelato now checks the connection it uses to fetch OpenBao's SSH CA public keys more strictly, and can trust several CA keys so you can rotate the CA without refusing certificates that have not expired. [Run Gelato with OpenBao](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/).
  
  **Upgrade checks.** Gelato now needs TLS 1.3 to reach OpenBao, does not follow redirects from the public key endpoint, and refuses a public key URL with a user name or password in it. It refuses a response over 64 KiB, or one with any line that is not a plain SSH public key or a `#` comment, instead of keeping the keys before the bad line. Any of these stops Gelato at startup; while it runs, Gelato logs the error and keeps the keys it had. The default `openbao.public_key_url` is now `https://openbao:8200/v1/ssh/public_key`. A negative `openbao.request_timeout` is refused, and `0` means the default, 5s.
  
  **Private certificate authorities.** Set `openbao.ca_cert_path` to a PEM file to trust your own certificate authority, in place of the system's, for OpenBao's TLS certificate.
  
  **CA rotation.** List more SSH CA public key endpoints, such as `/v1/ssh/issuer/<issuer>/public_key`, in `openbao.additional_public_key_urls`. Gelato trusts every key at `openbao.public_key_url` and those URLs, and keeps its current keys if any of them fails. It logs the SHA-256 fingerprints of the keys it adds and removes. [Rotate the certificate authority](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/#rotate-the-certificate-authority).

## 0.1.0

### Breaking

- The first release of Gelato provides a self-hosted Git server based on Charm Soft Serve. Pull `ghcr.io/wyrd-company/gelato:0.1.0` and follow [the OpenBao setup guide](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/) to start a server. Building from source requires Go 1.27.4 or later.
  
  **Git access.** Serve repositories over SSH, HTTP or the Git daemon, and browse files and history in the terminal. OpenBao-signed SSH certificates identify users and grant read, write or admin access globally or by repository. Creating or importing a repository requires sign-in and write access to its path. Repository-specific read, write and admin grants match the stored path exactly, including letter case. A `repo:<path>:none` or `repo:<path>:no-access` principal matches regardless of letter case and sets aside global read and write grants for that repository. A server-administrator principal such as `access-level:admin` still grants admin access. When managing collaborators, you can grant up to your own access level on the repository. Server administrators can grant any level. Managing webhooks requires repository admin access. [Push your first repository](https://wyrd.foo/docs/gelato/push-your-first-repository/).
  
  **Repository paths.** Gelato stores each repository under one stable name and accepts the optional `.git` suffix in Git URLs. It refuses paths that would nest inside or alias another repository, including names that would share a directory on a case-insensitive file system. Creating, importing or renaming a repository requires a destination directory that does not already exist.
  
  **Data paths and recovery.** Run each Gelato server with its own data path and database. Gelato locks the data path at startup and refuses to start a second server on that path. On restart, Gelato finishes interrupted renames and deletions before serving when the recorded operation and the directories agree. If recovery needs an operator, Gelato keeps the record, reports what it found and stops startup. After an interrupted create or import, Gelato keeps and logs any leftover directory. That directory keeps its name taken. A server administrator can free it over SSH with `repo delete <name>`, including for a name with no repository. [Read the deployment and recovery guide](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/#keep-one-server-on-each-data-volume).
  
  **Git LFS.** Store and fetch large files over HTTP or SSH. Uploads require write access and Gelato verifies the contents before making a new object available. The upload limit is 1 GiB by default. Enable LFS over SSH to transfer objects with a certificate. File locks require a server user account. [Store large files with Git LFS](https://wyrd.foo/docs/gelato/store-large-files-with-git-lfs/).
  
  **NATS.** Send signed commands to create or rename a repository, or create branches and tags. Use a certificate with a server-administrator principal and send each signed action to its own subject. Subscribe to repository events by repository path or event type. Push events name the authenticated pusher when available. Go and TypeScript packages provide the message types. [Send an admin command](https://wyrd.foo/docs/gelato/send-admin-commands/) and [subscribe to repository events](https://wyrd.foo/docs/gelato/subscribe-to-repository-events/).
  
  **Imports and mirrors.** Import a repository, schedule mirror pulls, and optionally push changed refs back to the remote. Remote push force-pushes changed refs for mirrors. Remote operations require Git 2.37 or later. HTTP, HTTPS and Git remotes must resolve to public addresses. Use SSH for an internal remote. When `ssh.client_allowed_hosts` is set, every SSH remote must match it. With an empty list, only server administrators may import from SSH remotes. Imports and mirror pulls have a configurable ten-minute limit by default. Remote pushes have a separate five-minute limit by default. Request LFS objects explicitly when importing. [Mirror a repository](https://wyrd.foo/docs/gelato/mirror-a-repository/) and [configure remote push](https://wyrd.foo/docs/gelato/push-changes-back-to-a-remote/).
  
  **Receive hooks.** Install custom hooks to enforce push policy. A failing pre-receive hook rejects the push, and a failing update hook rejects its ref. Post-receive and post-update hooks report failures after acceptance. [Run your own hooks](https://wyrd.foo/docs/gelato/run-your-own-hooks/).

### Fixes

- Git LFS uploads on SQLite queue object records so concurrent uploads can complete. If the server cannot look up credentials during an upload, it returns a server error.
  
  Git HTTP treats expired access tokens in the `token` authorization scheme as invalid credentials, including on servers that allow anonymous access.
- Repository settings and other SQLite writes can complete alongside concurrent Git LFS uploads.
