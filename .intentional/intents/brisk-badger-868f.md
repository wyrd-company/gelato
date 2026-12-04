---
gelato: major
gelato-docs: minor
---

Gelato now checks the connection it uses to fetch OpenBao's SSH CA public keys more strictly, and can trust several CA keys so you can rotate the CA without refusing certificates that have not expired. [Run Gelato with OpenBao](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/).

**Upgrade checks.** Gelato now needs TLS 1.3 to reach OpenBao, does not follow redirects from the public key endpoint, and refuses a public key URL with a user name or password in it. It refuses a response over 64 KiB, or one with any line that is not a plain SSH public key or a `#` comment, instead of keeping the keys before the bad line. Any of these stops Gelato at startup; while it runs, Gelato logs the error and keeps the keys it had. The default `openbao.public_key_url` is now `https://openbao:8200/v1/ssh/public_key`. A negative `openbao.request_timeout` is refused, and `0` means the default, 5s.

**Private certificate authorities.** Set `openbao.ca_cert_path` to a PEM file to trust your own certificate authority, in place of the system's, for OpenBao's TLS certificate.

**CA rotation.** List more SSH CA public key endpoints, such as `/v1/ssh/issuer/<issuer>/public_key`, in `openbao.additional_public_key_urls`. Gelato trusts every key at `openbao.public_key_url` and those URLs, and keeps its current keys if any of them fails. It logs the SHA-256 fingerprints of the keys it adds and removes. [Rotate the certificate authority](https://wyrd.foo/docs/gelato/run-gelato-with-openbao/#rotate-the-certificate-authority).
