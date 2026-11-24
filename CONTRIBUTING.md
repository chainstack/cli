# Contributing to chainstack

Thanks for helping. Bug reports, fixes and small improvements are welcome. For a new
command or a change to existing output, open an issue first, so we can agree on the shape
before you write the code.

Report security problems privately, as [SECURITY.md](SECURITY.md) describes, not in an
issue.

## Reporting a bug

Open an issue with:

- `chainstack version -o json`
- your OS and shell
- the command you ran, and what you expected
- the output, with `--verbose` if the API is involved

Remove anything private first. `--verbose` never prints your API key, but node endpoints
and organization names can show up in output.

## Development

You need Go, at the version in `go.mod`, and `make`.

```sh
make build    # bin/chainstack
make test     # go vet and go test -race
make lint     # golangci-lint, at the version CI uses (see .github/workflows/ci.yml)
```

A change to `install.sh` or `install.ps1` needs `.github/scripts/test-install.sh` to pass
(Linux or macOS; it needs python3 and openssl). CI also runs `install.ps1` on Windows.

Tests run against fake API servers in-process; they never call the real Chainstack API.
To try a change against the API, use your own API key and an organization you're happy to
change, and name what you create so it's easy to find and delete.

The layout:

- `cmd/chainstack/cli`: the commands, their flags and help text.
- `cmd/chainstack/gendocs`: generates the command reference from the help text.
- `internal/chainstack`: the output, error, config and exit-code contract every command
  follows.
- `internal/cloudapi`: the HTTP client for the Chainstack Platform API.

## Making a change

- Keep `--help` complete: every command has a description and an example, and every flag
  states its default. A test checks this.
- JSON output is a contract. Don't rename or remove fields, or change exit codes, without
  an issue first.
- Add or update tests for what you change.
- Use [Conventional Commits](https://www.conventionalcommits.org) for commit messages, as
  in `fix: …` or `feat: …`.
- Sign your commits: `main` accepts only verified signatures. GitHub's guide:
  [signing commits](https://docs.github.com/en/authentication/managing-commit-signature-verification/signing-commits).

## Pull requests

Open the pull request against `main`. CI runs `lint`, `test` and `build`, and all three
must pass. A maintainer reviews it.

## License

By contributing, you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE), the same as the project.
