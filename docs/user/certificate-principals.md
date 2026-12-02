---
title: How certificate principals grant access
product: gelato
order: 20
---

When OpenBao certificate sign-in is on, Gelato keeps no accounts for the people who use it. Each person signs in with an OpenBao-signed SSH certificate, and the certificate principals in it say who they are and what they may do. To give someone more or less access, sign their key again with other principals: nothing changes on the server.

## Which certificates Gelato accepts

Gelato fetches the SSH certificate authority's public keys from [`openbao.public_key_url`](reference/configuration-reference.md#openbaopublic_key_url) at startup and again every [`openbao.poll_interval`](reference/configuration-reference.md#openbaopoll_interval), and trusts every key that URL returns. It accepts a certificate when:

- it is a user certificate, signed by one of those keys, and valid at the moment of sign-in;
- it lists at least one principal;
- it has no critical options. Gelato cannot enforce options such as `source-address`, so it refuses a certificate that sets one, even with an unrestricted range.

While certificate sign-in is on, Gelato refuses plain SSH public keys and keyboard-interactive sign-in, and hides the SSH commands that manage users, keys and tokens. The name a person signs in as, such as `ada` in `ada@git.example`, plays no part.

## Who the certificate names

The first principal of the form `user:<name>`, `username:<name>` or `email:<name>` names the person. Gelato shows that name, and records it as the actor of the [repository events](reference/nats-message-reference.md#repository-events) they cause: those of their SSH commands and admin commands, such as `repository.added` for `repo create`, and those of their pushes, such as `branch.created`, including the `repository.remote.pushed` of the remote push that follows. Events of scheduled mirror pulls name no actor. It uses the name in lower case, with every character other than letters, digits, `-`, `_` and `.` replaced by `-`.

Without such a principal, Gelato uses the certificate's key ID, and without a key ID, `cert-` followed by the key's fingerprint. OpenBao sets the key ID to a value derived from the token that asked for the certificate, so give every certificate a `user:` principal.

## What the certificate grants

Gelato reads these principals as grants. It ignores any principal it does not recognise, and the letter case of each principal's kind and level, such as `ROLE:Admin` or `repo:platform/api:WRITE`.

| Principal | Access level |
| --- | --- |
| `admin`, `role:admin`, `team:admin`, `access-level:admin` or `access-level:admin-access` | Server administrator: admin access to every repository, and the right to send [admin commands](reference/nats-message-reference.md#admin-commands) over NATS. |
| `access-level:read`, `access-level:read-only` or `access-level:ro` | Read access to every repository. |
| `access-level:write`, `access-level:read-write` or `access-level:rw` | Read and write access to every repository, including creating one. |
| `repo:<path>:read`, `repo:<path>:write` or `repo:<path>:admin` | That access level to the repository at `<path>` only. The level takes the same spellings as `access-level:`. |
| `repo:<path>:none` or `repo:<path>:no-access` | Sets aside the certificate's `access-level:` grants for the repository at `<path>`. |

`<path>` is the repository path as Gelato stores it, such as `platform/api`, without the `.git` that Git URLs add. A `read`, `write` or `admin` grant applies only to the repository stored under exactly that path, letter case included: `repo:platform/api:write` does not apply to `Platform/API`. Issue grants with the paths `repo list` shows, and reissue a certificate whose grants name a repository in another letter case. In a `none` or `no-access` principal Gelato ignores letter case, and also accepts a trailing `.git`, extra slashes and surrounding spaces, so that a `none` takes access away under every spelling of the path.

For each repository, Gelato takes the first rule that applies:

1. A server administrator principal grants admin access, even when the certificate lists `none` for the repository.
2. When the certificate lists `none` for the repository, only its other `repo:` principals for that repository count: the highest of them, or no access when there are none.
3. Otherwise the certificate has the highest level that its `access-level:` principals and its `repo:` principals for the repository grant, or no access when none applies.

The order of the principals does not matter. Some examples:

| Principals | Access |
| --- | --- |
| `user:ada`, `access-level:read`, `repo:platform/api:write` | Ada reads every repository and writes to `platform/api`. |
| `user:sam`, `access-level:write`, `repo:ops/secrets:none` | Sam reads and writes every repository except `ops/secrets`, which Sam cannot read. |
| `user:lee`, `access-level:write`, `repo:ops/secrets:none`, `repo:ops/secrets:read` | Lee writes every repository, and only reads `ops/secrets`. |
| `user:kim`, `role:admin` | Kim administers the server and every repository. |
| `user:max` | Max signs in, but cannot read any repository. |

A certificate's grants apply to private and public repositories alike: a certificate that grants nothing cannot read a public repository over SSH.

## See what your certificate says

Ask Gelato how it reads your certificate with [`info`](reference/ssh-command-reference.md#info). `<host>` is the Gelato server:

```bash
ssh -p 23231 <host> info
```

For a certificate signed with `user:lee`, `access-level:read`, `repo:ops/runbooks:write` and `team:ops`, it prints:

```text
Username: lee
Admin: false
Principals:
  "access-level:read"
  "repo:ops/runbooks:write"
  "team:ops"
  "user:lee"
```

`Username` is the name Gelato records for you, and `Admin` says whether a principal makes you a server administrator. `Principals` lists every principal in the certificate, including any that Gelato does not read as a grant, such as `team:ops`.

## Repositories a certificate creates

Creating a repository, by `repo create`, `repo import` or a push to a path that does not exist yet, needs write access to its path: a server administrator, `access-level:write`, or `repo:<path>:write` for that path. Gelato does not record a certificate identity as the repository's owner, so the repository has no owning user. For [mirror pulls and remote pushes](remote-checks.md), Gelato treats such a repository as a server administrator's.

## Anonymous access still applies

The principals govern what a person may do once signed in over SSH. Gelato also serves Git without sign-in, as the server settings [`anon-access`](reference/ssh-command-reference.md#settings-anon-access) and [`allow-keyless`](reference/ssh-command-reference.md#settings-allow-keyless) allow: by default, anyone who can reach the HTTP server or the Git daemon may clone a public repository. A `none` principal does not stop that. Over SSH, Gelato lets in only certificates, so anonymous users never run SSH commands: creating a repository, or changing one or its settings, always needs a certificate. To keep a repository from people without a certificate, make it private with [`repo private`](reference/ssh-command-reference.md#repo-private), or lower `anon-access` for the whole server. [Clone over HTTP or the Git daemon](clone-over-http-or-git-daemon.md) shows what anonymous users can do.

## Where to go next

- [Run Gelato with OpenBao certificates](run-gelato-with-openbao.md) sets up the signing role and Gelato.
- [Push your first repository with a certificate](push-your-first-repository.md) shows principals at work on a demo server.
