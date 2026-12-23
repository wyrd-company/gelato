---
gelato: patch
---

Gelato publishes the `repository.added` event for an imported repository only after the import has finished, including the Git LFS objects it was asked to fetch. An import that fails no longer publishes the event.
