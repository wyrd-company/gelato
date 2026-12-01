---
gelato: major
---

Update dependencies to address reachable Go and SSH vulnerabilities. Building Gelato from source now requires Go 1.27.4.

The SSH security update requires certificates to name at least one principal and refuses unsupported critical options such as `source-address`, even with an unrestricted range. This prevents a sign-in from ignoring a restriction Gelato cannot enforce.
