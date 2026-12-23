---
gelato-docs: patch
---

The TypeScript definitions in the NATS message reference give the `timestamp` of a repository event as a `Date`, which is what `decodeRepositoryEvent` returns.
