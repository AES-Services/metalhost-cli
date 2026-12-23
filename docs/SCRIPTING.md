# Scripting with `metalhost`

Prefer environment variables over persisted credentials in CI:

```sh
export METALHOST_ENDPOINT=https://api.metalhost.net
export METALHOST_API_KEY=aes_...
export METALHOST_PROJECT=projects/demo
export METALHOST_REGION=datacenters/us-dal-1

metalhost get vm --all -o json
```

Available configuration variables are `METALHOST_PROFILE`, `METALHOST_ENDPOINT`, `METALHOST_API_KEY`, `METALHOST_ORGANIZATION`, `METALHOST_PROJECT`, `METALHOST_REGION`, and `METALHOST_FORMAT`. Explicit flags override environment/profile values. Use `--config PATH` when a job needs an isolated profile file.

## Machine-readable output

- Use `-o json` for protobuf JSON field names and enum strings.
- Use `-o yaml` for the equivalent YAML representation.
- Use `-q` when only resource names are needed.
- Use `--all` on list commands to follow every `next_page_token`.
- `--limit N` lowers the requested page size; it is not a client-side cap across multiple pages.

Do not parse the default table output.

## Authentication

For an existing key, no login command is necessary: setting `METALHOST_API_KEY` authenticates requests. `auth login --api-key` copies that environment value into the active profile and is mainly for persistent local setup.

Email/password and OIDC login can prompt or open a browser. For a headless two-leg MFA flow, use:

```sh
metalhost auth mfa-submit \
  --endpoint "$METALHOST_ENDPOINT" \
  --challenge "$CHALLENGE_TOKEN" \
  --totp "$TOTP"
```

`--totp` and `--recovery` are alternatives. The resulting secret is saved to the selected/current profile (or a new `default` profile).

## Operations and exit status

For operation-bearing creates, updates, and deletes:

```sh
result="$(metalhost vm create ... --wait --wait-timeout 15m -o json)"
```

`--wait` polls every two seconds. It prints the final operation for `SUCCEEDED`, `FAILED`, or `CANCELLED`; those terminal states do not themselves select the process exit code, so inspect the returned state. The networking commands that answer with a resource and the name of an operation (`vpc create`, `network create`, `load-balancer create`, `public-ip reserve`) print that response after a `SUCCEEDED` operation, so a script can read the resource's name. After any other end they print the operation.

`metalhost ops wait NAME --timeout 30m` also prints the last operation and exits successfully when its timeout elapses. If timeout must be an error in a script, enforce it externally or inspect whether the returned state is terminal.

The CLI maps request failures to:

```text
0    success
1    generic/local error
2    invalid argument, failed precondition, out of range
3    permission denied
4    unauthenticated
5    not found
6    unavailable or deadline exceeded
9    already exists
130  interrupted
```

API errors print the reason code and request ID on stderr:

```text
Error: You've reached a quota limit. Request an increase from the Quotas page. (QUOTA_EXCEEDED)
  A quota limit was reached — check `metalhost quota list` or request an increase with `metalhost quota request`.
  Request ID: 7f6c2a1e-… (include it if you contact support)
```

Branch on the exit code (above) or the reason (`aes.errors.v1.ErrorReason` values without the `ERROR_REASON_` prefix), never on the message text. A failed operation reports the same values in its `failure_reason`.

Mutations that take a request ID (`network create`, `firewall create|delete`, and every `--file` request) generate one when you omit it and print it on stderr. Retry an uncertain mutation with that same ID; a new ID performs the action again.

## Create a VM from a manifest

```sh
metalhost vm apply -f vm.yaml --wait
```

`vm apply` creates a VM; it does not change one. Each run creates another VM, unless the create has an idempotency key that was used before:

- A VM that is paid for in advance (`BILLING_MODE_MONTHLY_1`, `_3`, `_6` or `_12`) always has a key. `vm apply` takes it from `metadata.name`, so running it again does not buy a second VM. Such a manifest needs a name or `--idempotency-key`.
- A VM that is billed by the hour has a key only when you pass `--idempotency-key`, or when it takes a reserved public IP.

`vm create` prints the key it makes for a monthly `--billing-mode` or for `--public-ip`. It is a new one each time, so pass it back with `--idempotency-key` to finish an earlier attempt.

- Exit 0: the operation that creates the VM is on stdout. When an earlier run started it and it has already succeeded, stderr says so.
- Exit 6: the VM may have been created, because the server's answer did not arrive. Run the same command again with the key it names. It does not create a second VM. Without a key, look at `metalhost vm list` first.
- Exit 2 with "nothing new was created": the key belongs to an earlier create that failed or was cancelled, or whose VM is deleted. Use a new `--idempotency-key` to create the VM again.
- Exit 1 with "nothing new was created": the key belongs to a create with another manifest. The VM was not changed.

## Order a server

An order takes money and commits your organization to a contract, so a script has to state the terms version and the price it accepts:

```sh
project=PROJECT sku=SKU term=12
preview="$(metalhost baremetal preview --project "$project" --sku "$sku" --term "$term" -o json)"
echo "$preview" | jq '{blockers, termsVersion, termsUrl, price}'

key="$(uuidgen)"
metalhost baremetal order web-1 --project "$project" --sku "$sku" --term "$term" \
  --os-image ubuntu-24-04 --ssh-key-name SSH_KEY \
  --accept-terms TERMS_VERSION \
  --expect-monthly-minor MONTHLY_CENTS --expect-prepayment-minor PREPAYMENT_CENTS \
  --idempotency-key "$key" --yes -o json
```

Write the terms version and both prices into the script after you have read them; do not copy them from the preview it has just made. Amounts are cents before tax. Without `--yes` and both prices the order is refused when there is no terminal to ask at.

- Exit 0: the order is on stdout. With a key you used before, it can be the order an earlier run placed; it is shown only when it is the order the command asks for.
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

## Prompts and timeouts

Global `--wait` timeout is an error. Most destructive commands ask first and have a `--yes` flag that skips the question. Where nobody answers, they change nothing and exit with status 1.

## Declarative pipelines

`get KIND NAME -o yaml` emits the bare resource shape accepted by `apply --kind`:

```sh
metalhost get disk projects/demo/disks/data -o yaml > disk.yaml
# edit mutable fields
metalhost apply --kind disk -f disk.yaml --wait
```

For creation, omit `name` and provide a parent through the manifest, `--parent`, `--project`, `METALHOST_PROJECT`, or the active profile.
