---
gelato: patch
---

Custom hooks in the data directory's hooks folder now decide whether pushed updates are accepted. A custom pre-receive hook applies to the whole push: when it fails or cannot start, the push is rejected. A custom update hook applies to each ref: when it fails or cannot start, the update of that ref is rejected. The hook's output reaches the pusher, followed by a fixed message, and the details go to the server log. Gelato's webhooks, repository events and remote pushes for a ref follow the custom decision for that ref. A failing custom post-receive or post-update hook is reported to the pusher, and the push stays accepted.
