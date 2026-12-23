# Changelog

## 0.2.0

### Breaking

- `RepositoryEvent.timestamp` is now typed as a `Date`, which is what `decodeRepositoryEvent` has always returned. It was typed as a `string`, so code such as `event.timestamp.slice(0, 10)` compiled and then failed when it ran.
  
  TypeScript now reports code that uses the timestamp of an event as a string. Call `event.timestamp.toISOString()` where you need one. If you build events for `encodeRepositoryEvent`, pass a `Date`; it is encoded as a MessagePack timestamp, as Gelato does. The `timestamp` of an admin request is still an RFC 3339 string.

## 0.1.0

### Breaking

- The first release of Gelato Messages supports TypeScript integrations with Gelato over NATS. Install `@wyrd-company/gelato-messages@0.1.0` with npm. The package provides types for repository administration requests, signed admin envelopes, replies and repository events, plus MessagePack codecs and subject helpers.
  
  Gelato runs admin commands only when the OpenBao-signed SSH certificate carries a server-administrator principal, such as `role:admin`. Without one, Gelato replies `admin principal is required`. [Send an admin command](https://wyrd.foo/docs/gelato/send-admin-commands/).
  
  Use `adminPayloadBytes` to obtain the exact JSON bytes to sign with the certificate's key. Encode the envelope with `encodeAdminEnvelope` and send it to the subject returned by `adminSubject` for the signed action. Decode the reply with `decodeAdminResponse`. Use `decodeRepositoryEvent` in subscribers. A push event can identify its authenticated pusher in `actor`, while a scheduled mirror pull omits it. [Read the NATS message reference](https://wyrd.foo/docs/gelato/nats-message-reference/).
