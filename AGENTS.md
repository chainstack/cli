<!-- Maintainers: keep this short, and every rule checkable against a diff. Name only
functions, tests and files that exist, and check them when you edit. Review bots read
this file from the default branch, so a change here applies to reviews after it merges.
Add a rule when an agent repeats a mistake; remove one that changes nothing. -->

# AGENTS.md

`chainstack` is a Go CLI for the Chainstack Platform API. People, scripts, CI and AI agents
run it, so its output, errors and exit codes are a contract. Layout and workflow are in
[CONTRIBUTING.md](CONTRIBUTING.md).

## Commands

```sh
make test     # go vet ./... and go test -race ./...
make lint     # golangci-lint run ./...; CI pins the version in .github/workflows/ci.yml
make build    # bin/chainstack
go test ./cmd/chainstack/cli -run TestHelp_EveryCommandMeetsTheBar   # one test
.github/scripts/test-install.sh   # install.sh, end to end, on Linux or macOS
```

CI also runs `install.ps1` in Windows PowerShell 5.1 and PowerShell 7
(`.github/scripts/test-install.ps1`), and BusyBox's wget on Linux.

Tests run against in-process fake API servers (`newFakeAPI`).

## Boundaries

**Always**
- Run `make test` and `make lint` before calling a change done.
- Add or update a test with every behavior change.
- When commands, flags, output or exit codes change, update `README.md`, `CHANGELOG.md`
  under `[Unreleased]`, and `skills/chainstack-cli/SKILL.md` (what agents read to drive
  the CLI) in the same change.
- Write Conventional Commits (`fix: …`), signed, with the rationale in the message rather
  than in long code comments.

**Ask first** (these need agreement, in an issue, before the code)
- Renaming or removing a JSON field, or changing what an exit code means.
- A new command, or a change to existing output.
- A new dependency.
- Sending anything new to the API: a header, a User-Agent token, a field.
- A separate, opt-in check against the live API.

**Never**
- Show the API key, or anything that could be one, in output, errors, `--verbose` or test
  fixtures.
- Retry a write.
- Make `make test` call the real API. Tests use the fake servers.
- Name internal tickets, hosts, repositories, chat channels or people in files, commits or
  pull requests. This repository is public.

## Review rules

Check every diff against these.

1. **Errors never repeat input.** pflag's messages echo what was typed, and that can be the
   key (`--api-key-stdin=<key>`). Flag errors go through `flagErrorMessage`;
   `TestFlagErrors_AValueGivenToAFlagIsNotRepeated` covers it.
   ```go
   return chainstack.Invalid(err.Error(), flagHint(cmd, err))         // wrong: may hold the key
   return chainstack.Invalid(flagErrorMessage(err), flagHint(cmd, err)) // right: name and type only
   ```
2. **The key goes only to the configured API URL,** in `Authorization`. A redirect to
   another host is refused (`internal/cloudapi/client.go`). No new ways to pass the key as
   an argument: `auth login --api-key` exists, marked unsafe.
3. **The output contract holds.** Exit codes: 0 ok, 1 fix the command, 2 transient or
   server, 4 API key, 130 interrupted; no new ones. A failure is a `*chainstack.Error` with
   a code and a message, and a hint when there's a fix. Warnings and errors go to stderr,
   as JSON lines with `-o json|yaml`; stdout carries only the result. Text from the API
   reaches a terminal through `terminalSafe`.
4. **Writes check first.** Every create and rename refuses a name in use, unless
   `--reuse-existing` or `--allow-duplicate`. `--dry-run` sends no write. Deletes prompt in
   a terminal and need `--yes` elsewhere; deleting a console-created node with `--yes`, or
   without a terminal, also needs `--allow-console-created`.
5. **A lost answer is reported, not retried.** After a timeout, a server error or Ctrl-C, a
   write's error says whether it may have been made, with the resource id when known.
6. **Ctrl-C cancels.** Commands use the context cobra passes them, never a new
   `context.Background()`, and prompts and waits return when it's cancelled.
7. **Nothing new leaves the machine unannounced.** The User-Agent carries the version, OS,
   command name and detected agent, never arguments or flag values
   (`internal/cloudapi/useragent.go`). Sending anything new updates the README's "What the
   CLI sends" in the same change.
8. **Help meets the bar:** a Short, a Long and an Example for every command, and a default
   in every flag's usage (`TestHelp_EveryCommandMeetsTheBar`).
9. **The installers stay https-only and fail closed.** Every download, and every redirect,
   is https; a wget that doesn't check certificates is refused; a missing or failed
   signature check never passes silently once a tool to check it is there. Each refusal
   has a case in `test-install.sh` and `test-install.ps1`.
10. **Tests pass on Windows.** Skip Unix file-mode checks there, and set `USERPROFILE` as
   well as `HOME` when a test touches the config.

## Review notes

Not findings:
- Formatting, or anything `.golangci.yml` already checks.
- Lines the change didn't touch.
- Two concurrent creates both passing the duplicate check: the check is client-side, and
  the README tells each task to use its own name.
- The one retry a GET gets on a 429 with a short `Retry-After`.
