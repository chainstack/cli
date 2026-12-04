# Security policy

## Reporting a vulnerability

Please don't open a public issue for a security problem. Email
[security@chainstack.com](mailto:security@chainstack.com) instead.

Include the version (`chainstack version`), your OS, what you ran, and what happened.
Never include your API key: no one at Chainstack will ask for it.

Chainstack also runs a bug bounty on
[HackenProof](https://hackenproof.com/programs/chainstack). If what you found is in
that program's scope, such as an issue in api.chainstack.com, report it there to be
eligible for a reward; the program's rules apply.

## Supported versions

Security fixes go into the latest release. chainstack is in public beta (0.x), so
upgrade to the latest version to get them.

## How chainstack handles your API key

- The key is stored in `$XDG_CONFIG_HOME/chainstack/config.yaml`, otherwise
  `~/.config/chainstack/config.yaml`, readable only by you (mode 0600).
- `CHAINSTACK_API_KEY` overrides the stored key.
- It's sent only to the configured API URL, in the `Authorization` header. The
  default URL is HTTPS. A `CHAINSTACK_API_URL` that points elsewhere gets a warning
  naming the host, and one with plain `http://` to a machine other than localhost is
  refused before anything is sent, unless `CHAINSTACK_ALLOW_HTTP=1` is set. A redirect
  to another host is refused, and `--verbose` never shows headers.
- Output shows only the key's public prefix, the part before the dot. As a backstop,
  everything written to stdout and stderr has the key in use, and its part after the
  dot, replaced by `(redacted)`: a message the server sent back, a dry run's request
  body with the key typed as a name, anything.

## Verifying a release

Every release's `checksums.txt` is signed with Sigstore, and each archive has a
GitHub build attestation. See [Verify a release](README.md#verify-a-release).
