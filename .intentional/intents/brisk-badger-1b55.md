---
gelato: patch
---

Users who sign in with an OpenBao SSH certificate can create repositories: by `repo create`, by pushing to a new name, by `repo import` and through NATS `repo.create`. Such a repository has no owning user, and what each certificate may do with it still comes from its principals. Creating or importing a repository needs a signed-in user: a request with no user, such as an anonymous HTTP push or an SSH login whose key belongs to no user, is refused as unauthorized, even when `anon-access` is `read-write` or `admin-access`. Before, such a request failed with a database error. Starting the server, or `gelato admin migrate`, upgrades the database so a repository may have no owner.
