---
gelato: patch
---

Creating, importing or renaming a repository refuses a name with a path segment that ends in `.git`, in any letter case, such as `team.git/api` or `api.git.git`: such a name would store the repository inside another repository's directory, or under a second name for another repository. A request for a name such as `api.git.git` finds no repository and creates none.
