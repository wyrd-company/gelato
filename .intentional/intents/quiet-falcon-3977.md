---
gelato: minor
---

Repository imports, mirror syncs and remote pushes stop after a time limit, so a remote that accepts the connection and then stops answering cannot hold them. The new `remote_fetch.timeout` setting (10 minutes by default; zero means the default) is the longest an import may take, its clone and any LFS fetch together, over SSH or NATS, and the longest a mirror sync of one repository may take, its LFS objects included. An import that reaches the limit answers `import timed out after <limit>` and leaves no repository, directory, LFS objects or LFS records behind. A mirror sync that reaches it is logged as stopped and runs again at the next scheduled sync. `remote_push.timeout` now covers the whole remote push, waiting for a running mirror sync of the repository included. At a limit, Gelato stops git together with the ssh or HTTP helper processes git started, which before kept running while the remote held the connection.

What to change: to import or mirror repositories that take longer than 10 minutes to fetch, raise `remote_fetch.timeout`.
