# Command reference

What each command group does. `metalhost COMMAND --help` has all flags of a command, with examples.

Commands take a resource by its ID, its display name, a VM's hostname, or its whole name; see [Names](../README.md#names).

## Set up and sign in

- `init`: sign in and choose the defaults, step by step. `--force` replaces a profile without asking.
- `profile`: `list`, `create`, `use`, `set`, `delete`. `set NAME --project ""` clears a value.
- `auth`:
  - `login --email ADDRESS` or `login --api-key` (with the key in `METALHOST_API_KEY`), and `whoami`.
  - `signup` opens the sign-up page of the web app. `verify` confirms the email address of a new account.
  - `mfa-submit` finishes a login that asked for a second factor.
  - `github` runs a command in GitHub Actions without a stored key; see [Automation](AUTOMATION.md#github-actions-without-a-stored-key).
  - `login --oidc` and `link` need a browser sign-in that does not work from the CLI yet.
- `iam`: your `keys`, `sessions`, `mfa`, `password`, `user` and `notifications`, the organization's `members` and `invites`, and `import-github-ssh-keys`. `sessions logout` signs out and revokes the key in use.
- `automation`: `keys` with few permissions, service `accounts`, `github` connections, and `capabilities`, the list of permissions.

## The same for every kind

- `get KIND [NAME]`: list the resources of a kind, or show one.
- `describe KIND NAME`: show one.
- `delete KIND NAME`: do what the delete command of that kind does. `--yes` skips the question.
- `apply -f FILE`: create or change a disk or a backup schedule from YAML or JSON. `-f -` reads standard input.

```sh
metalhost get vm
metalhost get disk data -o yaml
metalhost describe network app
metalhost delete webhook builds --yes
```

The kinds:

```text
vm  ssh-key  disk  file-share  network  baremetal  webhook  project
vpc  public-ip  load-balancer  security-group
```

`delete public-ip` releases the address. `baremetal` has no `delete`: end the contract of a server, or release a server without one.

## VMs and storage

- `vm`: `create`, `list`, `get`, `start`, `stop`, `restart`, `resize`, `clone`, `reimage`, `renew`, `autorenew`, `eject-iso`, `delete`, `metrics`, `console`.
  - `vm list --deleted` shows deleted VMs. `vm image list` shows the images for `--image`.
  - `vm create` needs an SSH key or a password. `--password-stdin` keeps the password out of your shell history. SSH of a new VM is open to every address, unless you give `--allow-ssh=false` or `--private-only`.
  - `vm create --install-iso` starts the VM from an ISO of your library, by its file name or object key, so that you install the system yourself. `vm eject-iso NAME` takes the ISO out again, for good. See [Install a VM from an ISO](../README.md#install-a-vm-from-an-iso).
  - `vm apply -f FILE` creates a VM from a manifest. A VM that is paid for in advance is bought once for each `metadata.name` in a project; see [Scripting](SCRIPTING.md#create-a-vm-from-a-manifest).
  - `vm resize` changes the vCPUs and RAM; a running VM restarts. A VM keeps its CPU class; to change that, back it up and restore the backup with `vm from-backup --cpu-class`. `vm quote-resize` shows the price first.
  - `vm autorenew NAME --enabled=true` or `--enabled=false` sets whether a monthly VM renews by itself.
  - `vm delete` keeps the disks, which are still billed, unless you add `--delete-disks`.
  - `vm console` prints an address for a WebSocket client. It does not open the console.
  - `vm backup` and `vm from-backup`: see [Backups](BACKUPS.md). `vm ssh-key`: the SSH keys of the project.
- `disk`: `create`, `list`, `get`, `attach`, `detach`, `resize`, `quote-resize`, `update`, `delete`, and `backup`. A disk can only grow.
- `file-share`: NFS shares: `create`, `list`, `get`, `delete`.
- `storage`: `backup-schedule` for automatic backups, and the `disk` and `file-share` commands again.
- `catalog`: `capacity` (CPU classes, GPUs and what is free), `pricing quote` (what a VM costs, `--gpu-model` and `--gpu-count` included), and `datacenter`. `datacenter list` also shows where a VM can be installed from an ISO.

## Networking

- `vpc`: private networks: `create`, `list`, `get`, `update`, `delete`, `detach-datacenter`, and `vpc subnet` (`create`, `list`, `get`, `update`, `attach`, `delete`).
- `network`: what VMs join. `network create --subnet` makes a subnet available in a datacenter. `network delete NAME` takes the VPC out of that datacenter, waits for that, and deletes the subnet and the VPC when nothing else uses them. If it stops halfway, it prints the command that goes on.
- `public-ip`: `reserve`, `attach`, `detach`, `release`, `list`, `get`. A reserved address is billed until you release it.
- `load-balancer`: `create`, `list`, `get`, `update`, `delete`.
- `security-group`: `create`, `list`, `get`, `update`, `delete`, `add-vm`, `remove-vm`.
- `vm network`: one VM: `interfaces` (also shows the network settings for a system without cloud-init), `internet-policy get|set`, `alias add|remove`, `public-ipv4 get|add|remove|update`, `set-default-public-ip`.
- `firewall`: `create`, `list`, `delete`. Rules can allow or deny, have priorities, and forward ports (`--forward-public-ip`, `--port PUBLIC:VM/tcp`). `--port icmp` is ping. Without `--source` an inbound rule is open to the whole internet.

## Bare-metal servers

- Buy: `baremetal catalog list|get|parts`, `preview`, `order`, `orders list|get|cancel|cancel-server|pay`, `quotes list|get`, `saved-prices list|get|delete`.
  - `order --os-image` takes the image ID of an operating system, such as `debian-12`; the default is `ubuntu-26-04`. `vm image list` shows the images, and the order page of the web app the systems on offer. An order needs `--ssh-key-name` or `--user-data-file`.
  - `orders cancel-server ORDER SERVER` cancels one server of a confirmed order because it is late.
  - Quotes are accepted in the web app. `quotes get` says where, or what stops it now, such as a server that is sold out.
- Contracts: `handover get|accept|report`, `contract list|get|schedule|end|keep`, `invoices list|get|pdf`. `end` and `keep` show what follows and ask first.
- Servers without a contract: `renew` pays for a whole term at once, `autorenew-off`, `release`.
- Operate: `list`, `get`, `power`, `reinstall`, `console`, and `inventory`, the published fleet.
  - `power --action off` cuts the power at once and does not ask. For a clean shutdown, sign in to the server and run `sudo poweroff`.
  - `reinstall` keeps the settings you leave out, and a stored setup script runs again. Give another one with `--user-data TEXT` or `--user-data-file FILE`, or delete it with `--remove-user-data`.
  - `iso`: the library of install ISOs, for VMs and servers (`list`, `from-url`, `upload-url`, `delete`), and the ISO mounted on a server (`attach`, `detach`, `status`).
  - `rescue`, `boot-device` and `iso attach` are refused on servers installed from the catalog.
- `offers`, `quote` and `order --host` leased one named host. They are no longer available and exit with status 2.

## Monitoring and webhooks

See [Metrics, alerts and webhooks](OBSERVABILITY.md).

- `monitoring`: `vms`, `catalog`, `query`, `promql`, `config`, and alerts: `rules`, `destinations`, `incidents`. `guest`: metrics from inside a VM.
- `webhook`: `create`, `create-from-file`, `list`, `get`, `update`, `deliveries`, `rotate`, `delete`.

## Account and money

- `wallet`: `balance`, `top-up` from a saved card or with crypto, `auto-recharge` (automatic top-up), `alerts`, `forecast`, `spend-by-project`, `invoice`, `usage`, `rates`, `payment-method`, `promotion`, `redeem-promo`, and the billing `account`.
  - The wallet is `wallets/ORGANIZATION-usd`. `balance`, `forecast`, `invoice list` and `payment-method list` find it, or its billing account, themselves.
  - `auto-recharge configure` and `alerts configure` change only what you name.
- `quota`: `list` the quotas of a project and what is used, `request` an increase, and list your `requests`.
- `org`, `project`: `create`, `list`, `get`, `update`, `delete`, and `project members` for who can use a project. `project delete` works only on an empty project, and `org delete` only on an organization without projects. `org activity` shows what happened.
- `audit search`: who did what, and when.
- `support ticket`: `create`, `list`, `get`, `reply`, `close`.

## Other

- `ops`: `list`, `get` and `wait` for work that goes on in the background.
- `health`: whether the API answers.
- `completion bash|zsh|fish|powershell`: print a completion script.
- `version`: version, commit and build date; `-o json` for scripts.

## Flags of every command

```text
--config PATH             another configuration file
--profile NAME            profile for this command
--endpoint URL            API address
-o, --format FORMAT       table, json or yaml
-q, --quiet               print only names; a command that makes a secret prints only the secret
--project NAME            project
--org NAME                organization
--region NAME             datacenter of what you create; on a list, show only that datacenter
--wait                    wait until the work is done; fail when it failed
--wait-timeout DURATION   how long to wait (default 10m; 0 is no limit)
```

Lists show one page. `--all` shows everything, and `--limit N` at most that many.

Commands that delete something or take money ask first, and `--yes` skips the question. A few of them asked nothing in earlier versions; without a terminal those go on as before. See [Questions](SCRIPTING.md#questions).
