# Changelog

All notable changes to chainstack are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html): from 1.0.0, a field the CLI
owns is never renamed or removed from the JSON output, and an exit code never changes
meaning, without a new major version.
The CLI owns the results it builds itself: the `schema` label, list envelopes, dry runs,
delete results (`deleted.kind` and `deleted.id`), `version`, `auth login`, `auth status`
and `auth logout` apart from the `organization` they show, and the `warning`, `request` and
`error` lines on stderr. Of the API's results, it owns `creator` on nodes and projects, and
a node's fixed fields: `id`, `name`, `status`, `project`, `protocol`, `network`,
`blockchain`, `cloud`, `region`, `provider`, `type`, `role`, `archive`, `client`,
`created_at`, `auth_username`, `auth_password` and `auth_key`. Every other field comes from
the Platform API: a node's endpoints and its other `details` keys, and the
fields of projects, access rules, deployment options and the organization.

## [1.0.1] - 2026-12-11

### Security

- Built with Go 1.26.12, which fixes three vulnerabilities in Go 1.26.11's `net/http`:
  an HTTP/2 connection through an HTTPS proxy pooled under the wrong host
  ([GO-2026-7049](https://pkg.go.dev/vuln/GO-2026-7049)), and excessive CPU use on
  internationalized host names ([GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051)) and
  on many trailers ([GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052)). Upgrade the
  way you installed it: run the installer again, install the new `.deb`, `.rpm` or Arch
  package, or replace the binary from the new archive. Then run `chainstack version` from
  the shell or job that uses it, and check that it reports 1.0.1.

## [1.0.0] - 2026-12-11

The first release of chainstack, the command-line interface for the Chainstack Platform.

### Added

- `auth login`, `logout` and `status` (alias `whoami`): an API key from the console, checked
  and stored in `~/.config/chainstack/config.yaml` (mode 0600), or `CHAINSTACK_API_KEY`.
  Every command warns when `CHAINSTACK_API_KEY` overrides a different stored key. In a
  terminal, `auth login` prompts even when `CHAINSTACK_API_KEY` is set, so an exported key
  that no longer works doesn't block signing in.
- `nodes list`, `get`, `create`, `update` and `delete`. `create --network ethereum-mainnet`
  makes a Global Node; `--wait` waits until it's running; `--reuse-existing` makes running
  the same create again safe. It returns an existing node only if it runs on the network
  asked for, as the same kind of node; one with the name on another network is refused as
  a duplicate, in the dry run too. Deleting a node created in the console, rather than with an
  API key, needs `--allow-console-created` outside a terminal.
- `projects list`, `get`, `create`, `update` and `delete`.
- A node or project create the API didn't confirm — no answer within 2 minutes, a dropped
  connection, a server error — is looked for, for up to 2 more minutes, before the CLI says
  what to do; `nodes create --allow-duplicate` doesn't look. It says the create probably
  wasn't made only when the search ran its course and its last look worked. A search that
  Ctrl-C ended exits 130. When nothing with the name had appeared, it, and a search whose
  last look failed, say whether it was made isn't known and to check again in a few minutes;
  when something had, they name it and say to check it instead of running create again.
- `creator` on nodes and projects says who made one: its id, its kind (`api_key`,
  `console` or `unknown`) and, for an API key, the key's name. The API also sends the
  person's email and name; the CLI never shows them, so output pasted into a chat or kept
  in a CI log carries no personal data.
- `deployment-options list`: what the organization can deploy, by network.
- `access-rules list`, `get`, `create`, `update`, `delete` and `set-status`, with warnings
  about what a change opens or closes. A rule's value is checked before it's sent,
  `--dry-run` included — by `create` before any request, by `update` once it has read the
  rule's type: an ip rule takes one IPv4 or IPv6 address, not a range; an origin rule takes
  a host name, `*.` and a host name, or `*`, with no scheme, path or space. `update --value`
  also refuses a rule whose type isn't ip or origin. The API decides anything else, such as
  a port.
- Output as a table in a terminal and JSON otherwise; `-o yaml` and `-o markdown`;
  `--fields` to pick fields. Every JSON and YAML result carries
  `"schema": "chainstack/v1"`. Every list returns all rows; `--limit` caps them. In
  `-o markdown`, values are escaped, so what someone typed can't become an image, HTML or a
  link with hidden text where the table renders. A bare URL still shows as a link, and a
  renderer that turns URLs into links can percent-decode its label, so a URL in a value is
  judged by its target, never by how its label reads.
- Errors as one JSON line on stderr with JSON output, each with a code and a hint; exit
  codes 0 (success), 1 (fix the command), 2 (transient; reads are safe to retry),
  4 (a missing or rejected API key) and 130 (interrupted by Ctrl-C, or 143 after a
  SIGTERM, saying whether a write that was sent may have been made).
- `--dry-run` on every write: the checks, the request, and the organization it would
  change; confirmation before every delete and deactivation.
- Creates and renames refuse a name already in use — a node's in its project, a project's,
  an access rule's value on its node. `--reuse-existing` returns the existing one from a
  create; `--allow-duplicate` goes ahead anyway.
- A node's or project's name is checked before any request, `--dry-run` included: at most
  255 characters, as the API takes, and at least one visible character. A name of only
  spaces, zero-width characters, Hangul fillers, blank Braille or object replacement
  characters is refused.
- `completion` takes one of bash, zsh or fish, and its refusal of anything else doesn't
  repeat what was typed.
- A response from the API is read up to 64 MiB, counted decompressed; past that, reading
  stops with `response_too_large` (exit 2), so a broken server or proxy can't exhaust
  memory.
- The API key goes only where it should. A `CHAINSTACK_API_URL` other than the default gets
  a warning naming its host, and plain `http://` to a machine other than localhost is
  refused before the key is sent, unless `CHAINSTACK_ALLOW_HTTP=1` opts in.
- Errors never repeat what was typed, which may be an API key in the wrong place: an unknown
  flag is named only when it's lowercase letters and dashes, as real flags are, and
  otherwise says `unknown flag`, with the closest real flag in the hint either way; a bad `-o` value or
  `--fields` entry is named by its flag and position; a config file that can't be parsed
  gives its line, never its content. A mistyped command name, or a `--network` that matches
  nothing, is still shown when it looks like one: it can't be an API key, which always has a
  `.`. As a backstop, all output has the key in use, and its part after the dot, replaced
  by `(redacted)`, whatever printed it: a message from the server, a dry run's request body.
- Ids are checked before any request: only letters, digits and `-`, as the Platform's ids
  are. An id with `/`, `..` or anything else that could change the request's path is
  refused with exit 1, and the error doesn't repeat it.
- `show` as an alias of every `get`; `chainstack --version`.
- A network name that matches nothing gets the close names, in `deployment-options list
  --network` and `nodes create --network`.
- Shell completion for bash, zsh and fish.
- No separate analytics: each request's `User-Agent` names the version, OS, the command and,
  when one is detected, the AI agent running it, and a `Chainstack-Invocation-Id` header
  groups one run's requests.
- Installers for Linux, macOS and Windows that download over HTTPS only and check the
  checksum, and the Sigstore signature or GitHub build attestation when cosign or the
  GitHub CLI is installed. A `CHAINSTACK_DOWNLOAD_URL` mirror must start with `https://`,
  or `http://`, which then needs the signature; anything else is refused before any
  download.
- Release files named for the systems they're for (`macOS_universal`, `linux_x86_64`,
  `windows_arm64` and so on), each archive holding only the binary, and `.deb`, `.rpm` and
  Arch Linux packages.

[1.0.1]: https://github.com/chainstack/cli/releases/tag/v1.0.1
[1.0.0]: https://github.com/chainstack/cli/releases/tag/v1.0.0
