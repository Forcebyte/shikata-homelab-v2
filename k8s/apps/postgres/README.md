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
Fix: run postgres with '-c io_method=sync' (args in deploy.yaml), which
disables the AIO workers and uses synchronous I/O. Verified Nov 15: a fresh
Postgres 18 with io_method=sync accepts connections instantly, while the
default worker mode hangs. Do NOT remove this unless the underlying
AppArmor/signal issue is fixed and re-tested.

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
