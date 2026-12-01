---
gelato: patch
---

On a private repository a collaborator has exactly the access level they were given: the `anon-access` setting no longer raises it, so a `no-access` collaborator cannot read the repository and a `read-only` collaborator cannot push. Changes to a repository's visibility, hidden flag, mirror flag, description and project name apply to the next request, on every server that shares the database. The repository visibility webhook is sent once for each change of visibility, and no longer when visibility is set to the value it already has. Setting the visibility of a repository that does not exist reports that it was not found. When a repository cannot be read, a request for it is refused rather than treated as a request for a repository that does not exist.
