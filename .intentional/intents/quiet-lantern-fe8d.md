---
gelato: patch
---

Create missing parent directories when opening log.path or the hook log (log/hooks.log), and exit non-zero with the path error instead of panicking if opening the log file still fails.
