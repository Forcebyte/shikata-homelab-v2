# qBittorrent

Ereading-group torrent client. WebUI is gate-only
(qbittorrent.forcebyte.org behind the Pocket ID oauth2-proxy
gate); qBittorrent's own login is bypassed for cluster-source
traffic. Peer port 49155 (TCP+UDP via IngressRouteTCP/UDP) is
separate from the WebUI and untouched by TLS work.

## Backend TLS (Jan 2, 2027)

The WebUI serves native HTTPS on its single port 8080 with an
internal-CA leaf (cert-manager, `k8s/certs/qbittorrent-certificate.yaml`,
secret `qbittorrent-tls` mounted at `/certs`). Traefik verifies
it via the `qbittorrent-backend` ServersTransport
(serverName `qbittorrent.qbittorrent.svc.cluster.local`,
rootCAsSecrets `qbittorrent-tls`). Service port stays 8080, so
NetworkPolicies and client port settings did not change.

qBittorrent has no HTTP+HTTPS dual mode: enabling HTTPS turns
plain HTTP off. Internal clients therefore must use HTTPS:

- Readarr download client: `useSsl=true` (DB config), CA trust
  via `SSL_CERT_DIR` (see `k8s/apps/readarr/ca-configmap.yaml`).
- Homepage widget: `https://qbittorrent.qbittorrent.svc.cluster.local:8080`
  (CA trust via `NODE_EXTRA_CA_CERTS`).
- Prowlarr: no download client configured, nothing to flip.
- Lidarr: parked at 0; flip its qBittorrent client to SSL
  (and add CA trust like Readarr) before/at revive.
- Ad-hoc MAM reseed scripts that call the API from azamilab0
  need `https://` plus the internal CA (or verify off).

## PVC-only config (not in git)

In `/config/qBittorrent/qBittorrent.conf` on the config PVC:

```ini
[WebUI]
AuthSubnetWhitelist=10.42.0.0/16
AuthSubnetWhitelistEnabled=true
HTTPS\Enabled=true
HTTPS\CertificatePath=/certs/tls.crt
HTTPS\KeyPath=/certs/tls.key
```

Set via the API (`POST /api/v2/app/setPreferences` with
`use_https`, `web_ui_https_cert_path`, `web_ui_https_key_path`)
rather than hand-editing while running. Pre-TLS backup:
`qBittorrent.conf.pre-tls-20270102` alongside the live conf.

Cert rotation (90d leaf, renewBefore 30d) needs a pod restart
to load the new cert/key.

## Rollback

1. `setPreferences {"use_https": false}` (or restore the
   pre-TLS conf backup and restart the pod).
2. Readarr download client `useSsl=false`; Homepage widget
   URL back to `http://`.
3. Revert the backend-TLS PR (probes/Traefik/mount/widget).
