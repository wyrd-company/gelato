---
gelato: patch
---

Creating, importing or renaming a repository refuses a name with a path segment before the last that ends in `.git`, in any letter case, such as `team.git/api`, and a name that still ends in `.git` once cleaned up, such as `api.git.git`: such a name would store the repository inside another repository's directory, or under a second name for another repository. A last segment ending in `.git` spelled in other letters, such as `manual.GIT`, stays a name of its own. A request for a name such as `api.git.git` finds no repository and creates none.
