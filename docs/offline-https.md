# HTTPS on a disconnected server

Use a verified SSH connection to the target. Your workstation can build images and obtain certificates while the server has no public internet access. Clients still need DNS or a hosts entry pointing at the server, access to the HTTPS port and a trusted certificate chain.

## Bring your own certificate

Add `/certs/` and `/.golivex/` to the workspace .gitignore **before** placing files there. Keep private material outside build contexts and restrict private keys and password-protected bundles to mode 0600. Replace the proxy section of the [workspace configuration](../README.md) with the following.

```yaml
proxy:
  type: caddy
  domain: app.example.com
  https: manual
  certificates:
    - domain: app.example.com
      cert: certs/fullchain.pem
      key: certs/privkey.pem
      # chain: certs/intermediates.pem
      # ca: certs/private-root.pem
```

Paths resolve from the workspace. Use a leaf followed by its intermediates or supply a separate chain. For PKCS#12 use `cert: certs/site.p12` or a .pfx file, omit key and set `password_env: CERT_PASSWORD` if needed. Local OpenSSL handles conversion. Supply the password through the process environment. Never put it in YAML.

Use one entry per certificate domain. Quote wildcard entries such as `"*.example.com"`. They cover one label, so add a separate entry for example.com. Include every routed hostname. For a private CA, distribute the trusted root to clients separately.

```sh
glx cert scan certs
glx cert validate
glx cert info app.example.com
glx check
glx setup --offline
glx cert install app.example.com --dry-run
glx cert install app.example.com
glx deploy api --server-offline --env-file .env.production
glx cert status --remote
glx doctor --remote
```

Scan reports possible matches. Validation checks the configured key pair, SAN, validity and trust chain. Review expiry warnings at 30 and 7 days and correct clock drift before installation. Setup needs Docker, Compose and a cached caddy:2-alpine image. Review the proposed mount change when upgrading a managed v0.9 stack.

Deployment can install missing certificates. A changed certificate requires explicit review. Use `glx cert replace app.example.com` after updating local files, or `glx cert sync` to reconcile multiple entries. Use `glx cert rollback app.example.com` to select the previous version. Align local files before deploying again.

Keys travel through SSH input. Protected versions live under /opt/caddy/certificates and mount read-only in Caddy. For active routes GoLiveX validates the configuration, reloads Caddy, checks the served leaf and route response through loopback and attempts to revert failed switches. A certificate installed before its first route gets its live check during activation. Verify client access separately.

Other [Caddy TLS options](https://caddyserver.com/docs/caddyfile/directives/tls) include `https: auto` for connected hosts and `https: internal` for clients that trust the Caddy root. Use `https: off` only for intentional plaintext HTTP. Remove certificates when leaving manual mode.

## Prepare a new host

On a connected workstation with Docker and access to the configured Ubuntu server, run the following.

```sh
glx offline prepare --download
glx offline install --dry-run
glx offline install
glx setup --offline
```

Preparation uses a disposable matching Ubuntu container and downloads packages for Docker, Compose, curl, CA roots and time synchronization. The default image is caddy:2-alpine. Alternatively use `glx offline prepare --packages ./debs --images caddy:2-alpine,redis:8-alpine` with trusted local packages including dependencies and cached images. Without package options only images are bundled. Use `--dir` to override .golivex/offline.

Dry-run checks local hashes and inspects the target. Installation uploads the bundle, simulates package resolution before applying packages without APT downloads or removals, then loads images. An individual host may need additional dependencies. Review package provenance separately. Checksums cannot authenticate a replaced manifest. Package scripts run as root and may start daemons or attempt network access.

Use `deploy --server-offline` for workstation builds and pulls. Use `deploy --offline` when both sides are disconnected and exact target images and build tags are already cached locally. Both modes block routed changes using automatic HTTPS. Neither flag isolates applications, package scripts, existing proxy sites or migrations from the network.

## Obtain a certificate locally

For a single configured domain with separate PEM output files, install Certbot on an internet-connected workstation. The default manual DNS challenge requires access to the public DNS zone. Review the requested TXT record and allow time for propagation.

```sh
glx cert issue app.example.com --local --email admin@example.com
glx cert renew app.example.com --local
glx cert sync app.example.com
```

Issue refuses to overwrite existing files. Renewal keeps certificates that are still fresh. Keep .golivex/acme private and ignored. For an installed provider plugin use e.g. `--dns cloudflare --credentials .golivex/cloudflare.ini` with a Git-ignored mode 0600 file. Route53 uses AWS credentials from the workstation. Repeat the provider options during renewal. Schedule renewal and sync yourself.
