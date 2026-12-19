# Custom AppArmor profile for the shared Postgres pod (Dec 19, 2026).
# Based on containerd's cri-containerd.apparmor.d template, plus signal
# permission between processes in this profile: runc runs containers in
# the //&unconfined child profile, and the generated profile only allows
# signal peer=<parent>, which does not match the child label, so
# postmaster->worker signals fail EPERM (autovacuum/parallel workers
# never start). Source of truth copy lives in git:
# k8s/apps/postgres/apparmor/k8s-postgres.profile
#include <tunables/global>

profile k8s-postgres flags=(attach_disconnected,mediate_deleted) {
  #include <abstractions/base>
  network,
  capability,
  file,
  umount,
  signal (receive) peer=unconfined,
  signal peer=k8s-postgres,
  signal peer="k8s-postgres//&unconfined",
  ptrace (readby) peer=unconfined,
  ptrace peer=k8s-postgres,
  ptrace peer="k8s-postgres//&unconfined",
  mount,
  pivot_root,
  deny @{PROC}/* w,
  deny @{PROC}/{*,**} w,
  deny @{PROC}/sysrq-trigger rwklx,
  deny @{PROC}/mem rwklx,
  deny @{PROC}/kmem rwklx,
  deny @{PROC}/kcore rwklx,
  deny mount,
  deny /sys/[^f]*/** wklx,
  deny /sys/f[^s]*/** wklx,
  deny /sys/fs/[^c]*/** wklx,
  deny /sys/fs/c[^g]*/** wklx,
  deny /sys/fs/cg[^r]*/** wklx,
  deny /sys/firmware/** rwklx,
  deny /sys/kernel/security/** rwklx,
  profile unconfined flags=(attach_disconnected,mediate_deleted) {
    #include <abstractions/base>
    network,
    capability,
    file,
    umount,
    signal (receive) peer=unconfined,
    signal peer=k8s-postgres,
    signal peer="k8s-postgres//&unconfined",
    ptrace (readby) peer=unconfined,
    ptrace peer=k8s-postgres,
    ptrace peer="k8s-postgres//&unconfined",
    mount,
    pivot_root,
    deny @{PROC}/* w,
    deny @{PROC}/{*,**} w,
    deny @{PROC}/sysrq-trigger rwklx,
    deny @{PROC}/mem rwklx,
    deny @{PROC}/kmem rwklx,
    deny @{PROC}/kcore rwklx,
    deny mount,
    deny /sys/[^f]*/** wklx,
    deny /sys/f[^s]*/** wklx,
    deny /sys/fs/[^c]*/** wklx,
    deny /sys/fs/c[^g]*/** wklx,
    deny /sys/fs/cg[^r]*/** wklx,
    deny /sys/firmware/** rwklx,
    deny /sys/kernel/security/** rwklx,
  }
}
