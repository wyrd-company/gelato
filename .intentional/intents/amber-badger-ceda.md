---
gelato: patch
---

SSH commands that create a repository, or change a repository or its settings, need an account, a certificate identity or a configured admin key, whatever `anon-access` is set to. Anonymous callers keep Git access and the repository commands that only read, as `anon-access` sets them. A configured admin key makes its holder a server administrator for every repository command, also when the key belongs to no account; a repository created or imported with such a key has no owner, and the webhook deliveries for its changes have an empty sender (ID 0, no username). An SSH command that fails unexpectedly exits with status 1 and reports `Error: internal server error`, and the server logs the failure.
