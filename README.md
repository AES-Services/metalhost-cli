# Metalhost CLI

`metalhost` is the command-line client for [Metalhost](https://metalhost.com). It manages VMs, disks, backups, networks, bare-metal servers, billing, monitoring and access from a terminal or a script.

- [Command reference](docs/COMMAND_REFERENCE.md): what each command group does
- [Scripting](docs/SCRIPTING.md): output formats, exit codes, waiting, safe retries
- [Backups](docs/BACKUPS.md): disks, whole VMs, automatic schedules
- [Automation](docs/AUTOMATION.md): keys with few permissions, service accounts, GitHub Actions without a stored key
- [Observability](docs/OBSERVABILITY.md): metrics, alerts, webhooks

## Install

Homebrew on macOS:

```sh
brew install AES-Services/metalhost/metalhost
metalhost version
```

Write the name in full, as above: Homebrew installs from a tap outside its own only when the cask is named in full. Update with `brew upgrade metalhost`. The cask comes from [AES-Services/homebrew-metalhost](https://github.com/AES-Services/homebrew-metalhost) and is rewritten by each stable release. Because releases are not signed or notarized by Apple, the cask clears macOS's quarantine mark from the binary when it installs it.

Installer for macOS and Linux:

```sh
curl -fsSL https://metalhost.com/install-cli.sh | bash
```

It installs the latest stable release. Choose another folder with `INSTALL_DIR`, or a certain [release](https://github.com/AES-Services/metalhost-cli/releases) with `VERSION`. Both go to `bash`, not to `curl`:

```sh
curl -fsSL https://metalhost.com/install-cli.sh | INSTALL_DIR="$HOME/.local/bin" bash
```

The installer compares the download with the release's `checksums.txt`, for which it needs `sha256sum` or `shasum`. Without the comparison it installs nothing.

Windows: download the ZIP for your processor from [GitHub Releases](https://github.com/AES-Services/metalhost-cli/releases), compare its SHA-256 with the entry in `checksums.txt`, extract `metalhost.exe` and put it in a folder on your `PATH`. Releases are not signed.

With Go, on any platform:

```sh
go install github.com/AES-Services/metalhost-cli/cmd/metalhost@latest
```

From a checkout of this repository, `make ci` runs the tests and builds `./bin/metalhost`.

## Sign in

```sh
metalhost init
metalhost auth whoami
```

`init` asks how you sign in, checks it, and saves your organization, project and datacenter as defaults. Without an account, pick "Sign up": it opens the sign-up page in your browser first.

With a Google or GitHub account, make an API key in the web app (Developers > Personal API keys) and paste it into `init`. Signing in with Google or GitHub in the browser does not work from the CLI yet.

Without the questions of `init`:

```sh
metalhost auth login --email you@example.com
METALHOST_API_KEY=mh_... metalhost auth login --api-key
```

`auth login --api-key` checks the key and saves it in the active profile, or in a new profile `default` when there is none. `init` cannot run without somebody to answer, so use this command, or only set `METALHOST_API_KEY`, in a script. `metalhost iam sessions logout` signs out: it revokes the key in use and removes it from the profile.

## Names

Commands take a resource the way tables show it:

```sh
metalhost vm list
metalhost vm get web-1
metalhost disk attach data --vm web-1
metalhost public-ip get 203.0.113.7
```

Write its ID, its display name, a VM's hostname, a public address, or the whole name such as `virtual-machines/ID`. When several resources have the same name, nothing is done: the command lists them, and you use the whole name of the one you mean. The name is looked for in the active project. Invoices, top-ups, payment methods and names inside a file need the whole name.

`--project demo`, `--org acme` and `--region us-dal-1` are short for the whole names too.

## Everyday commands

```sh
metalhost catalog capacity                 # CPU classes, GPUs and what is free
metalhost vm image list                    # images for --image
metalhost catalog pricing quote --vcpus 4 --ram-gib 16 --cpu-class cascadelake --boot-disk-gib 50

metalhost vm ssh-key create --id laptop --public-key "$(cat ~/.ssh/id_ed25519.pub)"
metalhost vm create --hostname web-1 --vcpus 4 --ram-gib 16 --cpu-class cascadelake \
  --image ubuntu-24-04 --disk-size-gib 50 --ssh-key-name laptop --wait
metalhost vm get web-1

metalhost disk create --display-name data --size-gib 100 --wait
metalhost disk attach data --vm web-1 --wait

metalhost vm stop web-1 --wait
metalhost vm delete web-1
```

A VM needs an SSH key or a password: without one nobody can sign in to it. A firewall rule opens SSH to every address, unless the VM is `--private-only`; `--allow-ssh=false` leaves it out. It is billed by the hour unless `--billing-mode` is a monthly one. Then the price of the whole term is shown and charged when the VM is created.

`get`, `describe` and `delete` work the same for every kind:

```sh
metalhost get vm
metalhost get disk data -o yaml
metalhost describe project demo
metalhost delete webhook builds --yes
```

The kinds are `vm`, `ssh-key`, `disk`, `file-share`, `network`, `vpc`, `public-ip`, `load-balancer`, `security-group`, `baremetal`, `webhook` and `project`. `delete` runs the delete command of that kind, with the same question. A bare-metal server is not deleted here; see [below](#order-a-bare-metal-server).

`apply` creates or changes a disk or a backup schedule from a YAML or JSON file:

```sh
metalhost get disk data -o yaml > disk.yaml
metalhost apply --kind disk -f disk.yaml
```

With a `name` in the file, only what differs is sent. Fields you leave out stay, and an empty value clears a field. Without a `name`, it creates a new resource. A file holds one document. A VM is created with `metalhost vm apply -f FILE`.

## Install a VM from an ISO

When there is no image for the system you want, install it yourself from an ISO. Put the ISO in your organization's library first:

```sh
metalhost baremetal iso from-url --url https://example.com/installer.iso --wait --wait-timeout 1h
metalhost baremetal iso list
```

Then create a VM that starts from it, and open the console:

```sh
metalhost vm create --hostname web-1 --vcpus 4 --ram-gib 16 --cpu-class cascadelake \
  --install-iso installer.iso --disk-size-gib 50 --wait
metalhost vm console web-1 --type vnc
```

The VM gets an empty boot disk and starts from the ISO until that disk has a system. The ISO may have to be copied to the datacenter first, so `--wait` waits for up to an hour here. The console is also on the VM's page in the web app, where you need no VNC client.

The installer creates the users. An SSH key, a password or `--user-data` in `vm create` is used only if the system you install runs cloud-init. If it does not, `metalhost vm network interfaces --vm web-1` shows the network settings to enter by hand.

When the system is installed, unmount the ISO in the VM and eject it:

```sh
metalhost vm eject-iso web-1 --wait
```

After that, the ISO cannot be inserted into this VM again. Before that, the VM cannot be cloned or backed up as a whole.

An ISO can have up to 16 GiB, and a library up to 5 ISOs. An ISO that needs UEFI starts only in a datacenter that offers it (`vmSecureBootOffered` in `metalhost catalog datacenter list -o json`), and Windows is not supported. `metalhost catalog datacenter list` shows which datacenters take ISOs. The [guide](https://metalhost.com/docs/dashboard/guides/vms-install-iso) goes through an installation step by step.

## Private networks

A VPC is a private network of your project. A subnet of it becomes a network that VMs can join in one datacenter:

```sh
metalhost vpc create --display-name backend --wait
metalhost vpc subnet create backend --display-name app --ipv4-range 10.20.0.0/20 --wait
metalhost vpc subnet attach app --datacenter us-dal-1 --wait
metalhost network create --subnet app --display-name app --region us-dal-1 --wait
metalhost network list
```

Then create VMs with `--network app`. `metalhost network delete app` removes the network again, with its subnet and VPC when nothing else uses them.

## Order a bare-metal server

```sh
metalhost baremetal catalog list
metalhost baremetal preview --sku SKU --term 12
metalhost baremetal order web-1 --sku SKU --term 12 --os-image ubuntu-24-04 \
  --ssh-key-name laptop --accept-terms VERSION
metalhost baremetal orders list --open
```

`preview` shows the price, what is paid in advance, the minimum commitment, the delivery estimate, the version of the service terms, and anything that stops the order. `order` shows the same, and how the server will be set up, and asks before it places the order. It needs an SSH key (`metalhost get ssh-key` lists yours) or a setup script (`--user-data-file`), because nobody could sign in to the server without one.

An order takes the advance payment and commits your organization to the contract term. The payment goes back to your wallet if you cancel the order before it is confirmed. After that you cannot get it back by cancelling, unless a server is so late that you can cancel it (`metalhost baremetal orders cancel-server ORDER SERVER`).

`metalhost baremetal contract end web-1` ends a server's contract. It shows the date and what is owed first. To order from a script, see [Scripting](docs/SCRIPTING.md#order-a-server).

## Settings

Settings are saved in profiles, in one file that only you can read:

- macOS and Linux: `$XDG_CONFIG_HOME/metalhost/config.yaml`, or `~/.config/metalhost/config.yaml`
- Windows: `%AppData%\Metalhost\config.yaml`

```sh
metalhost profile create work --endpoint https://api.metalhost.net --organization acme --project demo --region us-dal-1
metalhost profile use work
metalhost profile set work --project other
metalhost profile list
```

A flag wins over an environment variable, and a variable wins over the profile:

| Flag | Variable | Meaning |
|---|---|---|
| `--profile NAME` | `METALHOST_PROFILE` | the profile to use |
| `--endpoint URL` | `METALHOST_ENDPOINT` | the API, `https://api.metalhost.net` |
| | `METALHOST_API_KEY` | the API key |
| `--org NAME` | `METALHOST_ORGANIZATION` | organization |
| `--project NAME` | `METALHOST_PROJECT` | project |
| `--region NAME` | `METALHOST_REGION` | datacenter for what you create |
| `-o, --format FORMAT` | `METALHOST_FORMAT` | `table`, `json` or `yaml` |

`--region` on a list shows only that datacenter. Without the flag, a list covers all datacenters, whatever the variable or the profile says.

These flags work on every command as well: `--config PATH` for another configuration file, `-q` to print only names, `--wait` to wait until the work is done, and `--wait-timeout` (10 minutes unless you say otherwise).

`metalhost COMMAND --help` shows the flags of a command, with examples.

## Shell completion

TAB completes commands, flags and the names of your resources.

```sh
mkdir -p ~/.local/share/bash-completion/completions ~/.config/fish/completions
metalhost completion bash > ~/.local/share/bash-completion/completions/metalhost
metalhost completion zsh > "${fpath[1]}/_metalhost"
metalhost completion fish > ~/.config/fish/completions/metalhost.fish
```

PowerShell:

```powershell
metalhost completion powershell | Out-String | Invoke-Expression
```

Names come from the API. When it does not answer within three seconds, TAB offers none.

## Releases

Pushing a `v*` tag runs the tests, publishes the archives and checksums on GitHub, and updates the Homebrew cask. A tag such as `-rc.1` makes a prerelease, which the installer and Homebrew leave alone. Take the next number after the [latest release](https://github.com/AES-Services/metalhost-cli/releases/latest); a published version is never moved or reused.
