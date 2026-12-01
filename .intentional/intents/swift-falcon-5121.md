---
gelato: patch
---

A custom pre-receive or update hook in the data directory's hooks folder that fails now rejects the push, and its output reaches the pusher. Webhooks, repository events and remote pushes follow only the updates those hooks allow. A failing custom post-receive or post-update hook is reported to the pusher, and the push stays accepted.
