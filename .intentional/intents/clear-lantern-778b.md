---
gelato: minor
---

Gelato can sign in to NATS with a `.creds` file (user JWT and NKey seed). `nats.creds.file` names the file, and `nats.creds.vault` names an OpenBao or Vault KV version 2 secret that holds its content, read over HTTPS or a Unix socket, with a token from a file or none. Gelato reads the credentials again each time it connects to NATS, so rotating them needs no restart.
