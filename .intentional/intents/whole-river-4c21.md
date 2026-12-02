---
gelato: patch
---

A rename, a delete or an import that fails or is cancelled part way leaves the repository whole: either as it was, or removed with nothing left behind, so the same request can be made again. A rename or a delete whose webhook cannot be prepared or sent still completes, and the webhook failure is logged. A create, an import, a rename or a delete that the server stopped in the middle of is finished or undone when the server starts again, before it serves anything, when the repository is exactly as the stopped step leaves it; otherwise the server does not start, keeps the record of the change, and names the repository and what it found. While a change is unfinished, a create, import, rename or delete of the same repository or names is refused, and the record is kept for the next start. A push or a settings change made while a rename or a delete of the repository is under way waits for it.
