---
gelato: patch
---

Git LFS HTTP requests are authorized by their route: uploading an object or taking a lock needs write access to the repository, and a server with LFS turned off answers not found on every LFS route. LFS object IDs that are not SHA-256 hex digests are refused, over HTTP and SSH, before LFS storage is used, and LFS storage refuses any path outside its directory. Looking up or unlocking an LFS lock by ID finds only locks in the repository named in the request; a lock from another repository reads as not found.
