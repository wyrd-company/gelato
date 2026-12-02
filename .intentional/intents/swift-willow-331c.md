---
gelato: patch
---

Admin commands must arrive on their action's subject: Gelato refuses a command whose signed action is not the one its subject names, so NATS subject permissions can limit which actions a client may run.
