# Automation

Scripts and other programs need a key of their own. A key made here can do only what you allow, in one project. For your own work, `metalhost init` is enough.

## Keys with few permissions

```sh
metalhost automation capabilities
metalhost automation keys create --display-name metrics --permission monitoring.read --secret-file ./metrics.key
metalhost automation keys list
```

`capabilities` lists the permissions, such as `compute.read`, `compute.write` or `monitoring.read`. Give a key only what it needs: with `compute.write` it can create VMs, which costs money. The VM console and the management of people and keys are not open to these keys, whatever they are allowed.

The secret goes into the new file named by `--secret-file`, which only you can read. It is not printed, and it is not shown again. A file that exists is never overwritten. Keep it out of source control, caches and build artifacts.

A key is valid for 90 days unless you say otherwise with `--expires-at 2027-06-30`, for up to a year.

Use it through the environment. A script has no profile, so name the organization and the project as well:

```sh
export METALHOST_API_KEY="$(cat ./metrics.key)"
export METALHOST_ORGANIZATION=acme
export METALHOST_PROJECT=demo
metalhost monitoring vms -o json
```

Replace a key without a gap, or stop one for good:

```sh
metalhost automation keys rotate metrics --overlap-seconds 3600 --secret-file ./metrics-new.key
metalhost automation keys revoke metrics
```

With `--overlap-seconds` the old key goes on working for that long. Without it, the old key stops at once.

`metalhost iam keys` manages personal API keys. Unless they are made for one project, these can do everything that you can.

## Service accounts

A key belongs to a person unless it is made for a service account. Use one for a key that has to outlive the person who made it:

```sh
metalhost automation accounts create --display-name ci --permission compute.read --permission compute.write
metalhost automation keys create --service-account ci --display-name deploy --permission compute.read --secret-file ./deploy.key
metalhost automation accounts state ci --state DISABLED
metalhost automation accounts delete ci
```

`keys list` shows your own keys. A project administrator sees everybody's with `--all-project-credentials`.

## When the answer is lost

`keys create`, `keys rotate` and `accounts create` print a request ID before they send anything. If you do not know whether the command worked, run it again with the `--request-id` it printed: nothing is made twice.

The secret is shown only once, though. If the first run made the key and its answer was lost, the second run says so and writes no secret. Revoke that key and create a new one.

## GitHub Actions without a stored key

A workflow can sign in with the identity that GitHub gives it, so no key is stored in GitHub.

First connect the workflow in the web app: Developers > GitHub Actions. You approve one repository and workflow there, and get the name of the connection and its audience. `metalhost automation github list` shows the connections of a project.

```yaml
permissions:
  contents: read
  id-token: write
steps:
  - name: Install the Metalhost CLI
    run: curl -fsSL https://metalhost.com/install-cli.sh | INSTALL_DIR="$HOME/bin" bash
  - name: List the VMs
    run: >-
      "$HOME/bin/metalhost" auth github
      --trust github-trusts/APPROVED_ID
      --audience YOUR_APPROVED_AUDIENCE
      -- "$HOME/bin/metalhost" vm list --format json
```

`auth github` exchanges the workflow's identity for a credential that is valid for 15 minutes, and runs the command after `--` with it. That command gets the project and the credential through its environment, and its exit status becomes the exit status of the step. Nothing is saved, and a stored key is never used instead. For a later step, run `auth github` again.

Both secrets are hidden in the log. This works through standard error, so do not send the standard error of the step to a file. Do not print the environment inside the command either, or upload it.

It works with GitHub.com, not with GitHub Enterprise Server.

`metalhost auth login` is for people, not for GitHub Actions.

## More

- [GitHub Actions guide](https://metalhost.com/docs/developers/guides/github-actions)
- [Keys and service accounts in the web app](https://metalhost.com/docs/dashboard/guides/automation)
- [Scripting with the CLI](SCRIPTING.md)
