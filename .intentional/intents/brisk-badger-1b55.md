---
gelato: patch
---

Users who sign in with an OpenBao SSH certificate can create repositories: by `repo create`, by pushing to a new name, by `repo import` and through NATS `repo.create`. Such a repository has no owning user, and what each certificate may do with it still comes from its principals. Starting the server, or `gelato admin migrate`, upgrades the database so a repository may have no owner.
