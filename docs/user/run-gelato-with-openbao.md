---
title: Run Gelato with OpenBao certificates
product: gelato
order: 10
---

This guide runs Gelato's container image on a server, with sign-in by OpenBao-signed SSH certificates only, and signs the first certificates. It assumes an OpenBao server that Gelato can reach over HTTPS, a token that may configure an SSH secrets engine on it, and the `bao` command line.

## Create the SSH signing role in OpenBao

Enable an SSH secrets engine, give it a certificate authority, and create a role that signs user certificates:

```bash
bao secrets enable -path=ssh ssh
bao write ssh/config/ca generate_signing_key=true
bao write ssh/roles/gelato - <<'EOF'
{
  "key_type": "ca",
  "allow_user_certificates": true,
  "allowed_users": "*",
  "allowed_extensions": "permit-pty",
  "default_extensions": { "permit-pty": "" },
  "ttl": "8h",
  "max_ttl": "8h"
}
EOF
```

`ttl` is how long a certificate lasts when the request does not ask for a time, and `max_ttl` is the longest a request may ask for. Without `max_ttl`, a request may ask for the engine's maximum, 32 days by default.

Anyone who may write to `ssh/sign/gelato` can sign a certificate with any principals this role allows, and the principals decide their access in Gelato. Limit who may use the role with an OpenBao policy, and the principals it signs with `allowed_users`, as OpenBao's [signed SSH certificates](https://openbao.org/docs/secrets/ssh/signed-ssh-certificates/) guide describes. [How certificate principals grant access](certificate-principals.md) lists the principals Gelato reads.

Gelato reads the certificate authority's public key from the engine's `public_key` endpoint, which needs no token. Check that it answers:

```bash
curl https://<openbao-host>/v1/ssh/public_key
```

`<openbao-host>` is your OpenBao server's address. The answer is one line that starts with the key type, such as `ssh-rsa AAAA`.

## Run the container

Start Gelato with a volume for its data, and point it at that endpoint:

```bash
docker run --detach --name gelato --restart unless-stopped \
  --publish 23231:23231 --publish 23232:23232 --publish 9418:9418 \
  --volume gelato-data:/gelato \
  --env GELATO_OPENBAO_ENABLED=true \
  --env GELATO_OPENBAO_PUBLIC_KEY_URL=https://<openbao-host>/v1/ssh/public_key \
  --env GELATO_SSH_PUBLIC_URL=ssh://<host>:23231 \
  --env GELATO_HTTP_PUBLIC_URL=http://<host>:23232 \
  ghcr.io/wyrd-company/gelato:latest
```

`<host>` is the name people use to reach Gelato. Gelato shows the two public URLs in clone commands.

The image keeps everything in `/gelato`: the repositories, the SQLite database, the server's SSH host key and the `config.yml` it writes on first start. The ports it serves are:

| Port | Service |
| --- | --- |
| `23231` | SSH: Git, the SSH commands and the terminal interface |
| `23232` | HTTP: Git and Git LFS |
| `9418` | The Git daemon, for anonymous reads |
| `23233` | Prometheus metrics, on `localhost` inside the container unless `GELATO_STATS_LISTEN_ADDR` sets another address, such as `:23233` |

Every setting has a `GELATO_` environment variable, listed in the [configuration reference](reference/configuration-reference.md). [Configure Gelato](configure-gelato.md) shows how to use the configuration file and check your settings. Gelato refuses an `http` URL for OpenBao unless [`openbao.allow-insecure-http`](reference/configuration-reference.md#openbaoallow-insecure-http) is true, which suits only a local test or a trusted private network.

Gelato trusts whichever keys OpenBao's endpoint returns, so it checks the connection strictly. It needs TLS 1.3, does not follow redirects, and refuses a URL with a user name or password in it. It reads at most 64 KiB, and refuses the whole answer if any line in it is not a plain SSH public key or a `#` comment. If a check fails, Gelato does not start. If one fails while Gelato is running, Gelato logs the error and keeps trusting the keys it already had.

### Trust a private certificate authority

If OpenBao's TLS certificate comes from your own certificate authority, give Gelato that authority's certificate in a PEM file. Put the file in the data volume, or mount it, and set [`openbao.ca-cert-path`](reference/configuration-reference.md#openbaoca-cert-path) to its path. A relative path is resolved against `/gelato`:

```bash
  --volume /etc/ssl/openbao-ca.pem:/etc/gelato/openbao-ca.pem:ro \
  --env GELATO_OPENBAO_CA_CERT_PATH=/etc/gelato/openbao-ca.pem \
```

Gelato then trusts only the authorities in that file for OpenBao, not the system's. It stops at start if it cannot read the file or the file has no certificates.

## Keep one server on each data volume

Run one Gelato server per data volume. Gelato keeps its repositories in the volume and their records in its database. A server takes a lock on `gelato.lock` in the volume when it starts and holds it until it stops. A second server started on the same volume stops before it migrates the database or serves anything, with `another Gelato server is using the data path /gelato`. On Linux, macOS and the BSDs the lock is an `flock(2)` lock, and on Windows the lock file is held open with no sharing; elsewhere it holds only within one process. On a network file system such as NFS, whether the lock holds between machines depends on the file system, so check it before you rely on it. Servers that share a NATS admin queue group each need their own volume and database, as [How admin commands and repository events work](admin-commands-and-events.md#one-server-answers-each-command) explains.

Creating, importing, renaming and deleting a repository each change its row in the database and its directory in the volume. Gelato records the change before it starts on the directory, and drops the record once the two agree. If the server stops in between, because the container was killed or its machine went down, the next start deals with the change before Gelato serves anything:

- A rename whose directory is still at the old path, with nothing at the new path or only the empty directory the rename made there, is finished: Gelato moves the directory to the new path. A rename whose directory is already at the new path, with nothing at the old path, had finished, and Gelato drops its record.
- A delete is finished: Gelato removes what is left of the directory, unless a repository is stored under the name or the directory is another repository's, and the deleted repository's LFS objects.
- A create or an import that had not finished gives up its record, and Gelato leaves whatever is at the repository's path as it is, without looking at it. An import that had already recorded its repository also has that row and its LFS objects removed, while the row is still under the import's name. When something is at the path, Gelato logs the path as an error, and when nothing is, it notes that it dropped the record; either way it starts. A directory left there keeps the name taken: creating the name says it already exists, and only a server admin can reach it. To free the name, a server admin runs `repo delete <name>` over SSH, which removes whatever is at the path, or you move the directory out of `repos/` in the volume. NATS admin commands have no delete.

In any other state, such as a rename with a Git repository at both paths or at neither, or a delete whose directory belongs to another repository, Gelato does not start. The error names the repository, the change and what Gelato found at each path, and Gelato keeps the record of the change. Look at the directories the error names under `repos/` in the volume and decide which one holds the repository. Move or remove what does not belong there, so that the repository is in one of the states above, and start Gelato again: it then finishes the change. To keep a renamed repository under its old name instead, give its row in the `repos` table the old name, delete the rename's row from the `repository_changes` table, and start Gelato again.

A change can also be left unfinished while Gelato runs, as when a rename cannot move the directory and then cannot give the row its old name back. Gelato then refuses a create, import, rename or delete of that repository or its names with `an earlier change to this repository has not finished; restart the server to finish it`, and keeps the record for the next start. One exception: a server admin's `repo delete <name>` of a name with no repository removes whatever is at its path, and with it the record of an earlier delete, create or import of that name; it is still refused while a rename of the name, or an import that recorded its repository, is unfinished.

While a push, a mirror pull, an LFS upload, or a change to a repository's settings, collaborators, branches or tags is under way, a rename or delete of that repository waits for it to end, and the other way round.

A repository stored by an earlier version under a path that does not reduce to its own form, such as one ending in `.git`, cannot be reached by any path. Gelato leaves it out of the repository list, mirror pulls and hook updates, and logs its path and ID each time it lists repositories. Its directory is `repos/<stored path>.git` in the volume. To recover it, stop Gelato, rename its row in the `repos` table to a valid path, move its directory to `repos/<new path>.git`, and start Gelato again. A repository stored inside another's directory, such as `team.git/api`, can still be reached by its path: rename it to a valid one.

## Connect it to NATS

If other services will send Gelato [admin commands](send-admin-commands.md) or follow its [repository events](subscribe-to-repository-events.md), add the NATS server's URL to the `docker run` command above:

```bash
  --env GELATO_NATS_ENABLED=true \
  --env GELATO_NATS_URL=nats://<nats-host>:4222 \
```

`<nats-host>` is your NATS server. Gelato then receives admin commands on `gelato.admin.repo.*` and publishes events under `gelato.events.`; [`nats.subject-prefix`](reference/configuration-reference.md#natssubject-prefix) changes the `gelato` part.

### Sign in to NATS with a .creds file from OpenBao

If your NATS server uses JWT authentication, you have a `.creds` file for Gelato's user. Its user must be allowed to subscribe to `gelato.admin.repo.*`, and to publish to `gelato.events.>` and `_INBOX.>`, where Gelato answers admin commands.

1. Store the content of the file under the key `creds` in a KV version 2 engine, here the one mounted at `secret`:

   ```bash
   bao kv put -mount=secret gelato/nats creds=@gelato.creds
   ```

2. Allow Gelato to read it. Write a policy, and give it to the token Gelato will use:

   ```bash
   bao policy write gelato-nats - <<'EOF'
   path "secret/data/gelato/nats" {
     capabilities = ["read"]
   }
   EOF
   ```

3. Put the token in a file in a folder of its own, here `/etc/gelato/secrets/openbao-token`, that the container can read. Mount the folder, not the file: a container keeps seeing the old file when a mounted file is replaced. Add these options to the `docker run` command:

   ```bash
     --volume /etc/gelato/secrets:/run/secrets/gelato:ro \
     --env GELATO_NATS_CREDS_VAULT_ADDRESS=https://<openbao-host> \
     --env GELATO_NATS_CREDS_VAULT_PATH=gelato/nats \
     --env GELATO_NATS_CREDS_VAULT_AUTH_TOKEN_FILE=/run/secrets/gelato/openbao-token \
   ```

Gelato does not renew the token, and cannot read the credentials once it expires. [OpenBao Agent](https://openbao.org/docs/agent-and-proxy/agent/) can keep the token file current. If the agent signs in for its clients instead, set the address to the agent's, such as `unix:///run/openbao/bao.sock`, and leave out the token file.

To rotate the credentials, store the new ones under the same key before the old ones expire. Gelato reads them each time it connects to NATS, so it needs no restart. Every Git hook that runs on a push reads them too, so a push fails while OpenBao does not answer.

To use the `.creds` file without OpenBao, put it in the mounted folder and set [`nats.creds.file`](reference/configuration-reference.md#natscredsfile) to its path in the container, such as `/run/secrets/gelato/gelato.creds`, instead of the variables above. To rotate it, replace the file in the folder.

## Sign a certificate for yourself

Make a key, if you have none, and have OpenBao sign it with a server administrator principal. Replace `<you>` with your name:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/gelato
bao write -field=signed_key ssh/sign/gelato \
  public_key=@$HOME/.ssh/gelato.pub valid_principals=user:<you>,role:admin \
  > ~/.ssh/gelato-cert.pub
```

`ssh` presents `~/.ssh/gelato-cert.pub` with the key `~/.ssh/gelato`. Check that Gelato accepts it by reading a server setting, which only a server administrator may do:

```bash
ssh -i ~/.ssh/gelato -p 23231 <host> settings anon-access
```

```text
read-only
```

## Decide what anonymous users may do

By default, anyone who reaches the HTTP server or the Git daemon may clone public repositories without signing in. SSH lets in only certificates, so creating a repository, or changing one or its settings, always needs one. To keep reading to people with a certificate too, turn anonymous access off:

```bash
ssh -i ~/.ssh/gelato -p 23231 <host> settings anon-access no-access
```

```text
no-access
```

[Clone over HTTP or the Git daemon](clone-over-http-or-git-daemon.md) describes what anonymous users can do when you leave it on.

## Sign certificates for other people

Sign each person's public key with a `user:` principal that names them and the access they need, such as read and write access to every repository:

```bash
bao write -field=signed_key ssh/sign/gelato \
  public_key=@ada.pub valid_principals=user:ada,access-level:write \
  > ada-cert.pub
```

They save the certificate next to their private key, with the same name and `-cert.pub` in place of `.pub`. When a certificate expires, after the role's `ttl`, they need a new one. To change what someone may do, sign their key again with other principals.

## Rotate the certificate authority

OpenBao's `ssh/public_key` endpoint returns only the key of the default issuer. If you replace the default issuer, Gelato stops trusting the old key at its next successful poll, within [`openbao.poll-interval`](reference/configuration-reference.md#openbaopoll-interval), and refuses every certificate the old key signed, though they have not expired. To avoid that, list both issuers in [`openbao.additional-public-key-urls`](reference/configuration-reference.md#openbaoadditional-public-key-urls) while you rotate. Gelato trusts every key at `openbao.public-key-url` and at each of those URLs.

Gelato reads its settings only when it starts. A container keeps the environment it was created with, so `docker restart` does not apply a changed `--env`. To change a setting, remove the container and run the `docker run` command from [Run the container](#run-the-container) again, with the same `gelato-data` volume and the changed `--env`:

```bash
docker rm --force gelato
```

1. Give the current default issuer a name, so you can refer to it. `bao read ssh/config/issuers` shows its ID as `default`:

   ```bash
   bao write ssh/issuer/<issuer-id> issuer_name=ca-old
   ```

2. Create the new issuer. It does not become the default yet:

   ```bash
   bao write ssh/issuers/import/ca-new generate_signing_key=true
   ```

3. Have Gelato trust both issuers. Run the container again with this added to the `docker run` command. The variable holds a JSON array:

   ```bash
     --env 'GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS=["https://<openbao-host>/v1/ssh/issuer/ca-old/public_key","https://<openbao-host>/v1/ssh/issuer/ca-new/public_key"]' \
   ```

4. Check that Gelato trusts both keys before you go on. Print each issuer's fingerprint:

   ```bash
   curl -s https://<openbao-host>/v1/ssh/issuer/ca-old/public_key | ssh-keygen -lf -
   curl -s https://<openbao-host>/v1/ssh/issuer/ca-new/public_key | ssh-keygen -lf -
   ```

   If OpenBao's TLS certificate comes from your own certificate authority, as in [Trust a private certificate authority](#trust-a-private-certificate-authority), give `curl` that authority's file too, for example `curl -s --cacert /etc/ssl/openbao-ca.pem …`. Otherwise `curl` refuses the connection and `ssh-keygen` prints no fingerprint.

   At start, and whenever its keys change, Gelato logs `trusted SSH CA public keys changed` with the fingerprints of the keys it added and removed. In `docker logs gelato`, the line from this start must list both fingerprints.

5. Make the new issuer the default. The `gelato` role signs with the default issuer, so new certificates come from `ca-new`:

   ```bash
   bao write ssh/config/issuers default=ca-new
   ```

6. Check that no role still signs with `ca-old`. Step 5 moves only the roles whose `issuer_ref` is `default`, which it is unless you set it. For each role, `bao read ssh/roles/<role>` must not show `issuer_ref` as `ca-old` or its ID. Change any that does to `default`.

7. Wait until every certificate `ca-old` signed has expired. Count from the last time it signed, which is step 5, or step 6 if you changed a role there. Wait for the longest `max_ttl` any role had while it signed with `ca-old`. OpenBao checks `max_ttl` only when it signs, so lowering it later does not shorten a certificate already signed. A role without `max_ttl` could sign for the engine's maximum at the time, which `bao read sys/mounts/ssh/tune` shows as `max_lease_ttl`, in seconds; 32 days by default. That command shows today's value, so if the maximum was ever higher while `ca-old` signed, use the higher value. If you do not know a role's history, you cannot tell when the last certificate `ca-old` signed for it expires; check the `Valid:` line of `ssh-keygen -Lf <certificate>` for the certificates people still use. Removing `ca-old` too early does not let anyone in: Gelato refuses the certificates it signed, and their owners need new ones. For the role in this guide, which has always had `max_ttl` set, the wait is 8 hours. Then run the container again with only the new issuer listed:

   ```bash
     --env 'GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS=["https://<openbao-host>/v1/ssh/issuer/ca-new/public_key"]' \
   ```

   Check that the log line from this start lists only `ca-new`'s fingerprint, then delete the old issuer:

   ```bash
   bao delete ssh/issuer/ca-old
   ```

Take an issuer out of Gelato's list before you delete it. Gelato replaces its keys only when every listed URL answers. While one fails, Gelato keeps the keys it last fetched, the deleted issuer's included, and logs `failed to refresh SSH CA public keys` at each poll. A new container does not start until the URL answers or you take it out of the list.

### Stop trusting a compromised issuer

1. If the issuer is the default, make another issuer the default, as in step 5, and change any role that names it, as in step 6.
2. Run the container again without the issuer in `GELATO_OPENBAO_ADDITIONAL_PUBLIC_KEY_URLS`. This takes effect when the new container starts, without waiting for a poll.
3. Check that the `trusted SSH CA public keys changed` line from this start does not list the issuer's fingerprint. Gelato trusts the issuer until it starts, or refreshes, without it.
4. Delete the issuer in OpenBao.
