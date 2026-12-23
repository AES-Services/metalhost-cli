# Command reference

This is a compact map of the Cobra command tree. Run `metalhost COMMAND --help` for the authoritative flags and examples for a specific command.

## Setup and identity

- `init`: interactive endpoint, authentication, project, and datacenter setup (`--force`, `--non-interactive`).
- `profile`: `list`, `create`, `use`, `set`, and `delete`.
- `auth`: `signup` (opens the web app's sign-up page), `verify`, `login`, `whoami`, `link`, and `mfa-submit`.
- `iam`: API `keys`, organization `members`, `sessions`, `mfa`, `invites`, `user`, `password`, `notifications`, and `import-github-ssh-keys`.

## Unified verbs

- `get KIND [NAME]`: list a registered kind or fetch one; list mode supports `--page-size`, `--page-token`, `--limit`, and `--all`.
- `describe KIND NAME`: fetch and render one resource.
- `delete KIND NAME`: delete when that kind has a Delete RPC; `--yes` skips confirmation.
- `apply -f FILE`: create or update from YAML/JSON; `-f -` reads stdin, and bare resource documents use `--kind` plus optional `--parent`.

Canonical unified kinds are:

```text
vm ssh-key disk file-share network baremetal webhook project
vpc public-ip load-balancer security-group
```

Not every verb is available for every kind. For example, `network` is list-only in the unified registry (delete one with `metalhost network delete`), `baremetal` has no unified delete, and the four networking kinds on the second line support `get`/`describe` only: their deletes need a request ID and expected version, so use their own command groups. Service-specific trees expose additional actions.

## Service command groups

- `catalog`: `capacity`, `datacenter`, and `pricing`.
- `health`: API health checks.
- `project`, `org`: project and organization lifecycle/activity. `project delete` works only on an empty project, and `org delete` only on an organization without projects.
- `ops` (`operations`): `list`, `get`, and `wait`.
- `vm`: virtual-machine lifecycle and VM-specific actions.
  - `vm resize` changes the vCPUs and RAM. A VM keeps its CPU class; to change that, back it up and restore the backup with `vm from-backup --cpu-class`.
  - `vm apply -f FILE` creates a VM from a manifest. A VM that is paid for in advance is bought once for each `metadata.name` in a project; see [Scripting](SCRIPTING.md#create-a-vm-from-a-manifest).
- `storage`: nested disk and file-share commands.
- `disk`: top-level disk shortcut and disk actions.
- `file-share`: top-level file-share shortcut.
- `vpc`: VPCs (`list`, `get`, `create`, `update`, `delete`, `detach-datacenter`) and `vpc subnet` (`list`, `get`, `create`, `update`, `delete`, `attach`).
- `network`: networks VMs join. `network create --subnet` publishes a VPC subnet in a datacenter. `network delete NAME` takes the VPC out of that datacenter, waits for that, and deletes the subnet and the VPC when nothing else uses them. If it stops halfway, it prints the command that goes on.
- `public-ip`: `list`, `get`, `reserve`, `attach`, `detach`, `release`.
- `load-balancer`: `list`, `get`, `create`, `update`, `delete`.
- `security-group`: `list`, `get`, `create`, `update`, `delete`, `add-vm`, `remove-vm`.
- `vm network`: `interfaces` (addresses, MAC and state; `-o json` has the rest), `internet-policy get|set`, `alias add|remove`, `public-ipv4 get|add|remove|update`, `set-default-public-ip`.
- `firewall`: firewall rules, including deny rules, priorities and port forwarding (`--forward-public-ip`, `--port PUBLIC:VM/tcp`).
- `baremetal`: servers you order from the catalog.
  - Buying: `catalog list|get|parts`, `preview`, `order`, `orders list|get|cancel|pay`, `quotes list|get`, `saved-prices list|get|delete`. Quotes are accepted in the web app; `quotes get` says where, or what stops it now, such as a server that is sold out.
  - `order --os-image` takes the image id of an operating system, such as `debian-12` for Debian 12; the default is `ubuntu-26-04`. The order page of the web app shows the systems on offer. An order needs `--ssh-key-name` or `--user-data-file`.
  - Contracts: `handover get|accept|report`, `contract list|get|schedule|end|keep`, `invoices list|get|pdf`. `end` and `keep` show what follows and ask first. For servers without a contract: `autorenew-off`, `renew`, `release`.
  - Operating: `list`, `get`, `power`, `reinstall`, `console`, and `inventory` (the published fleet).
  - `power --action off` cuts the power at once and does not ask first. For a clean shutdown, sign in to the server and use its operating system, for example `sudo poweroff`.
  - `reinstall` keeps what you leave out, and a stored setup script runs again. Give another one with `--user-data TEXT` or `--user-data-file FILE`, or delete it with `--remove-user-data`.
  - `rescue`, `boot-device` and `iso` are refused on servers installed from the catalog. `iso delete` asks first; a script needs `--yes`.
  - `offers`, `quote` and `order --host` leased one named host. They are no longer available and exit with status 2.
- `wallet`: accounts, wallets, top-ups, payments, invoices, and usage.
- `quota`: current project quotas, `request` an increase, and list your `requests`.
- `audit`: event search.
- `webhook`: subscriptions and delivery attempts.
- `support`: customer support operations.

## Utility commands

- `completion bash|zsh|fish|powershell`: emit a completion script.
- `version`: print version, commit, and build date.

## Global flags

```text
--config PATH             alternate config file
--profile NAME            profile for this invocation
--endpoint URL            API endpoint
-o, --format FORMAT       table, json, or yaml
-q, --quiet               resource names only
--project NAME            project scope
--org NAME                organization scope
--region NAME             datacenter scope
--wait                    poll an operation-bearing response
--wait-timeout DURATION   global wait limit; default 10m, 0 means unlimited
```

Pagination flags recur on list commands. Destructive service commands generally use `--yes`; consult the leaf command's help rather than assuming it is present.
