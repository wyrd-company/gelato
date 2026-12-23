---
gelato-messages: major
---

`RepositoryEvent.timestamp` is now typed as a `Date`, which is what `decodeRepositoryEvent` has always returned. It was typed as a `string`, so code such as `event.timestamp.slice(0, 10)` compiled and then failed when it ran.

TypeScript now reports code that uses the timestamp of an event as a string. Call `event.timestamp.toISOString()` where you need one. If you build events for `encodeRepositoryEvent`, pass a `Date`; it is encoded as a MessagePack timestamp, as Gelato does. The `timestamp` of an admin request is still an RFC 3339 string.
