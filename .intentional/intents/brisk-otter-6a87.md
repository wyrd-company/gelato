---
gelato: major
---

Update dependencies to address reachable Go and SSH vulnerabilities. Building Gelato from source now requires Go 1.27.4.

The SSH security update requires certificates to name at least one principal and refuses unsupported critical options such as `source-address`, even with an unrestricted range. This prevents a sign-in from ignoring a restriction Gelato cannot enforce.

The update also drops DSA (`ssh-dss`) keys. Gelato skips unreadable stored keys with a warning so supported keys and access tokens can still be used. Administrators can remove a skipped key by its logged ID with `user remove-pubkey USERNAME --id KEY_ID`.
