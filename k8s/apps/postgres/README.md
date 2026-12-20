# Shared Postgres

The cluster shared PostgreSQL 18 instance (superuser frog), home to the
umami and rreading_glasses databases. Consumers: the Umami app (ns umami)
and rreading-glasses (ns qbittorrent), both via
postgres.postgres.svc.cluster.local:5432.

## io_method=sync (Nov 15, 2026)
Postgres 18 defaults to async I/O (io_method=worker, 3 io workers). On this
ARM64 box, new connections hang in 'authentication' forever: the backend
waits on a read buffer from the AIO workers and the wakeup never arrives
(likely AppArmor/container signal blocking; see Ubuntu bug 2172640 for the
same symptom on ARM64/k3s). Single-user mode and Postgres 17 work fine.
Workaround was '-c io_method=sync' in deploy.yaml (PR #166), disabling the
AIO workers. Verified Nov 15: a fresh Postgres 18 with io_method=sync
accepted connections instantly, while the default worker mode hung.

Removed Dec 20, 2026: after the AppArmor signal fix below (Dec 19), a
scratch instance (same image digest as prod, same k8s-postgres Localhost
profile, own PVC, no io_method arg) passed its own test -- default
io_method=worker, instant TCP password auth (20/20 rapid connections),
parallel query 2/2 workers, autovacuum + autoanalyze cleared 100k dead
tuples, zero cancellations, and auth still instant after a pod restart on
the existing data directory. That confirms the Nov 15 hang was the same
signal-delivery bug, masked by sync I/O. If auth hangs ever recur, re-add
'-c io_method=sync' as the first rollback.

The POSTGRES_PASSWORD lives in the postgres Secret in this namespace,
created out-of-band (never in git).

Migrated out of the retired rybbit namespace on 2026-10-21 (the instance
originally served Rybbit; Rybbit itself was decommissioned the same day).
Data moved with a logical pg_dumpall copy; the old volume was retained
until the new instance verified, then deleted.

## Autovacuum broken -> nightly VACUUM CronJob (Dec 17, 2026)
Autovacuum workers never start: the postmaster logs "autovacuum worker took
too long to start; canceled" every 60s (since Nov 29, 2026). Same root
cause family as io_method=sync above -- signal delivery between postgres
processes fails with EPERM under the containerd AppArmor profile
(cri-containerd.apparmor.d//&unconfined). Parallel workers are likewise
disabled (max_parallel_workers_per_gather=0, max_parallel_maintenance_workers=0;
PRs #213/#214). Until/unless the AppArmor issue is fixed, the
postgres-vacuum CronJob (vacuum-cronjob.yaml) runs VACUUM ANALYZE on every
database nightly at 03:15 America/Toronto, between the 02:30/04:00/05:30
backups. If autovacuum is ever fixed and verified, this CronJob can be
retired (or kept as a belt-and-braces analyze).

## AppArmor Localhost profile fixes autovacuum/parallel (Dec 19, 2026)
Root cause proven by A/B test pods: runc runs containers in the
`//&unconfined` child of the specified AppArmor profile, and containerd's
generated profile only allows `signal peer=<parent>`, which does not match
the child label -- so postmaster->worker signals fail EPERM. Unconfined
fixed it in testing, but PSS baseline forbids Unconfined; Localhost
profiles are permitted.

Fix: custom profile `k8s-postgres` (containerd template + signal/ptrace
peer rules for the profile and its `//&unconfined` child, defined
explicitly as `profile unconfined { ... }` inside it). The deployment sets
`appArmorProfile: {type: Localhost, localhostProfile: k8s-postgres}` and
the max_parallel_*=0 args from PRs #213/#214 are removed. Verified in a
test pod Dec 19, then on prod after PR #230 merged: parallel query
launched 2/2 workers, autovacuum + autoanalyze ran on a test table
(dead tuples cleared), zero cancellations. io_method=sync stayed
until its own scratch test passed Dec 20 (see above). The nightly postgres-vacuum CronJob
workaround was retired once prod autovacuum was verified.

### Host management (IMPORTANT: profile lives on the host, not in Flux)
Source of truth: `apparmor/k8s-postgres.profile` in this directory.
Installed on azamilab0 at `/etc/apparmor.d/k8s-postgres` and loaded with
`apparmor_parser -r`. AppArmor loads /etc/apparmor.d/* at boot, so it
survives reboots -- but a node rebuild/replacement loses it, and the
postgres pod will then fail to start (unknown Localhost profile).
Rebuild step, before/with restoring the cluster:

    sudo cp k8s/apps/postgres/apparmor/k8s-postgres.profile /etc/apparmor.d/k8s-postgres
    sudo apparmor_parser -r /etc/apparmor.d/k8s-postgres
    sudo aa-status | grep k8s-postgres   # must show in enforce list

After editing the profile in git, re-copy + re-parse on the host and
restart the postgres pod to pick it up.
