# chainstack

The command-line interface for the [Chainstack](https://chainstack.com) Platform. Create
and manage projects, nodes and node access rules from a terminal, a script, CI, or an AI
agent.

chainstack follows [Semantic Versioning](https://semver.org). The `schema` field of every
JSON and YAML result, `chainstack/v1`, names the output contract: within a major version, a
field the CLI owns is never renamed or removed, and an exit code never changes meaning.
The CLI owns the results it builds itself: the `schema` label, list envelopes, dry runs,
delete results (`deleted.kind` and `deleted.id`), `version`, `auth login`, `auth status`
and `auth logout` apart from the `organization` they show, and the `warning`, `request` and
`error` lines on stderr. Of the API's results, it owns `creator` on nodes and projects, and
a node's fixed fields: `id`, `name`, `status`, `project`, `protocol`, `network`,
`blockchain`, `cloud`, `region`, `provider`, `type`, `role`, `archive`, `client`,
`created_at`, `auth_username`, `auth_password` and `auth_key`. Every other field comes from
the Platform API as it sends it: a node's endpoints and its other `details` keys, and the
fields of projects, access rules, deployment options and the organization.

## Install

macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/chainstack/cli/refs/heads/main/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/chainstack/cli/refs/heads/main/install.ps1 | iex
```

The installers put `chainstack` in `~/.local/bin` (Windows:
`%LOCALAPPDATA%\Programs\chainstack`). They download over HTTPS only and always check the
download's checksum. They also check its signature when [cosign](https://docs.sigstore.dev)
is installed, or its build attestation when the [GitHub CLI](https://cli.github.com) is
installed and logged in. Set `CHAINSTACK_REQUIRE_SIGNATURE=1` to fail unless the signature
is checked. Pass a version to install that one: `sh -s -- v1.0.0`.

Or download from [Releases](https://github.com/chainstack/cli/releases), and
[verify it](#verify-a-release):

- macOS: `chainstack_<version>_macOS_universal.tar.gz`, one binary for Apple silicon and
  Intel Macs.
- Linux: a package, as in `sudo apt install ./chainstack_<version>_linux_x86_64.deb`,
  `sudo dnf install ./…rpm` or `sudo pacman -U ./…pkg.tar.zst`; or the `.tar.gz`.
- Windows: `chainstack_<version>_windows_x86_64.zip`.

Each archive holds only the `chainstack` binary. Third-party licenses are in
`THIRD_PARTY_LICENSES.txt`, beside them.

## Quick start

Create an API key in the [Chainstack console](https://console.chainstack.com) under
Settings → API keys, then:

```sh
chainstack auth login            # paste the key at the prompt
chainstack auth status           # the key's organization

chainstack projects list
chainstack deployment-options list
chainstack nodes create --name my-node --project PR-123-456-789 --network ethereum-sepolia-testnet --wait
chainstack nodes get ND-123-456-789 --fields https_endpoint --show-credentials
```

Every command has `--help`, with its fields, flags and examples.

## In scripts, CI and agents

- **Output:** a table in a terminal, for people; JSON otherwise, for scripts and agents.
  `-o json|yaml|table|markdown` picks one; `--json` is short for `-o json`, and gets JSON
  even in a terminal; `--fields id,name` keeps only those fields. In `-o markdown`, values
  are escaped, so a name can't become an image, HTML or a link with hidden text where
  the table renders. A bare URL still shows as a link, and a renderer that turns URLs
  into links can percent-decode its label, so judge a URL in a value by its target, never
  by how its label reads.
- **Errors:** with JSON or YAML output, stderr is JSON lines: `{"warning"}`, `{"error"}`
  and, with `--verbose`, `{"request"}` objects. An error never repeats what was typed, in
  case it's an API key in the wrong place: it names the flag, never its value. As a
  backstop, all output has the API key in use replaced by `(redacted)`. A response over
  64 MiB isn't read: it's `response_too_large`, exit 2.
- **Ids:** pass them as chainstack prints them. An id has only letters, digits and `-`;
  anything else is refused with exit 1 before any request.
- **Exit codes:** 0 success; 1 fix the command or its input; 2 a transient or server
  error, safe to retry for reads; 4 a missing or rejected API key; 130 interrupted by
  Ctrl-C (a shell shows 143 after a SIGTERM). After 2 or 130, a write's error says
  whether it may have been made.
- **The key:** set `CHAINSTACK_API_KEY`, or pipe it in once with
  `chainstack auth login --api-key-stdin`. Never pass it as an argument.
  `CHAINSTACK_API_KEY` wins over a stored key; if it's rejected, unset it and remove it
  from your shell profile. A `CHAINSTACK_API_URL` other than the default gets a warning
  naming its host; plain `http://` to a machine other than localhost is refused, unless
  `CHAINSTACK_ALLOW_HTTP=1`.
- **Writes:** `--dry-run` runs the checks and prints the request and the organization it
  would change; deletes ask for confirmation in a terminal and need `--yes` elsewhere. A
  node's or project's name has at most 255 characters and something visible in it; any
  other name is refused with `invalid`, exit 1, before any request. An access rule's value
  its type can't take is refused before it's sent: an ip rule takes one address, not a
  range, and an origin rule no scheme, path or space; `update --value` refuses a rule of
  any other type. The API decides anything else.
- **Retries:** a create refuses a name already in use — a node's in its project, a
  project's, or an access rule's value on its node — and so does a rename. With
  `--reuse-existing` a create returns the existing one instead, so running the same
  create again — after a timeout, or in a re-run CI job — is safe. A node is returned
  only if it's on the network asked for; one with the name on another network is
  refused. Give each task its own name; `--allow-duplicate` makes a second one anyway.
  When an error with outcome `unknown` says to wait, wait a few minutes before checking:
  the API can take minutes to finish a create.
- **Deleting what a person made:** a node created in the console, rather than with an
  API key, also needs `--allow-console-created` to be deleted with `--yes` or without a
  terminal.

```sh
export CHAINSTACK_API_KEY=...   # from your CI's secret store
chainstack nodes list --json --fields id,name,status
```

## Verify a release

Each release's `checksums.txt` is signed keylessly with Sigstore by the release workflow,
and each archive and package has a GitHub build attestation. Release candidates up to
1.0.0-rc.3, built while the repository was private, have the signature but no build
attestation.
Download the files into one folder and run, in it:

```sh
VERSION=v1.0.0
cosign verify-blob checksums.txt \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/chainstack/cli/.github/workflows/release.yml@refs/tags/$VERSION" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository chainstack/cli \
  --certificate-github-workflow-trigger push
sha256sum --ignore-missing -c checksums.txt          # Linux
shasum -a 256 --ignore-missing -c checksums.txt      # macOS

gh attestation verify chainstack_${VERSION#v}_linux_x86_64.tar.gz --repo chainstack/cli \
  --cert-identity "https://github.com/chainstack/cli/.github/workflows/release.yml@refs/tags/$VERSION" \
  --source-ref "refs/tags/$VERSION" --deny-self-hosted-runners
```

The checksum line names your file followed by `OK`. On macOS use `shasum`: Apple's
`sha256sum` prints nothing and still succeeds when the file isn't there.

Each archive also has an SPDX SBOM (`<archive>.sbom.json`).

## Build from source

Needs Go (the version in `go.mod`).

```sh
make build    # bin/chainstack
make test     # go vet and go test -race
make lint     # golangci-lint
```

## What the CLI sends

`chainstack` talks only to the Chainstack API and sends no separate analytics. Each
request names the client, so Chainstack can count how its commands are used:

- a `User-Agent` such as `chainstack/1.0.0 cloud (darwin/arm64; ci) cmd/nodes-create
  agent/claude-code`: the version, OS and CPU, `ci` when the `CI` variable is set, the
  command (never its arguments or flag values), and the AI agent running it, when one is
  detected from the variables agents set or named in `AI_AGENT`. A tool that runs
  `chainstack` for its users can name itself in `CHAINSTACK_AGENT`;
- `Chainstack-Invocation-Id`: a random id for each run, so a command counts once however
  many requests it makes.

## Contributing

Issues and pull requests are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md).

## Security

Report vulnerabilities privately: see [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE)
