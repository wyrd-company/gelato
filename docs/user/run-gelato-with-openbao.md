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
  "ttl": "8h"
}
EOF
```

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

The image keeps everything in `/gelato`: the repositories, the SQLite database, the server's SSH host key and the `config.yaml` it writes on first start. The ports it serves are:

| Port | Service |
| --- | --- |
| `23231` | SSH: Git, the SSH commands and the terminal interface |
| `23232` | HTTP: Git and Git LFS |
| `9418` | The Git daemon, for anonymous reads |
| `23233` | Prometheus metrics, on `localhost` inside the container unless `GELATO_STATS_LISTEN_ADDR` sets another address, such as `:23233` |

Every setting has a `GELATO_` environment variable, listed in the [configuration reference](reference/configuration-reference.md). Gelato refuses an `http` URL for OpenBao unless [`openbao.allow_insecure_http`](reference/configuration-reference.md#openbaoallow_insecure_http) is true, which suits only a local test or a trusted private network.

## Keep one server on each data volume

Run one Gelato server per data volume. Gelato keeps its repositories in the volume and their records in its database. A server takes a lock on `gelato.lock` in the volume when it starts and holds it until it stops. A second server started on the same volume stops before it migrates the database or serves anything, with `another Gelato server is using the data path /gelato`. On Linux, macOS and the BSDs the lock is an `flock(2)` lock, and on Windows the lock file is held open with no sharing; elsewhere it holds only within one process. On a network file system such as NFS, whether the lock holds between machines depends on the file system, so check it before you rely on it. Servers that share a NATS admin queue group each need their own volume and database, as [How admin commands and repository events work](admin-commands-and-events.md#one-server-answers-each-command) explains.

Creating, importing, renaming and deleting a repository each change its row in the database and its directory in the volume. Gelato records the change before it starts on the directory, and drops the record once the two agree. If the server stops in between, because the container was killed or its machine went down, the next start deals with the change before Gelato serves anything, but only when it finds the repository exactly as the stopped step leaves it:

- A rename whose directory is still at the old path, with nothing at the new path or only the empty directory the rename made there, is finished: Gelato moves the directory to the new path. A rename whose directory is already at the new path, with nothing at the old path, had finished, and Gelato drops its record.
- A delete is finished: Gelato removes what is left of the directory, unless a repository is stored under the name or the directory is another repository's, and the deleted repository's LFS objects.
- A create that had not finished is removed with its directory, but only while every file in the directory is one that `git init` or registering the repository writes.
- An import that had not recorded its repository is removed with its directory, but only while every file in the directory is one that `git init`, registering the repository or a clone writes, in the form Git writes it: loose objects, pack files, refs whose names Git accepts and that hold an object ID, `packed-refs`, and Git's temporary and lock files for them. A file anywhere else, such as `objects/photo.jpg`, or a ref that holds anything else, stops the start. An import that had recorded its repository is removed with its row, its directory and its LFS objects, while the row is still under the import's name and its directory is a Git repository.

The log says what Gelato did. In any other state, such as a rename with a Git repository at both paths or at neither, or a file in a create's directory that a create does not write, Gelato does not start. The error names the repository, the change and what Gelato found at each path, and Gelato keeps the record of the change. Look at the directories the error names under `repos/` in the volume and decide which one holds the repository. Move or remove what does not belong there, so that the repository is in one of the states above, and start Gelato again: it then finishes the change. To keep a renamed repository under its old name instead, give its row in the `repos` table the old name, delete the rename's row from the `repository_changes` table, and start Gelato again.

A change can also be left unfinished while Gelato runs, as when a rename cannot move the directory and then cannot give the row its old name back. Gelato then refuses a create, import, rename or delete of that repository or its names with `an earlier change to this repository has not finished; restart the server to finish it`, and keeps the record for the next start. One exception: deleting a name whose directory an earlier delete could not remove finishes that delete, and so does deleting a name whose directory a create or an import could not remove, while that directory holds only what the create or import writes, as above; otherwise the delete is refused too.

While a push, a mirror pull, an LFS upload, or a change to a repository's settings, collaborators, branches or tags is under way, a rename or delete of that repository waits for it to end, and the other way round.

A repository stored by an earlier version under a path that does not reduce to its own form, such as one ending in `.git`, cannot be reached by any path. Gelato leaves it out of the repository list, mirror pulls and hook updates, and logs its path and ID each time it lists repositories. Its directory is `repos/<stored path>.git` in the volume. To recover it, stop Gelato, rename its row in the `repos` table to a valid path, move its directory to `repos/<new path>.git`, and start Gelato again. A repository stored inside another's directory, such as `team.git/api`, can still be reached by its path: rename it to a valid one.

## Connect it to NATS

If other services will send Gelato [admin commands](send-admin-commands.md) or follow its [repository events](subscribe-to-repository-events.md), add the NATS server's URL to the `docker run` command above:

```bash
  --env GELATO_NATS_ENABLED=true \
  --env GELATO_NATS_URL=nats://<nats-host>:4222 \
```

`<nats-host>` is your NATS server. Gelato then receives admin commands on `gelato.admin.repo.*` and publishes events under `gelato.events.`; [`nats.subject_prefix`](reference/configuration-reference.md#natssubject_prefix) changes the `gelato` part.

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
