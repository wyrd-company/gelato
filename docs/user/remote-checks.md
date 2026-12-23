---
title: How Gelato checks remotes
product: gelato
order: 21
---

A repository import, a mirror pull and a remote push each make the Gelato server connect to another Git server, the repository's remote. Whoever chooses the remote's URL therefore chooses where the server connects: without checks, a URL could point Gelato at a service inside its own network, such as a cloud metadata endpoint or an internal API, and copy what it answers into a repository the person can read. Gelato checks every remote before Git connects to it, and refuses the ones that could reach inside.

## Remotes over HTTP and the Git protocol

An `http`, `https` or `git` remote must resolve to a public address. Gelato refuses loopback, private, shared and link-local addresses (cloud metadata services among them), reserved addresses, the IPv6 forms that carry an IPv4 address inside them, and deprecated site-local IPv6 addresses. The rule holds for everyone, server administrators included:

```text
Error: remote must be a network URL: connection to private or internal IP address is not allowed
```

Checking a name and then connecting to whatever the name resolves to next would leave a gap, so Git connects to the address Gelato checked, and does not follow HTTP redirects. Name a moved repository by its new URL. The same checks apply to an `--lfs-endpoint` or `lfsEndpoint`, which must be `http` or `https`.

Connecting to the checked address holds only while the server reaches remotes directly. Through an HTTP proxy, set with `http_proxy`, `https_proxy` or `all_proxy` in the server's environment or with Git's `http.proxy`, the proxy looks the name up again. A server that must use a proxy needs one that refuses private and internal addresses itself.

## Remotes over SSH

Gelato signs in to an `ssh` remote, including the `user@host:path` form, with its own client key. Rather than checking addresses, it asks whether the host is one an administrator chose, in [`ssh.client-allowed-hosts`](reference/configuration-reference.md#sshclient-allowed-hosts):

- While the list is empty, only server administrators may import from `ssh` remotes.
- Once the list is set, every remote must match an entry, for everyone. A hostname entry matches remotes that name that host as written, ignoring letter case; `git.example.com.` with a trailing dot is a different entry. An address or network entry, such as `10.0.0.0/8:2222`, matches only remotes written as an IP address inside it, because Gelato looks no name up to compare.

The server's client key goes to every host Gelato connects to over SSH, which is why the hosts are an administrator's choice.

## Remotes Gelato always refuses

Local paths, `file://` and `ext::` URLs are refused, and so is a URL whose host part can be read two ways: one with percent-encoding, `?` or `#` in the host, a user in a `git://` URL, or brackets after an `@` anywhere but around the host.

Gelato also refuses a remote that the server's Git configuration would send elsewhere: a URL that an `insteadOf` or `pushInsteadOf` rule rewrites, and, for `http` and `https`, any `followRedirects` setting other than `false` and any `curloptResolve` setting. An import reads these settings as its clone would, including conditional includes and the clone's template folder.

## When the checks run

Gelato checks the remote when a repository is imported, with the access of the person importing it. It checks the stored remotes again before every mirror pull and every remote push, with the current access of the repository's owner, because a stored URL can predate the rules in force. A repository created by someone signed in with a certificate has no owning user, and Gelato treats it as a server administrator's. A pull or push whose remote fails the check is skipped. The server's log says why for a pull. A remote push runs in a process of its own, which writes why to the hook log, `log/hooks.log` in Gelato's data path, unless [`log.path`](reference/configuration-reference.md#logpath) names another file.

The checks need Git 2.37 or newer on the server, the first release that can make Git connect to a checked address. With an older Git, imports answer `imports are disabled on this server`, mirror pulls and remote pushes do not run, and the server log says why at startup. The container image ships a newer Git.
