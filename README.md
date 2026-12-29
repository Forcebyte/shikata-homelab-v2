<div align="center">

<img src=".github/logo.png" alt="Shikata Homelab Logo" width="200"/>

# Shikata Homelab (v2)

<p><i>Homelab Configurations for Shikata, a OCI-Based HomeLab I use for random stuff</i></p>

</div>


## What is this?

Originally, back in ~2021, I had a fairly large homelab within my apartment which contained a ProxMox instance and a bunch of created configurations and systems, this is mostly documented under [my GitHub site I barely use](https://forcebyte.github.io/posts/2021-17-01-shikata-homelab-2/) - overall, it worked, but as I moved from place to place this became more and more annoying to keep up - specifically; the overall power draw from servers and costs associated to it became a bit of an annoyance for something I don't use as often as i'd like (outside of a few systems)

Thus, in 2025, I decided to try to replicate this into a single set of OCI (Oracle Cloud) free-tier instances, and perform most of the GitOps operations in a MonoRepo.


### How does this work?

In general, this repository is split into the following:

```
> shikata-homelab-v2
├───k8s
│   └───apps                 # Contains Flux configurations for various homelab projects
│       ├───calibre
|       ...
│       ├───flux-system
│       └───traefik-addons
├───qemu                     # Contains a Qemu hypervisor for ARM -> AMD Support
└───terraform                # Contains TFE code for secret additions to the cluster
```

The *Terraform* configuration does two things, specifically:
- Adds individual secrets (Cloudflare Tokens, Prowlarr/Sonarr) to namespaces
- Set up flux default config pointing to k8s folder

the *k8s* folder is FluxCD's base folder

### Why?

A few reasons, specifically:
- OCI's free tier is very good, the same amount of compute at my datacenter can be sufficiently done using the Ampere instances that can replace it easily
- Outside of storage, the free-tier connectivity and availability is way better than local
- Power and consumption costs are pretty much eliminated, allowing like-for-like utilization of services

The only *real* limitation of this is storage costs, at the moment my homelab doesnt have a large amount of storage requirements, but i'll likely have to figure out a good storage mirroring solution down the road (syncthing, etc)

### Other Notes

- Flux auto-syncs this repository every 30 seconds
- Terraform plan/applies this repository on file changes to the `terraform` folder


## Non-root exceptions (H4, Dec 2026)

Guaranteed non-root (runAsNonRoot) is the default for app workloads. Documented exceptions that run a root init by design and drop to an unprivileged user (PUID/PGID 1000) for the app process: linuxserver-family images (qbittorrent, lidarr, prowlarr, calibre, calibre-web) and readarr (bookshelf, s6-overlay) — forcing runAsUser breaks s6 init. Backrest runs as root deliberately (reads all PVCs for backup; PSS exception). phpmyadmin (parked) is Apache on port 80, root by design. Filestash Collabora sidecar runs root (explicit runAsUser: 0); filestash itself is non-root. Terraria-calamity has a root chown init container; the server is uid 1000. k3s infra (coredns, csi-nfs privileged, klipper-lb, local-path-provisioners, flux controllers) is upstream-managed.

## k3s secrets encryption at rest (verified Dec 28, 2026)

Enabled host-side (not in git): `secrets-encryption: true` in `/etc/rancher/k3s/config.yaml` on azamilab0. `k3s secrets-encrypt status`: Enabled, AES-CBC `aescbckey`, all hashes match. Verified all 106 secret rows in kine state.db carry the `k8s:enc:aescbc` prefix.

Key material: `/var/lib/rancher/k3s/server/cred/encryption-config.json` (+ `encryption-state.json`), root-only 600. Losing this key makes every Secret in state.db unrecoverable — back it up off-host (password manager / encrypted backup), never commit it. It is NOT covered by Backrest PVC backups.

Rollback: do not simply remove the flag while secrets are encrypted; use `k3s secrets-encrypt disable` + reencrypt per k3s docs, or restore state.db + encryption-config.json together.
