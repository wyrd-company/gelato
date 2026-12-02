---
gelato: patch
---

A repository is created, imported or renamed only onto a repository directory that does not exist yet, also when creates race. A directory with no repository behind it counts as taken: nobody but a server admin can reach its name, and nothing can be created under it, renamed to it or pushed to it. So the name of a repository being imported is taken until the import finishes, and on a file system that ignores letter case a name that differs from an existing repository's only in case is refused.
