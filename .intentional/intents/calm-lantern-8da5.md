---
gelato: patch
---

The demo stack in `docker-compose.yml` keeps its SSH certificate authority when `docker compose up` runs again while OpenBao is still running. Before, the setup job made a new authority each time, and Gelato refused every certificate signed before it.
