---
gelato: patch
---

Git LFS uploads on SQLite queue object records so concurrent uploads can complete. If the server cannot look up credentials during an upload, it returns a server error.

Git HTTP treats expired access tokens in the `token` authorization scheme as invalid credentials, including on servers that allow anonymous access.
