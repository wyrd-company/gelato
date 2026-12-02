---
title: How admin commands and repository events work
product: gelato
order: 32
---

Gelato talks to other services over NATS in two directions. Services send it admin commands, which manage repositories, and Gelato publishes repository events, which report what changed. This page explains how each works and why.

## Admin commands carry their own authority

Anyone who can publish on a NATS subject could send Gelato a command, so Gelato does not trust the NATS connection to say who sent one. Each admin command carries its own proof instead, in an admin envelope:

- the request, as JSON bytes;
- an SSH signature over exactly those bytes;
- the OpenBao-signed SSH certificate of the key that made the signature.

Gelato checks that OpenBao signed the certificate and that it is valid now, that one of its certificate principals makes it a server administrator, that the signature matches the certificate's key, and that the command arrived on its action's subject. A service therefore needs the same kind of credential as a person: a key, and a certificate that OpenBao signed for it. Revoking the service's access needs no change in Gelato or NATS: let its certificate expire, and stop OpenBao from signing a new one.

The signature covers the JSON bytes as sent, not a copy Gelato rebuilds, so a client signs what it serialises and sends those same bytes. The envelope around them is MessagePack.

## Old and repeated commands are refused

A signed command stays valid as long as its certificate does, so a copy of one could be sent again. Gelato refuses a command whose `timestamp` is further from its clock than [`nats.request_max_skew`](reference/configuration-reference.md#natsrequest_max_skew), five minutes by default, and remembers each `requestId` for that long, refusing it a second time. The client's and the server's clocks must therefore agree to within that window, and every command needs a new `requestId`.

Each Gelato server remembers the request IDs it has handled itself.

## One server answers each command

Gelato servers receive admin commands as a NATS queue group, named by [`nats.admin_queue`](reference/configuration-reference.md#natsadmin_queue). When several servers share the group, NATS hands each command to one of them, which acts on it and sends the admin response to the command's reply subject. Each of those servers needs its own data path and database, since one server uses a data path at a time, so each holds its own repositories, and a command acts on the repositories of the server that receives it. A command sent without a reply subject is still carried out, and a failure reaches only the server log. Each server handles its admin commands one at a time, so a `repo.create` that imports a repository delays the commands after it until the import ends. [`remote_fetch.timeout`](reference/configuration-reference.md#remote_fetchtimeout) bounds the import's checks of its remote, its wait for a create, delete or rename of the same name to finish, and its work over the network, and an import that reaches it answers `import timed out after` and the limit. Registering the new repository, or removing what a stopped import created, comes on top of the limit, so the delay can run past it.

Gelato subscribes to `<prefix>.admin.repo.*`, where `<prefix>` is [`nats.subject_prefix`](reference/configuration-reference.md#natssubject_prefix), `gelato` by default. The `*` matches exactly one token, so a command on `gelato.admin.repo.create` or `gelato.admin.repo.tag` reaches Gelato, and one on `gelato.admin.repo.create.now` does not. Gelato runs a command only when it arrives on the subject of the action its signed payload names, the subject the packages' `AdminSubject` helpers build: a `repo.create` payload sent to `gelato.admin.repo.tag` is refused with `payload action does not match the subject`, and nothing changes. Gelato makes this check after the certificate, signature and `requestId` checks, so a refused command has still used up its `requestId`. NATS publish permissions on the action subjects can therefore limit which actions a service may run. They narrow an administrator certificate; they do not replace it, since the certificate is still what lets a service run any action at all.

## Commands name repositories as Git URLs do

A command's `repository`, and a rename's `newName`, are repository paths, and Gelato reads them as it reads the path of a Git URL: it takes off a trailing `.git` and any slash at either end, so `platform/api.git` names `platform/api`. A new repository's path follows the same rules as with `repo create` over SSH: `repo.create` and `repo.rename` refuse a new path with a segment before the last that ends in `.git`, in any letter case, or one that still ends in `.git` once that `.git` is taken off, such as `platform/api.git.git`. In `repo.branch`, `repo.tag` and the path a `repo.rename` starts from, a path that still ends in `.git` once that `.git` is taken off names no repository.

## Repository events are published twice

Gelato publishes each repository event on two subjects: one that starts with the repository path, and one that starts with the event type. A repository path can have any number of tokens, and the NATS wildcard that matches the rest of a subject, `>`, can only end one, so the two orders serve two kinds of subscriber: one that follows a group of repositories, with `gelato.events.repo.platform.>`, and one that follows a kind of change everywhere, with `gelato.events.type.branch.created.>`. A subscriber that takes both trees receives each event twice; the event's `id` is the same in both.

Events go out on core NATS, as they happen. A subscriber that is not connected misses them. A service that must see every event can have NATS JetStream keep them, with a stream on one of the two trees.

## The packages keep both sides typed

The Go package `github.com/wyrd-company/gelato/pkg/messages` is the definition Gelato itself uses, and the npm package `@wyrd-company/gelato-messages` mirrors it for TypeScript. Both give the request, envelope, response and event types, the MessagePack encoding and the subject helpers, so a client does not build subjects or field names by hand. The [NATS message reference](reference/nats-message-reference.md) is generated from the Go definitions, and links copies of both.

To try them, [send an admin command](send-admin-commands.md) or [subscribe to repository events](subscribe-to-repository-events.md).
