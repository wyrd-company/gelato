---
gelato: patch
---

The reference documentation is generated from the source: the `gelato` command line, the SSH commands, every configuration setting with its environment variables, sources and precedence, and the NATS admin commands and repository events with their subjects, along with copies of the Go and TypeScript message definitions. The Go message package documents every message, field, action and event type. `gelato browse` shows that its path is optional, `repo commit` names its first argument `REPOSITORY`, and the help of `repo import --lfs` says that the flag is ignored: every import fetches Git LFS objects from `--lfs-endpoint`, or else from the remote, unless that is an SSH URL.
