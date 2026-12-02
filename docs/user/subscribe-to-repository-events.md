---
title: Subscribe to repository events
product: gelato
order: 31
---

Gelato publishes a repository event over NATS each time it creates or imports a repository, a branch or a tag appears, a repository is renamed, a remote push succeeds, or a mirror pull brings in changes. This guide writes a Node.js program in TypeScript that prints them, with the npm package `@wyrd-company/gelato-messages`. The Go package, `github.com/wyrd-company/gelato/pkg/messages`, has the same types and helpers.

You need Node.js 22.18 or newer, which runs TypeScript files directly, and a Gelato server with NATS turned on, as in [Run Gelato with OpenBao certificates](run-gelato-with-openbao.md#connect-it-to-nats). Subscribing needs no certificate: anyone who may subscribe on the NATS server receives the events.

## Add the packages

In your project, add the message package and the NATS client:

```bash
npm install @wyrd-company/gelato-messages @nats-io/transport-node
```

The program below uses `await` at the top level, so the project's `package.json` needs `"type": "module"`.

## Print every event

Save this as `watch-events.ts`:

```ts
import { connect } from "@nats-io/transport-node";
import { decodeRepositoryEvent } from "@wyrd-company/gelato-messages";

const nc = await connect({ servers: "nats://localhost:4222" });

// Each event is published by repository and by type: subscribe to one of the
// two trees, or every event arrives twice.
const sub = nc.subscribe("gelato.events.type.>");
console.log("Waiting for repository events");

for await (const msg of sub) {
  const event = decodeRepositoryEvent(msg.data);
  console.log(event.type, event.repository, event.ref ?? "", event.actor ?? "");
}
```

Set `servers` to your NATS server, and replace `gelato` with the server's [`nats.subject_prefix`](reference/configuration-reference.md#natssubject_prefix) if it has another. Run it:

```bash
node watch-events.ts
```

Leave it running, and create a repository and push two branches to it from another terminal. The program prints one line per event: its type, repository path, ref, and the user who caused it. Events of scheduled mirror pulls name nobody.

```text
Waiting for repository events
repository.added events-demo  ada
branch.created events-demo refs/heads/main ada
branch.created events-demo refs/heads/feature ada
```

Gelato publishes with core NATS: a program receives only the events published while it is subscribed.

## Follow one repository or one event type

Each event goes out on two [NATS subjects](reference/nats-message-reference.md#subjects): one that starts with the repository path, and one that starts with the event type. Subscribe to the tree that matches what you follow:

| To receive | Subscribe to |
| --- | --- |
| Every event of the repositories under `platform/` | `gelato.events.repo.platform.>` |
| Every event of `platform/api` | `gelato.events.repo.platform.api.>` |
| Every `repository.added` event | `gelato.events.type.repository.added.>` |

A repository path becomes one subject token per segment, and characters other than letters, digits, `-` and `_` are encoded. Build the tokens with `repoSubjectTokens` instead of by hand:

```ts
import { repoSubjectTokens } from "@wyrd-company/gelato-messages";

const subject = ["gelato", "events", "repo", ...repoSubjectTokens("platform/web.app"), ">"].join(".");
// gelato.events.repo.platform.web%2Eapp.>
```

The [NATS message reference](reference/nats-message-reference.md#repository-events) lists each event type and the fields it sets.
