# Metalhost CLI

`metalhost` is the public command-line client for AES Metalhost. The current stable release is `v1.0.0`. It uses the public `github.com/AES-Services/metalhost-sdk` generated Connect clients.

This branch also includes scoped automation, monitoring, and keyless GitHub Actions. See [Automation](docs/AUTOMATION.md) and [Observability](docs/OBSERVABILITY.md). Those commands need a matching backend and SDK `v1.3.0` or later. Managed runners are not part of this integration.

## Install

Homebrew on macOS:

```sh
brew install AES-Services/metalhost/metalhost
metalhost version
```

Write the name in full, as above: Homebrew installs from a tap outside its own only when the cask is named in full. Update with `brew upgrade metalhost`. The cask comes from [AES-Services/homebrew-metalhost](https://github.com/AES-Services/homebrew-metalhost) and is rewritten by each stable release. Because releases are not signed or notarized by Apple, the cask clears macOS's quarantine mark from the binary when it installs it.

macOS and Linux installer:

```sh
curl -fsSL https://metalhost.net/install-cli.sh | bash
metalhost version
```

Pin the current release or choose a destination:

```sh
curl -fsSL https://metalhost.net/install-cli.sh | VERSION=v1.0.0 bash
curl -fsSL https://metalhost.net/install-cli.sh | INSTALL_DIR="$HOME/.local/bin" bash
```

The installer downloads a release archive and verifies it when `checksums.txt` is available (`sha256sum` is required for that check). It supports macOS and Linux; it does not install on Windows.

GitHub Releases contains prebuilt `.tar.gz` archives for Linux/macOS and `.zip` archives for Windows, plus `checksums.txt`. Releases are not currently cryptographically signed. Windows users can download the appropriate ZIP, verify its SHA-256 entry in `checksums.txt`, extract `metalhost.exe`, and place it on `PATH`.

Install or build with Go on any supported platform:

```sh
go install github.com/AES-Services/metalhost-cli/cmd/metalhost@v1.0.0
```

```sh
make ci
./bin/metalhost version
```

`make ci` runs `go test ./...` and builds the binary.

## Initialize and authenticate

For an interactive first run:

```sh
metalhost init
metalhost auth whoami
```

`init` creates or updates a profile, authenticates with an existing API key or email/password, and selects project and datacenter defaults. If you have no account yet, it opens the web app's sign-up page first. OIDC is presented by the wizard but currently redirects you to run `metalhost auth login --oidc google|github`. `--force` allows profile replacement; `--non-interactive` fails instead of prompting and is not a complete unattended initializer.

Direct authentication flows include:

```sh
metalhost auth signup    # opens the sign-up page in your browser
metalhost auth verify --endpoint https://api.metalhost.net --token TOKEN
metalhost auth login --endpoint https://api.metalhost.net --email you@example.com
metalhost auth login --endpoint https://api.metalhost.net --oidc google
METALHOST_API_KEY=aes_... metalhost auth login --api-key
metalhost auth whoami
```

Email/password and OIDC logins complete MFA interactively when required. `auth mfa-submit` supports a separate scripted challenge-token flow, and `auth link --oidc` links an identity to an authenticated account. Credentials are stored in the selected profile with file mode `0600`.

## Configuration and precedence

Default config paths:

- macOS/Linux: `$XDG_CONFIG_HOME/metalhost/config.yaml`, or `~/.config/metalhost/config.yaml` when `XDG_CONFIG_HOME` is unset.
- Windows: `%AppData%\Metalhost\config.yaml`.

`--config PATH` selects another file. `--profile NAME` selects a profile for one invocation; otherwise `METALHOST_PROFILE`, then `current_profile`, is used.

For endpoint, format, and scope, command flags override environment variables, which override profile values. Command-local scope flags take precedence over global scope flags. Supported variables are:

```text
METALHOST_PROFILE
METALHOST_ENDPOINT
METALHOST_API_KEY
METALHOST_ORGANIZATION
METALHOST_PROJECT
METALHOST_REGION
METALHOST_FORMAT
```

Use fully qualified scope names, including `organizations/acme`, `projects/demo`, and `datacenters/us-dal-1`.

All commands inherit:

```text
--config PATH
--profile NAME
--endpoint URL
-o, --format table|json|yaml
-q, --quiet
--project NAME
--org NAME
--region NAME
--wait
--wait-timeout DURATION
```

`--quiet` overrides the configured format and prints resource names for scripting.

## Everyday resource commands

Service-specific commands expose the full action and flag set:

```sh
metalhost catalog datacenter list
metalhost project list --org organizations/acme
metalhost vm list --project projects/demo
metalhost vm create --project projects/demo --region datacenters/us-dal-1 --vcpus 4 --ram-gib 16 --cpu-class cascadelake --image ubuntu-24-04 --disk-size-gib 50
metalhost disk create --project projects/demo --region datacenters/us-dal-1 --size-gib 100 --class nvme
metalhost network create --project projects/demo --region datacenters/us-dal-1 --subnet projects/demo/vpcs/main/subnets/app
metalhost wallet account list --org organizations/acme
```

Top-level `get`, `describe`, and `delete` provide one grammar for registered kinds:

```sh
metalhost get vm
metalhost get disk projects/demo/disks/data -o yaml
metalhost describe project projects/demo
metalhost delete webhook projects/demo/webhook-subscriptions/builds --yes
```

Canonical kinds are `vm`, `ssh-key`, `disk`, `file-share`, `network`, `baremetal`, `webhook`, and `project`; aliases are accepted. `get KIND` lists and supports `--page-size`, `--page-token`, `--limit`, and `--all`. `get KIND NAME` and `describe` fetch one. Delete is available only when the API exposes a delete RPC and prompts unless `--yes` is passed.

`apply` accepts YAML or JSON:

```sh
metalhost apply -f disk.yaml
metalhost get disk projects/demo/disks/data -o yaml |
  metalhost apply --kind disk -f -
```

An envelope document has `kind`, optional `parent`, and `spec`. A bare resource document requires `--kind` and, for creates without another project default, `--parent`. A populated `spec.name` selects update; no name selects create.

## Output, waiting, and exits

- `table` is the default human format.
- `json` uses protobuf JSON names and enum strings.
- `yaml` is produced from protobuf JSON semantics.
- `--quiet`/name output emits only resource names.

`--wait` inspects operation-bearing responses, polls every two seconds, and replaces the original response with the terminal operation. A response that carries a resource and only the name of its operation, such as that of `vpc create`, `load-balancer create` or `network create`, is printed itself once the operation has succeeded. Its default timeout is 10 minutes; `--wait-timeout 0` removes the limit. `metalhost ops wait NAME` is the explicit polling command and defaults to `--timeout 30m`.

Terminal operation states, including `FAILED` and `CANCELLED`, are rendered as responses; scripts must inspect the operation state. `ops wait` also returns the last operation without an error when its timeout is reached. Transport/RPC errors and the global `--wait` timeout are nonzero.

Stable error exits are `0` success, `1` generic, `2` invalid argument/failed precondition/out of range, `3` permission denied, `4` unauthenticated, `5` not found, `6` unavailable/deadline exceeded, `9` already exists, and `130` interrupted.

See [Command reference](docs/COMMAND_REFERENCE.md) and [Scripting guide](docs/SCRIPTING.md).

## Command groups

The root command includes `init`, `auth`, `profile`, `get`, `describe`, `delete`, `apply`, `iam`, `automation`, `monitoring`, `catalog`, `health`, `project`, `org`, `ops`, `vm`, `storage`, `disk`, `file-share`, `network`, `firewall`, `wallet`, `quota`, `audit`, `baremetal`, `webhook`, `support`, `completion`, and `version`.

Use `metalhost COMMAND --help` for command-local flags and actions.

## Order a bare-metal server

```sh
metalhost baremetal catalog list
metalhost baremetal preview --sku SKU --term 12
metalhost baremetal order web-1 --sku SKU --term 12 --os-image ubuntu-24-04 \
  --ssh-key-name SSH_KEY --accept-terms VERSION
metalhost baremetal orders list --open
```

`preview` shows the price, what is paid in advance, the minimum commitment, the delivery estimate, the version of the service terms, and anything that stops the order. `order` shows the same, and how the server will be set up, and asks before it places the order. It needs an SSH key (`metalhost get ssh-key` lists yours) or a setup script (`--user-data-file`), because nobody could sign in to the server without one. An order takes the advance payment and commits your organization to the contract term. The payment goes back to your wallet if you cancel the order before it is confirmed. After that it is not refunded, unless a server is so late that you can cancel it.

`baremetal contract end NAME` ends a server's contract; it shows the date and what is owed first. To order from a script, see [Scripting](docs/SCRIPTING.md#order-a-server).

## Shell completion

Generate completion for Bash, Zsh, Fish, or PowerShell:

```sh
metalhost completion bash > ~/.local/share/bash-completion/completions/metalhost
metalhost completion zsh > "${fpath[1]}/_metalhost"
metalhost completion fish > ~/.config/fish/completions/metalhost.fish
```

PowerShell:

```powershell
metalhost completion powershell | Out-String | Invoke-Expression
```

## Releases

Pushing a `v*` tag runs tests and GoReleaser, then publishes GitHub release archives and checksums. For the next compatible release:

```sh
VERSION=v1.0.1
git tag "$VERSION"
git push origin "$VERSION"
```
