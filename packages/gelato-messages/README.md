# Gelato messages

TypeScript types and MessagePack codecs for Gelato's NATS admin commands and repository events.

```sh
npm install @wyrd-company/gelato-messages
```

The package exports the request and event types, helpers for building NATS subjects, and functions for encoding and decoding messages. Use `adminPayloadBytes` to produce the JSON bytes to sign before encoding an admin envelope.

See the [Gelato documentation](https://wyrd.foo/tools/gelato) for the message contracts and administration guides.
