# Metrics, alerts and webhooks

The commands below use the project in use. Choose another with `--project`.

## Look at metrics

```sh
metalhost vm metrics web-1
metalhost monitoring vms
metalhost monitoring catalog
metalhost monitoring query web-1 --metric cpu_utilization_pct --metric memory_used_bytes
metalhost monitoring promql 'sum(metalhost_vm_observed_running)'
```

`monitoring vms` shows for which VMs metrics arrive, and `monitoring catalog` lists the metrics with their IDs. Those of load balancers are for `monitoring promql` and Grafana; `monitoring query` takes only the metrics of VMs. `vm metrics` and `monitoring query` cover the last hour unless you ask for more (`--since`, or `--from` and `--to`).

`monitoring promql` answers a PromQL query with the value now. For a range, give a start, an end and a step of 30 seconds or more, over at most seven days:

```sh
metalhost monitoring promql metalhost_vm_observed_running \
  --start 2026-12-01T00:00:00Z --end 2026-12-01T06:00:00Z --step 5m -o json
```

Tables show one line for each series. Use `-o json` for every value.

### Grafana and Prometheus

```sh
metalhost monitoring config --target grafana
metalhost monitoring config --target prometheus
```

These print a configuration to start from. It never holds a key. Make one with only `monitoring.read` for it; see [Automation](AUTOMATION.md#keys-with-few-permissions).

## Alerts

A rule watches a metric. A destination is where its alerts go: a person's email address, a webhook of the project, or a Slack, Discord or Teams channel.

```sh
metalhost monitoring destinations candidates --kind EMAIL
metalhost monitoring destinations list
metalhost monitoring destinations test team
```

New destinations and rules are described in JSON, here for a Slack channel. Its webhook address is a secret, so read it from the environment and do not write it on the command line:

```sh
metalhost monitoring destinations save --file - <<JSON
{"destination": {"displayName": "team", "kind": "SLACK", "enabled": true},
 "webhookUrl": "$SLACK_WEBHOOK_URL"}
JSON
```

An email destination works after you confirm it with the code that was sent: `metalhost monitoring destinations verify NAME --code CODE`.

A rule that warns when the CPU of any VM stays above 90 percent for five minutes:

```sh
metalhost monitoring rules save --file - <<'JSON'
{"spec": {"displayName": "CPU high", "metricId": "cpu_utilization_pct", "operator": "GREATER_THAN",
          "threshold": 90, "sustainedSeconds": 300, "severity": "WARNING", "allVms": true,
          "enabled": true, "repeatIntervalSeconds": 3600,
          "destinationNames": ["alert-destinations/DESTINATION_ID"]}}
JSON
metalhost monitoring rules list
metalhost monitoring rules instances "CPU high"
metalhost monitoring rules delete "CPU high"
```

`rules instances` shows what the rule sees at the moment. To change a rule, save the whole rule again, with its version from `rules list -o json` as `expectedVersion`.

When an alert is raised it becomes an incident:

```sh
metalhost monitoring incidents summary
metalhost monitoring incidents list --state OPEN
metalhost monitoring incidents get INCIDENT_ID
metalhost monitoring incidents update INCIDENT_ID --action SNOOZE --duration-seconds 3600
```

An alert counts as sent when the provider took it. That does not mean that somebody read it.

## Monitoring inside a VM

Metrics from inside a VM, such as full file systems, need a collector in it:

```sh
metalhost monitoring guest status web-1
metalhost monitoring guest enable web-1
metalhost monitoring guest set-paused web-1 --paused
metalhost monitoring guest set-paused web-1 --paused=false
```

No command here stops or starts a VM. When the status says that a restart is needed, stop the VM, run `guest enable web-1 --confirm-device-attachment`, and start it again.

`guest install-collector web-1 --confirm-installation` installs the collector with administrator rights. `guest revoke web-1` ends monitoring for good; the collector stays installed, but its data is refused. To stop for a while, pause it.

## Webhooks

A webhook sends the events of a project to an address of yours:

```sh
metalhost webhook create-from-file --name acme-builds --url https://hooks.example.com/metalhost \
  --event "compute.vm.*" --secret-file ./webhook.secret
metalhost webhook list
metalhost webhook deliveries acme-builds
metalhost webhook update acme-builds --state PAUSED
metalhost webhook delete acme-builds
```

`--event` can be repeated. `"*"` is every event. In `webhook update` it replaces all the current ones.

Your receiver uses the secret to check that an event came from Metalhost. `webhook create` does the same as `create-from-file` but prints the secret, so do not use it in a job that keeps a log.

Give the webhook a new secret:

```sh
metalhost webhook rotate acme-builds --overlap-seconds 3600 --secret-file ./webhook-new.secret
```

For the length of the overlap, up to a day, the header `X-Metalhost-Signature-V2` carries a signature for each of the two secrets. `X-Metalhost-Signature` is still made with the old one. Without `--overlap-seconds` the old secret stops at once.

If the answer is lost, run the command again as it says: the secret is not changed twice. It cannot be shown again, though. Rotate once more, without an overlap, to get a new one.

## More

- [Metrics, PromQL, Grafana and Prometheus](https://metalhost.com/docs/developers/observability)
- [Requests as JSON](SCRIPTING.md#requests-as-json)
