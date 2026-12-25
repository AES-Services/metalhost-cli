# Backups

A backup is a copy of a disk, or of a VM with all its disks, in the same datacenter. It is not a copy in another place, and it does not hold the memory of a running VM. Backups are billed until you delete them.

## One disk

```sh
metalhost disk backup create data --display-name data-backup --wait
metalhost disk backup list
metalhost disk create --from-backup data-backup --id data-restored --size-gib 100 --wait
```

With `--wait` the command ends when the backup can be used, and fails when it cannot be made. `disk backup get data-backup` shows its state.

A backup is restored into a new disk, which is billed separately. The disk has to be in the project and datacenter of the backup, in the same network, and at least as large. `--id` is required: run the command again with the same `--id` to retry a restore.

`metalhost disk backup delete data-backup` deletes a backup for good. It asks first; `--yes` skips the question.

## A whole VM

```sh
metalhost vm backup create --vm web-1 --display-name before-upgrade --wait
metalhost vm backup get before-upgrade
metalhost vm from-backup --snapshot before-upgrade --display-name restored --ssh-key-name laptop --wait
```

`vm backup get` shows which disks the backup holds.

`vm from-backup` creates a new VM with a copy of every disk. The first VM is not changed. The new one has its own addresses and is billed by the hour unless you choose a monthly `--billing-mode`. It gets the size of the old VM unless you say another with `--vcpus`, `--ram-gib` and `--cpu-class`; this is also how you change the CPU class of a VM.

A VM that you [installed from an ISO](../README.md#install-a-vm-from-an-iso) can be backed up as a whole only after `metalhost vm eject-iso`. Restore its backup without `--ssh-key-name`: it is refused there, and you sign in as you did on the old VM.

## Automatic backups

```sh
metalhost storage backup-schedule create --display-name nightly --target web-1 --cadence daily --hour-utc 3 --keep 7
metalhost storage backup-schedule list
metalhost storage backup-schedule update nightly --keep 3
metalhost storage backup-schedule update nightly --enabled=false
metalhost storage backup-schedule delete nightly
```

`--target` takes a VM or a disk. Without it a schedule covers the whole project: every VM, and each disk that is not attached.

`--cadence` is `hourly`, `daily` or `weekly`. Choose the time with `--minute-utc`, `--hour-utc` and `--weekday-utc` (0 is Sunday). Times are in UTC all year, so they move by an hour against your clock when daylight saving time changes.

`--keep 7` keeps the newest seven backups of each VM or disk. An old one is deleted only after a new one succeeded, so leave room for one more in your quota. Backups that you made yourself are never deleted by a schedule.

An update changes only what you name. `--enabled=false` stops new backups. Deleting a schedule keeps the backups it made.

## Retry safely

Each of these commands sends a key that keeps it from being done twice. When the answer is lost, the command exits with status 6 and prints the key. Run it again with `--idempotency-key KEY` to finish that attempt. A restore into a disk uses its `--id` for this.
