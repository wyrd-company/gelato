---
title: Mirror a repository from another Git server
product: gelato
order: 11
---

A mirror is a Gelato repository that keeps its refs in step with a repository on another Git server, its remote. You import it once, and Gelato's mirror pull fetches from the remote on a schedule. You need a certificate that may write to the new repository's path, such as one with `access-level:write`.

## Import the repository as a mirror

Run `repo import --mirror` with the new repository's path and the remote's URL. `<host>` is the Gelato server:

```bash
ssh -p 23231 <host> repo import --mirror mirrors/hello-world https://github.com/octocat/Hello-World.git
```

The import clones every ref of the remote and prints nothing when it succeeds. Check the result:

```bash
ssh -p 23231 <host> repo info mirrors/hello-world
```

```text
Project Name:
Repository: mirrors/hello-world
Description:
Private: false
Hidden: false
Mirror: true
Default Branch: master
Branches:
  - master
  - octocat-patch-1
  - test
```

Add `--private` to keep the mirror from anonymous readers, and `--lfs` to fetch the remote's Git LFS objects as well, from the LFS endpoint of an `https` or `http` remote. The [`repo import` reference](reference/ssh-command-reference.md#repo-import) lists every option.

## Mirror a remote you reach over SSH

For an `ssh` remote, such as `ssh://git@git.internal.example/team/app.git` or `git@git.internal.example:team/app.git`, Gelato signs in to the remote with its own client key, `ssh/gelato_client_ed25519` in its data path. Give the remote's server that key's public half, `ssh/gelato_client_ed25519.pub`, with read access to the repository. In the container image, print it with:

```bash
docker exec gelato cat /gelato/ssh/gelato_client_ed25519.pub
```

Then have a server administrator list the remote's host in [`ssh.client-allowed-hosts`](reference/configuration-reference.md#sshclient-allowed-hosts), such as `GELATO_SSH_CLIENT_ALLOWED_HOSTS='["git.internal.example"]'`. While the list is empty, only server administrators may import from `ssh` remotes; once it is set, nobody may import from a host it does not list.

## Choose how often mirrors pull

Gelato pulls every mirror on the schedule in [`jobs.mirror-pull`](reference/configuration-reference.md#jobsmirror-pull), every ten minutes by default. To pull every hour instead, set:

```bash
  --env GELATO_JOBS_MIRROR_PULL="@every 1h" \
```

Each pull makes the mirror match its remote: it adds and moves refs, and removes the refs the remote no longer has. Gelato does not refuse pushes to a mirror, but the next pull removes a ref that exists only in the mirror, so make changes at the remote. A pull that changed the mirror publishes a `repository.remote.pulled` [repository event](reference/nats-message-reference.md#repository-events).

## Allow time for large repositories

[`remote-fetch.timeout`](reference/configuration-reference.md#remote-fetchtimeout), ten minutes by default, bounds an import: it starts before Gelato checks the remote and the Git LFS endpoint, which looks their hostnames up, and covers waiting for the repository's name, the clone and any Git LFS fetch. When a create, delete or rename of the same name, or of a name that differs from it only in letter case, is under way, the import waits for it to finish before it claims the name, so a slow rename can use up the limit before the clone starts. When the limit passes, the import stops and answers with it:

```text
Error: import timed out after 10m0s
```

Gelato then removes what the import created, which can take a moment past the limit, and leaves no repository or Git LFS objects behind, so you can run it again under the same name. Once it has claimed its name, the import holds it until it ends, that cleanup included: meanwhile Gelato refuses to create, delete or rename a repository by that name, or by one that differs from it only in letter case. Nobody can read the repository while it is cloned; once the clone is recorded, whoever may read it can, also while its Git LFS objects are fetched. To import repositories that take longer, a server administrator raises the limit, for example to half an hour:

```bash
  --env GELATO_REMOTE_FETCH_TIMEOUT=30m \
```

Each mirror pull of one repository has the same limit. A pull that reaches it stops, the server log says so, and the next scheduled pull tries again.

## Know which remotes Gelato accepts

Gelato refuses remotes that would reach into its own network, such as `http` remotes on private addresses, local paths and `file://` URLs, for every user. [How Gelato checks remotes](remote-checks.md) lists the rules.
