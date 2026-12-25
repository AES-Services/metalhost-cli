# Scripting with `metalhost`

A script needs no login: set the key and where to work in the environment.

```sh
export METALHOST_ENDPOINT=https://api.metalhost.net
export METALHOST_API_KEY=aes_...
export METALHOST_ORGANIZATION=acme
export METALHOST_PROJECT=demo
export METALHOST_REGION=us-dal-1

metalhost vm list --all -o json
```

Set the organization together with a short project name: the whole name of a project contains it. `METALHOST_PROFILE` and `METALHOST_FORMAT` exist as well. A flag wins over a variable, and a variable over the profile. `--config PATH` gives a job a configuration file of its own.

For a key that can do only what the script needs, see [Automation](AUTOMATION.md).

## Output

- `-o json` and `-o yaml` give everything. Do not parse tables: their columns and texts change.
- Amounts of zero and switches that are off are included. Other fields without a value are left out.
- `-q` prints only names, one on each line. A command that makes a secret, such as `iam keys create`, prints only the secret.
- Results are on stdout. Questions, notices and errors are on stderr.
- A list is one page. Use `--all` to get everything. `--limit N` gives at most N, from one page.
- `--region us-dal-1` narrows a list to one datacenter. `METALHOST_REGION` and the profile do not: they only say where new things are created.

In scripts, use whole names such as `virtual-machines/ID`, as `-q` prints them. A display name works too, but it can change, and a second resource can get the same one. The command is then refused with exit status 2.

```sh
for vm in $(metalhost vm list --all -q); do
  metalhost vm stop "$vm" --wait
done
```

## Exit status

```text
0    success
1    any other failure; also: --wait timed out, or the operation failed or was cancelled
2    not accepted: unknown command or flag, extra word, missing or wrong value, or not possible in this state
3    no permission
4    not signed in, or the key is wrong
5    not found
6    the API cannot be reached, or it is not known whether the change was made
9    a resource with that name exists already
130  interrupted
```

An error is printed on stderr with a reason and a request ID:

```text
Error: You've reached a quota limit. Request an increase from the Quotas page. (QUOTA_EXCEEDED)
  A quota limit was reached — check `metalhost quota list` or request an increase with `metalhost quota request`.
  Request ID: 7f6c2a1e-… (include it if you contact support)
```

Decide by the exit status or the reason in brackets, not by the text.

## Wait until the work is done

Many commands start work that goes on after they end. With `--wait` a command ends when the work is done:

```sh
metalhost vm stop web-1 --wait --wait-timeout 15m
metalhost disk create --display-name data --size-gib 100 --wait -o json
```

- Exit 0: it succeeded. A command that creates something in the background, such as `vpc create` or `disk create`, prints the resource. Others print the finished operation.
- Exit 1: it failed, was cancelled or did not end in time. The last state is on stdout and the reason on stderr. After a timeout the work goes on.

`--wait-timeout` is 10 minutes unless you change it; 0 waits without a limit. When the API does not answer for a moment, the command says so and goes on waiting.

`metalhost ops wait OPERATION --timeout 30m` waits for work that another command started, with the same exit statuses.

## Run a command again

When the answer is lost, a command exits with status 6: the change may have been made. It prints the command that goes on from there without making the change twice.

- Creating or paying for something: `--idempotency-key KEY`, for example in `vm create`, `disk create`, `vm renew`, `wallet top-up stripe` and `apply`.
- Other changes, for example of VPCs, public IPs, load balancers, firewall rules, keys and alert rules: `--request-id ID`. Most of them print the whole command to run again on stderr before anything is sent, with the ID, the project and, where the change needs one, the version, such as `--expected-version 3`. A request that was read from standard input has to be given again.

Where neither exists, the command says to look first whether the change was made.

Without the printed key or ID, the command makes the change again. To be able to retry even when the output is lost, choose the key yourself and keep it until the command succeeded:

```sh
key="$(uuidgen)"
metalhost disk create --display-name data --size-gib 100 --idempotency-key "$key"
```

## Requests as JSON

The commands for VPCs, public IPs, load balancers, security groups, `vm network`, `automation`, `monitoring`, quota requests and project members take flags. They also take the whole request as JSON with `--file FILE`, or `--file -` for standard input:

```sh
metalhost security-group create --display-name web --region us-dal-1 --file - <<'JSON'
{"rules": [{"direction": "ingress", "protocol": "tcp", "port": 443, "cidr": "0.0.0.0/0"}]}
JSON
metalhost security-group add-vm web --vm web-1
```

`--help` shows the fields of the request. Flags and file can be combined, but a value given in both is refused. An empty ID, project or datacenter in the file counts as left out. Unknown fields are refused. Names inside the file have to be whole names.

An update changes only what you name:

```sh
metalhost load-balancer update web --display-name web-eu
metalhost vm network internet-policy set web-1 --allow-outbound-internet=false
```

A list or a structure is replaced as a whole. In `security-group update`, `rules` in the file replaces all rules.

An update is refused when somebody else changed the resource at the same moment. To base it on a version you read earlier, pass that with `--expected-version` or `--expected-generation`.

## Create a VM from a manifest

```yaml
# vm.yaml
apiVersion: compute.metalhost.io/v1
kind: VirtualMachine
metadata:
  name: web-1
spec:
  compute:
    cpuClass: cascadelake
    vcpus: 4
    ramGib: 16
  boot:
    image: ubuntu-24-04
    diskGib: 50
  users:
    - name: ubuntu
      sudo: true
      sshPubkey: ssh-ed25519 AAAA... you@laptop
  billing:
    mode: BILLING_MODE_HOURLY
```

```sh
metalhost vm apply -f vm.yaml --wait
```

The project and the datacenter come from the settings in use unless the file has `metadata.project` and `spec.region`.

`vm apply` creates a VM; it does not change one. The file holds one VM.

- A VM that is billed by the hour: each run creates another VM.
- A VM that is paid for in advance (`BILLING_MODE_MONTHLY_1`, `_3`, `_6` or `_12`): it is bought once for each `metadata.name` in a project, so running the command again does not buy a second one. Such a manifest needs a name or `--idempotency-key`. The price of the whole term is printed on stderr before it is charged.

`vm create` does not know a name to go by. It makes a new key for each run, so running it again makes another VM.

- Exit 0: the operation that creates the VM is on stdout. When an earlier run started it and it has already succeeded, stderr says so.
- Exit 6: the VM may have been created, because the server's answer did not arrive. Run the same command again with the `--idempotency-key` it names. It does not create a second VM.
- Exit 2 with "nothing new was created": the key belongs to an earlier create that failed or was cancelled, or whose VM is deleted. Use a new `--idempotency-key` to create the VM again.
- Exit 1 with "nothing new was created": the key belongs to a create with another manifest. The VM was not changed.

## Install a VM from an ISO

```sh
metalhost vm create --hostname web-1 --vcpus 4 --ram-gib 16 --cpu-class cascadelake \
  --install-iso baremetal-isos/orgs/acme/installer.iso --disk-size-gib 50 --wait
metalhost vm console web-1 --type vnc -o json
# when the system is installed and the ISO is unmounted in it
metalhost vm eject-iso web-1 --yes --wait
```

Use the object key of the ISO, as `metalhost baremetal iso list -q` prints it. In a manifest it is `installIso` under `boot`, next to `diskGib`; a file name is not accepted there.

- `--wait` waits for up to an hour for such a VM, unless you set `--wait-timeout`. After a timeout the create goes on: wait for it with `metalhost ops wait OPERATION`, and do not create the VM again.
- `vm eject-iso --wait` exits with status 1 when the system in the VM still uses the ISO. Unmount it or stop the VM, and eject again. To eject an ISO that is already ejected is no error.

## Order a server

An order takes money and commits your organization to a contract, so a script has to state the terms version and the price it accepts:

```sh
project=PROJECT sku=SKU term=12
preview="$(metalhost baremetal preview --project "$project" --sku "$sku" --term "$term" -o json)"
echo "$preview" | jq '{blockers, termsVersion, termsUrl, price}'

key="$(uuidgen)"
metalhost baremetal order web-1 --project "$project" --sku "$sku" --term "$term" \
  --os-image ubuntu-24-04 --ssh-key-name laptop \
  --accept-terms TERMS_VERSION \
  --expect-monthly-minor MONTHLY_CENTS --expect-prepayment-minor PREPAYMENT_CENTS \
  --idempotency-key "$key" --yes -o json
```

Write the terms version and both prices into the script after you have read them; do not copy them from the preview it has just made. Amounts are cents before tax. Without `--yes` and both prices the order is refused when there is no terminal to ask at.

- Exit 0: the order is placed, and it is on stdout. With a key you used before, it can be the order an earlier run placed; it is shown only when it is the order the command asks for. Placed does not mean paid. When `prepaymentWaitingForFunds` is true, add funds and run `metalhost baremetal orders pay ORDER --yes`. That command exits with 1 for as long as the order is not paid.
- Exit 6: the order may exist, because the server's answer did not arrive or the order could not be printed. Run the same command with the same key. It shows the order if there is one and places it if there is not. Do the same when the command was interrupted (130) or killed.
- Any other code: this run ordered nothing, and the reason is on stderr.
  - 2: the order was refused, nearly always by the check that comes before it. It finds a changed price, a missing SSH key, a sold-out server, a quota limit and a server name that is already taken. The last three carry their reason in brackets: `SOLD_OUT`, `QUOTA_EXCEEDED` and `ALREADY_EXISTS`. To try again later when a server is sold out, look for `(SOLD_OUT)` on stderr, not for an exit code.
  - 3 is missing permission, 4 is not logged in, and 5 is something that was not found.
  - 9: the server name was taken in the moment between the check and the order.
  - 1: every other failure, such as a key that was used for another order (`CONFLICT`), and a server that sold out or a quota that was reached in that same moment.

With a key you used before, codes 1 and 2 can be about the order of an earlier run: `CONFLICT`, or an order that was cancelled, declined or has expired. Look at `metalhost baremetal orders list`, and leave out `--idempotency-key` to order anew.

Keep the key until the command succeeds. The CLI never sends an order twice by itself.

## End a server's contract

```sh
metalhost baremetal contract end web-1 --now --yes --acknowledge-amount-minor AMOUNT_CENTS
```

`--yes` skips the question. When ending leaves an amount owed, `--acknowledge-amount-minor` also has to state exactly that amount, in cents before tax. Without it nothing is ended: the command shows the amount and exits with status 2. `--acknowledge-amount-minor` without `--yes` ends nothing either, because nobody answers the question (exit status 1).

What of an advance payment is not refunded is printed on stderr and does not have to be stated. `--yes` ends the service all the same.

## Questions

Commands that delete something or take money ask first. `--yes` answers.

Where nobody can answer, most of them change nothing and exit with status 1. The commands that asked nothing in earlier releases, such as `vm renew`, `baremetal iso delete`, `wallet top-up stripe`, `iam keys revoke`, `public-ip release` and `webhook delete`, go on, and print what they do on stderr. Add `--yes` to both kinds, so that the script does not depend on this.

## Files instead of flags

`get disk NAME -o yaml` prints a disk in the form that `apply --kind disk` reads:

```sh
metalhost get disk data -o yaml > disk.yaml
# change display_name, labels or annotations
metalhost apply --kind disk -f disk.yaml
```

Only what differs is sent. When nothing differs, the command says so and exits with status 0. Fields you leave out stay as they are; to clear one, write it empty, as in `labels: {}`. The size is changed with `metalhost disk resize`.

For a new disk, leave out `name`. The project comes from the file's `parent`, from `--parent`, or from the settings in use.

## Second factor without a prompt

When a login needs a second factor and nobody can type it, finish it with the challenge that the login returned:

```sh
metalhost auth mfa-submit --challenge "$CHALLENGE_TOKEN" --totp "$TOTP"
```

`--recovery` takes a recovery code instead. The key is saved in the active profile.
