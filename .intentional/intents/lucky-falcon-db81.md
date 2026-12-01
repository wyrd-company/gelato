---
gelato: patch
---

On both public and private repositories, a collaborator's assigned access level is no longer raised to the `anon-access` level. Changes to a repository's visibility, hidden flag, mirror flag, description and project name apply to the next request, on every server that shares the database. The repository visibility webhook is sent once for each change of visibility, and no longer when visibility is set to the value it already has. Setting the visibility of a repository that does not exist reports that it was not found. When a repository cannot be read, a request for it is refused rather than treated as a request for a repository that does not exist.
