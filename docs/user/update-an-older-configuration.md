---
title: Update an older configuration
product: gelato
---

Gelato 0.2.0 and earlier read a `config.yaml` with underscores in its keys, `SOFT_SERVE_` environment variables, and lists separated by commas. Gelato still reads them, and logs a warning with the replacement for each one it finds. This guide replaces them.

## Check what changes at once

Nine things do not wait for you to update. Check them before you start the server:

- **A key Gelato does not know stops it.** Correct or remove the key that the error names.
- **A file that `GELATO_CONFIG_LOCATION` names must exist.** Gelato no longer falls back to the file in the data path.
- **`GELATO_INITIAL_ADMIN_KEYS` or `SOFT_SERVE_INITIAL_ADMIN_KEYS` replaces `initial-admin-keys` in the file.** Gelato no longer combines the variable with the file, so put every administrator's key in one of them.
- **A `GELATO_` variable that is set but empty counts.** It sets a string to the empty string, and stops Gelato for any other type. Remove the variable to keep the value from the file.
- **A string that looks like a number or a boolean needs quotes in the file.** Write `name: "123"`, not `name: 123`. This also applies to the items of a list.
- **A key in the file needs a value.** `null` or nothing after the colon was the same as no key. Remove or comment out such a key, also when it is a section whose settings are all commented out. Only `http.tls-key-path` and `http.tls-cert-path`, which Gelato itself wrote with no value, still load.
- **A URL, an address or a schedule must be well formed even when nothing uses it.** Gelato checks `nats.url` and the `openbao` URLs also while `nats.enabled` and `openbao.enabled` are false. Unless it is empty, `ssh.public-url` must be an `ssh://` URL, `git.public-url` a `git://` URL and `http.public-url` an `http://` or `https://` URL: write `ssh://git.example.com`, not `git.example.com`. Each of `http.cors.allowed-origins` must be an origin such as `https://app.example.com`, or `*`: remove a path or a trailing slash, also from the public URL that Gelato wrote there when it created the file. Gelato checks a PostgreSQL connection string in `db.data-source` and the schedule in `jobs.mirror-pull` too, and refuses a mistake in the file that a variable or a flag overrides. If the file sets `db.driver` to `postgres`, a `db.data-source` in it must be a PostgreSQL connection string: remove a leftover SQLite path such as `gelato.db`.
- **A `listen-addr` cannot be empty, even when its server is off.** Write `host:port`, or `:port` for every address. In 0.2.0 an empty address meant `:22` for `ssh`, `:80` for `stats` and `http` (`:443` with TLS), and a random free port for `git`. Write `:0` for a random port.
- **Logs can move to another file.** This matters when you set `log.path`, and a log collector that reads the old file stops seeing new messages without an error:
  - A relative `log.path` now starts at the data path. It started at the directory you ran Gelato from. To keep the file where it is, write its absolute path. Otherwise, point your log collector at the file in the data path.
  - Messages from Git hooks, such as a failed push to a remote, now go to the file in `log.path` together with the server's. Unless you set `GELATO_LOG_PATH`, they went to `log/hooks.log` in the data path. Collect them from the file in `log.path` instead. Without a `log.path`, they still go to `log/hooks.log`.

## Convert the configuration file

In the data path, write a `config.yml` with the new keys. This command changes the underscores in keys and leaves values as they are:

```bash
sed -E -e ':a' -e 's/^([ #]*[a-z-]+)_([a-z_]*:)/\1-\2/' -e 'ta' config.yaml > config.yml
```

Then move the old file out of the way:

```bash
mv config.yaml config.yaml.old
```

If you named the file with `GELATO_CONFIG_LOCATION`, name the new one with `GELATO_CONFIG`.

## Rename the environment variables

| Before | Now |
| --- | --- |
| `SOFT_SERVE_<NAME>` | `GELATO_<NAME>` |
| `GELATO_CONFIG_LOCATION` | `GELATO_CONFIG` |
| `GELATO_SSH_CLIENT_ALLOWED_HOSTS=a.example,b.example` | `GELATO_SSH_CLIENT_ALLOWED_HOSTS=["a.example","b.example"]` |
| `GELATO_SSH_IDLE_TIMEOUT=600` | `GELATO_SSH_IDLE_TIMEOUT=600s` |

The three `GELATO_HTTP_CORS_` lists change in the same way as the allowed hosts. `GELATO_INITIAL_ADMIN_KEYS` was separated by newlines, and is now a JSON array too. The four connection timeouts, `max-timeout` and `idle-timeout` of `ssh` and `git`, now take a unit.

[Your own hooks](run-your-own-hooks.md) keep `SOFT_SERVE_REPO_NAME`, `SOFT_SERVE_REPO_PATH` and `SOFT_SERVE_USERNAME`. A hook that reads a setting from its environment, such as `SOFT_SERVE_DATA_PATH`, needs the `GELATO_` name.

## Replace old values

Gelato still reads these values, with a warning:

| Where | Before | Now |
| --- | --- | --- |
| `log.format`, in the file or a variable | `JSON`, or any other upper-case form | `json` |
| `log.format`, in the file | `""` | `text` |
| `ssh.client-strict-host-key-checking`, in the file | `""` | `accept-new` |
| `http.tls-key-path` and `http.tls-cert-path`, in the file | nothing after the colon | `""` |
| A boolean in the file | `yes`, `no`, `on` or `off` | `true` or `false` |

## Check the result

Run `gelato config validate` with the server's environment until it prints no warning. After the command above, the timeouts and the empty TLS paths can remain:

```text
Warning: /gelato/config.yml:63: a number of seconds in ssh.idle-timeout is deprecated; use 600s
Warning: /gelato/config.yml:96: no value in http.tls-key-path is deprecated; use ""
The configuration is valid (/gelato/config.yml).
```

Write each replacement it names, and start the server.
