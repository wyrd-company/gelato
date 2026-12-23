---
gelato: major
gelato-docs: minor
---

Gelato's configuration has one schema, which the file, the environment variables and the new command line flags all follow. An existing configuration still loads, with a warning that names the replacement for each old name. [Update an older configuration](https://wyrd.foo/docs/gelato/update-an-older-configuration/) gives the steps.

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
