---
title: Clone over HTTP or the Git daemon
product: gelato
order: 3
---

Besides SSH, Gelato serves Git over HTTP and over the Git daemon's `git://` protocol. Neither asks for a certificate: they serve anonymous users, who may clone and fetch public repositories while the server allows anonymous access. Use them for build machines and readers who have no certificate.

## Clone a public repository

Over HTTP, on port `23232`:

```bash
git clone http://<host>:23232/<repository>.git
```

Over the Git daemon, on its standard port `9418`:

```bash
git clone git://<host>/<repository>.git
```

`<host>` is the Gelato server, and `<repository>` the repository path, such as `platform/api`. Fetch and pull work the same way. A server set up with other ports or behind a proxy has other URLs: ask its administrator.

## Know what anonymous users can reach

Anonymous clones work when all of these hold, as they do by default:

- the repository is public: [`repo private`](reference/ssh-command-reference.md#repo-private) shows `false`;
- the server's [`anon-access`](reference/ssh-command-reference.md#settings-anon-access) is `read-only` or higher;
- the server's [`allow-keyless`](reference/ssh-command-reference.md#settings-allow-keyless) is `true`.

Anonymous users reach only Git over HTTP and the Git daemon: SSH lets in only certificates, so they cannot run SSH commands, such as creating a repository, whatever `anon-access` says. A private repository answers an anonymous clone with an error: over HTTP, Git asks for a username, and the Git daemon answers `you are not authorized to do this`. A server administrator changes the two settings with `settings`, as [Run Gelato with OpenBao certificates](run-gelato-with-openbao.md#decide-what-anonymous-users-may-do) shows.

## Push over SSH

With OpenBao certificate sign-in on, Gelato accepts certificates only over SSH, so it has no way to tell who you are over HTTP or the Git daemon. To push, use the SSH URL with your certificate's key, and keep HTTP for reading:

```bash
git remote set-url --push origin ssh://<host>:23231/<repository>.git
```

`git push` then goes over SSH, and `git fetch` still over HTTP. [Push your first repository with a certificate](push-your-first-repository.md) shows how Git uses a certificate.
