---
title: Push changes back to an imported repository's remote
product: gelato
order: 12
---

With remote push on, Gelato pushes every change to an imported repository back to the repository's remote. People then work in Gelato, and the remote, such as a repository on a hosted service, stays up to date. This guide sets it up for a remote reached over SSH, which is how Gelato can sign in to push. You need to run Gelato's container and to manage the remote repository's access.

## Let Gelato's key push to the remote

Gelato signs in to SSH remotes with its own client key. Print the public half; in the container image:

```bash
docker exec gelato cat /gelato/ssh/gelato_client_ed25519.pub
```

Give that key write access to the remote repository, for example as a deploy key with write access on a hosted service.

## Turn remote push on

Add these settings to the container's `docker run` command and start it again. `git.example.com` stands for the remote's host:

```bash
  --env GELATO_REMOTE_PUSH_ENABLED=true \
  --env 'GELATO_SSH_CLIENT_ALLOWED_HOSTS=["git.example.com"]' \
```

[`remote-push.enabled`](reference/configuration-reference.md#remote-pushenabled) turns remote push on for every imported repository. [`ssh.client-allowed-hosts`](reference/configuration-reference.md#sshclient-allowed-hosts) lets people who are not server administrators import from that host, and lets their repositories push to it. Gelato records the remote's host key the first time it connects, and refuses a changed one, as [`ssh.client-strict-host-key-checking`](reference/configuration-reference.md#sshclient-strict-host-key-checking) says.

## Import the repository

Import the remote repository into Gelato. Without `--mirror`, Gelato pushes each updated branch or tag on its own:

```bash
ssh -p 23231 <host> repo import platform/api ssh://git@git.example.com/example/api.git
```

`<host>` is the Gelato server. The remote of the import is the repository's first remote, where Gelato pushes. An import with `--mirror` works too: Gelato then forces each push, so the remote follows the mirror.

## Check that changes reach the remote

Clone the repository from Gelato, push a commit to it, and compare the remote:

```bash
git clone ssh://<host>:23231/platform/api
cd api
git commit --allow-empty -m "Check remote push"
git push
git ls-remote ssh://git@git.example.com/example/api.git refs/heads/main
```

The remote's `main` shows the commit you pushed. Gelato pushes in the background, so the remote catches up a moment after your push ends, and Gelato publishes a `repository.remote.pushed` [repository event](reference/nats-message-reference.md#repository-events) when the push succeeds. A refused or failed push leaves the change in Gelato. Each push must finish within [`remote-push.timeout`](reference/configuration-reference.md#remote-pushtimeout), five minutes by default, counted from checking the remote, through waiting for a mirror pull of the repository that is running, to the push itself; Gelato stops one that takes longer. The push runs in a process of its own, which logs why a push failed, was refused or stopped to the hook log, `log/hooks.log` in Gelato's data path (`/gelato/log/hooks.log` in the container image), not to the server's own output. Setting [`log.path`](reference/configuration-reference.md#logpath) sends these lines, with the server's, to that file instead.

Gelato checks the remote again before every push, with the access of the repository's owner, as [How Gelato checks remotes](remote-checks.md) explains.
