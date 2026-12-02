---
gelato: patch
---

A rename, a delete or an import that fails or is cancelled part way leaves the repository whole: either as it was, or removed with nothing left behind, so the same request can be made again. A rename or a delete whose webhook cannot be prepared or sent still completes, and the webhook failure is logged.
