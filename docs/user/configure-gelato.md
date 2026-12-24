---
title: Configure Gelato
product: gelato
---

This guide changes a Gelato server's settings, checks them before a restart, and shows where each one comes from. The [configuration reference](reference/configuration-reference.md) lists every setting.

## Choose where to put a setting

Each setting has a key in the configuration file, an environment variable and a flag, with names that follow from the key. These three do the same:

| Where | How |
| --- | --- |
| `config.yml` | `listen-addr: ":2222"` under `ssh:` |
| Environment | `GELATO_SSH_LISTEN_ADDR=:2222` |
| Command line | `gelato serve --ssh-listen-addr=:2222` |

A flag wins over a variable, and a variable wins over the file. Use the file for settings that stay the same, and variables for what differs between deployments of one container image.

`db.data-source` and `nats.url` can hold a password, so they have no flag. For PostgreSQL, keep the password out of the configuration with a [password file](https://www.postgresql.org/docs/current/libpq-pgpass.html), which `passfile` in the connection string names. For NATS, [`nats.creds`](reference/configuration-reference.md#natscredsfile) names a `.creds` file or an OpenBao secret that holds its content, as [Run Gelato with OpenBao certificates](run-gelato-with-openbao.md#sign-in-to-nats-with-a-creds-file-from-openbao) shows. In a URL, percent-encode special characters in a user name or password: `/` is `%2F`.

## Edit the configuration file

On first start, `gelato serve` writes a `config.yml` with every default to the data path, which is `/gelato` in the container image. Edit it, or replace it with a file that holds only what you change, such as [this example](examples/config.yml):

```yaml
name: Example Git

ssh:
  public-url: ssh://git.example.com:23231
  client-allowed-hosts:
    - git.internal.example

http:
  public-url: https://git.example.com
```

To keep the file somewhere else, name it with `--config` or `GELATO_CONFIG`. Gelato stops if it cannot read a file you name.

```bash
gelato serve --config /etc/gelato/config.yml
```

For completion and checks in an editor that uses the YAML language server, download the [schema](reference/definitions/configuration.schema.v1.json) next to the file and start the file with this line:

```text
# yaml-language-server: $schema=configuration.schema.v1.json
```

## Set a list in a variable or a flag

Write the list as a JSON array, and quote it for the shell:

```bash
export GELATO_SSH_CLIENT_ALLOWED_HOSTS='["git.internal.example","10.0.0.0/8:22"]'
```

`[]` is an empty list. A list replaces the whole list from the file.

## Check the configuration

Check the settings before you restart the server. In the container image:

```bash
docker exec gelato gelato config validate
```

```text
The configuration is valid (/gelato/config.yml).
```

Gelato reports every mistake at once, with the key, where it is set and what it expects:

```text
Error: /gelato/config.yml:4: unknown key "ssh.listen-address"
ssh.idle-timeout (/gelato/config.yml:5): want a duration such as 90s, 5m or 1h30m, got "soon"
```

To see the settings in effect and the source of each, run:

```bash
docker exec gelato gelato config show
```

```text
name: Example Git # /gelato/config.yml:1
ssh:
  enabled: true # default
  listen-addr: :2222 # GELATO_SSH_LISTEN_ADDR
```

The values are the ones the server uses: a relative path shows as an absolute one, and `http.cors.allowed-origins` includes the origin of `http.public-url`.

Both commands also read the environment and the flags you give them, so run them with the same ones as the server. They do not start the server or contact another service. A setting that can hold a password shows as `<redacted>`.

Restart the server for a change to take effect. Until then, the server and its Git hooks keep the settings the server started with, so you can edit or move the file at any time.
