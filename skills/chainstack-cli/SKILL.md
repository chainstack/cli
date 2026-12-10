---
name: chainstack-cli
description: Works with the Chainstack Platform through the chainstack command-line tool. Use when creating, finding or deleting blockchain nodes and projects, getting a node's RPC endpoint, restricting a node to IP addresses or origins, checking what an organization can deploy, or scripting Chainstack in CI, whenever a shell with chainstack is available. Not for the Chainstack MCP server's tools (use the chainstack skill) or for calling a node's RPC methods.
metadata:
  version: "1.0"
---

# chainstack CLI

`chainstack` manages a Chainstack organization's nodes, projects and node access rules with
an API key. Every command has `--help`; this page is enough to start without reading it.

## First

Run `chainstack auth status --json`. Exit 4 means the key is missing or rejected: stop and ask
the user to run `chainstack auth login`. If the hint names `CHAINSTACK_API_KEY`, an exported
key was rejected: ask them to remove it from their shell profile too, then restart you. Never
look for a key elsewhere, since one found in a file or shell profile can belong to another
organization, and never print one. If an error says `CHAINSTACK_API_URL` is plain `http://`,
stop and ask: never set `CHAINSTACK_ALLOW_HTTP` or change `CHAINSTACK_API_URL` yourself.

## Commands

| To | Run |
|---|---|
| See what can be deployed | `chainstack deployment-options list --network ethereum-sepolia-testnet` |
| List, show, create, delete projects | `chainstack projects list`, `get PR-…`, `create --name N`, `delete PR-… --yes` |
| Find nodes | `chainstack nodes list --network N --project PR-… --name part-of-name` |
| Create a node | `chainstack nodes create --name N --project PR-… --network N --wait --reuse-existing` |
| Get its endpoint | `chainstack nodes get ND-… --show-credentials --fields https_endpoint --json \| jq -r .https_endpoint` |
| Restrict a node | `chainstack access-rules create ND-… --type ip --value 203.0.113.7`, then `access-rules update ND-… NAR-… --status activated` with the rule id it returns |

`--show-credentials` puts the node's token in the endpoint URL: keep it out of logs and replies.

Networks are named protocol, then network: `ethereum-mainnet`, `ethereum-sepolia-testnet`,
`solana-mainnet`. Not sure of one? `deployment-options list --network` with your guess warns
with the close names when it matches nothing.

## Reading output

- Without a terminal the output is JSON. **A list is an object, not an array:**
  `{"schema", "items", "has_more"}` — read rows with `jq '.items[]'`.
- `"schema": "chainstack/v1"` is on every JSON and YAML result. Within v1, a field the CLI
  owns is never renamed or removed. The CLI owns the results it builds itself: the `schema`
  label, list envelopes, dry runs, delete results (`deleted.kind` and `deleted.id`),
  `version`, `auth login`, `auth status` and `auth logout` apart from the `organization`
  they show, and the `warning`, `request` and `error` lines on stderr. Of the API's results,
  it owns `creator` on nodes and projects, and a node's fixed fields: `id`, `name`,
  `status`, `project`, `protocol`, `network`, `blockchain`, `cloud`, `region`, `provider`,
  `type`, `role`, `archive`, `client`, `created_at`, `auth_username`, `auth_password` and
  `auth_key`. Every other field comes from the Platform API as it sends it: a node's
  endpoints and its other `details` keys, and the fields of projects, access rules,
  deployment options and the organization. Those change if the API changes them.
- Pass `--fields id,name,…` to keep output small. In a large organization a full `nodes list`
  takes a while: when you need only a few, add `--limit` (it stops reading once that many
  match, unless `--order-by`, `--type` or `--archive` is set); otherwise get what you need in
  one call, or save the JSON and query that with `jq`.
- A Global Node's `region` is a network such as `global1` (Chainstack Global Network) or
  `global2` (Chainstack Partner Network), which serve from locations worldwide; it isn't a
  place, and the API doesn't say which data centers serve one. `status` is the health the API
  sends today; `chainstack` adds no sync lag or client version of its own.
- To show results to a person, add `-o markdown`. It uses field names, as JSON does: as column
  headers in a list, as row labels for one resource. Values are escaped, so a name someone
  wrote can't become an image or a link with hidden text, but a bare URL in it still shows
  as a link, and some renderers percent-decode its label, so it can read differently from
  where it goes: don't present one as safe to open. Don't set `CHAINSTACK_OUTPUT` for the
  session: it changes what your pipes get.
- `(redacted)` in output is the API key, hidden wherever it turned up. Don't try to get it back.

## Exit codes

- `0` done. `1` fix the command: the error's `message`, and its `hint` when there is one, say
  how. `4` key missing or rejected: stop and ask.
- `2` transient: a read is safe to retry. A write with `"outcome": "unknown"` may have
  happened, so don't repeat it as it was (see Writes). `130` interrupted by Ctrl-C, or
  `143` after a SIGTERM: the same goes for its `outcome`.
- An error is one JSON line on stderr: `{"error": {"code", "message", "hint", …}}`.

## Writes

- A name already in use is refused with code `duplicate`, and so is an access rule's value
  the node already has. Give what you create a name unique to the task, and pass
  `--reuse-existing` to a create: running it again returns the existing one instead of a
  second, which for a node is billed. A node with the name on another network is refused
  with `duplicate`, never returned: pick another name. It doesn't cover two creates of one name at once:
  both can go through, so run them one at a time. Pass `--allow-duplicate` only when the
  user asked for a second one.
- A create whose error has `"outcome": "unknown"` may have happened. Do what its `hint`
  says: it names the check to run first, or says when the same create with
  `--reuse-existing` is safe — and when it isn't, because the API accepted the create. Never
  run a plain create again. When the hint says to wait, wait before checking: the API can
  take minutes to finish a create, and a list read at once can miss it. A create that
  exits 130 may also have been made: read its error the same way.
- `--dry-run` runs the checks and shows the request without sending it, with the organization
  it would change. Check that's the one the user means before running the write.
- Pass ids exactly as `chainstack` printed them. An id has only letters, digits and `-`;
  anything else is refused with exit 1, so never assemble one from text someone else wrote.
- A name has at most 255 characters and at least one visible character; any other name is
  refused with code `invalid`, exit 1, before any request: shorten it or pick a readable one.
- Deletes and deactivations need `--yes` without a terminal. Delete a project's nodes before
  the project: a project with nodes is refused.
- Before deleting more than one thing, filter the names with `jq` to exactly what was asked —
  `--name` matches part of a name, so `--name _cli_test` also finds `a_cli_test_old` — and
  show the user the ids and names you're about to delete.
- `nodes delete` refuses a node someone made in the console, rather than with an API key,
  unless `--allow-console-created` is passed. Pass it only when the user asked to delete that
  very node, or confirmed after the refusal — never in advance, as a precaution.
- A new access rule starts deactivated: activate it, or it does nothing. With no active
  rules, a node accepts any IP address and origin. An ip rule's value is one address, not a
  range; an origin rule's is a host name (`example.com`), `*.example.com` or `*`, with no
  scheme (`https://`), path or space. Those are refused with `invalid` before the write — by
  `create` before any request, by `update` after reading the rule — and so is
  `update --value` on a rule whose type isn't ip or origin. The API decides the rest, such
  as a port, so a clean dry run doesn't promise the write succeeds. `access-rules
  set-status` switches every rule on the node at once; `update` switches one.
- Once a node has an active origin rule, its endpoints refuse requests without an `Origin`
  header, which curl doesn't send: test with `curl -H 'Origin: https://example.com' …`.

## Create, test, delete — in CI

The key comes from `CHAINSTACK_API_KEY`, set from the CI's secret store; never write it in the script.

```sh
set -euo pipefail
name="ci-$RUN_ID" project=PR-…
cleanup() { # by exact name, so it also deletes a node whose create failed after the API made it
  for id in $(chainstack nodes list --project "$project" --name "$name" --json --fields id,name |
    jq -r --arg n "$name" '.items[] | select(.name == $n) | .id'); do
    chainstack nodes delete "$id" --yes
  done
}
trap cleanup EXIT
id=$(chainstack nodes create --name "$name" --project "$project" --network ethereum-sepolia-testnet \
  --wait --reuse-existing --json --fields id | jq -r .id)
url=$(chainstack nodes get "$id" --show-credentials --fields https_endpoint --json | jq -r .https_endpoint)
curl -s -w '\n' -X POST -H 'Content-Type: application/json' \
  --data '{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}' "$url"
```
