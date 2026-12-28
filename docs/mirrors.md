# Mirror selection and verification

Run `glx mirrors` locally to see HTTPS results and elapsed times. Narrow the check with `glx mirrors --kind docker.io` or `glx mirrors --kind npm`. Availability varies across ISPs, targets, protocols and artifacts. No geolocation service or central GoLiveX service is involved.

## Images

Local and server caches can supply Hub images. When a download is required the client checks registry roots concurrently, prefers a responding upstream and ranks alternatives by reachability and latency. It retries failed pulls within a time budget. A Hub image unavailable locally can be pulled on the server, which measures its own connectivity. Local images reach the target through the [verified SSH transfer](releases.md). Offline mode skips registry probes and pulls. Set `GLX_DOCKER_MIRROR` to an optional HTTPS registry hostname, optionally with a port, without a scheme or path.

Docker verifies digests. The Hub also checks platform and image identity against embedded index, child manifest and config hashes. Liara can serve a different manifest index, so known platform digests are requested directly. For official Docker Hub tags, GoLiveX tries the original tag first. On failure it requests a digest from Docker Hub metadata. When that fails, supported tags use the [embedded fallback digests](../internal/acquire/tags.json), which can lag behind a moving tag. Only digest-pinned references go to mirrors. GoLiveX retags a verified fallback locally for Compose and literal public Dockerfile bases. Private repository names stay on the original registry. Dynamic Dockerfile arguments and platform-specific stages stay with BuildKit. Existing Dockerfiles and daemon settings remain unchanged.

Forgejo can use the [official alternate registry](https://forgejo.org/docs/latest/admin/installation/docker/) at data.forgejo.org when Codeberg is inaccessible. Runner images use data.forgejo.org directly. Prepare unsupported registries and workflow dependencies before disconnecting.

The [registry list](../internal/acquire/mirrors.json) contains 11 Docker Hub alternatives. During the second local test, eight Docker Hub manifests each matched the pinned hash on Kernel, HamDocker, ArvanCloud, Abrha, Chabokan, Runflare, Kargadan, IranServer, AtlantisCloud and CDN.ir. Liara served all four amd64 Jitsi manifests and returned 404 for the other four. MobinHost Docker timed out repeatedly and was excluded. Other Liara registry mappings for GHCR, Quay, Kubernetes and MCR responded to root probes. A 401 challenge indicates a responding endpoint. Check individual manifests and layers before relying on any mirror.

## Packages

The [repository database](../internal/acquire/packages.json) includes 50 public endpoints. The diagnostic checks a metadata sample for each. Download a public file from the best responding repository with automatic fallback by providing an independently trusted SHA-256. The command creates a new file only after verification.

```sh
glx mirrors --kind maven --fetch junit/junit/4.13.2/junit-4.13.2.pom \
  --sha256 "$EXPECTED_SHA256" --output junit.pom
```

| Kind | Integration |
|---|---|
| ubuntu | Setup tries configured APT sources first. On amd64 Jammy and Noble, six temporary alternatives use Ubuntu archive signatures for base, updates and security. Downloads finish before installation. Runtime export also tries these sources. |
| go, npm, pypi | New generated Dockerfiles can fall back after failure with `GLX_PUBLIC_PACKAGES=1` during deployment or verification. Use public dependencies only. Go retains checksum checks, npm uses npm ci and pip fallback requires hashes. Package install scripts may run again. |
| alpine, cargo, composer, debian, docker-ce, maven, node, nuget, ruby, yarn | Ranked probes and explicit verified file downloads. Gradle can use Maven artifacts and pnpm can use npm registries. Configure these build tools separately. |

Public package paths are visible to contacted providers. Keep opt-in disabled for private builds. A fresh Ubuntu container needs trusted CA certificates to reach HTTPS mirrors. Local Docker installation, offline certificates and target-specific packages can require preparation. See [Hub export](hub.md#disconnected-targets).

## Maintaining entries

Check the provider's documented upstream and path, test actual content and confirm Docker digest pulls or package signatures. Add a public, stable probe and expected response marker for each new kind. Never store tokens. Run `go test ./internal/acquire ./cmd/glx`, then repeat diagnostics from the intended network. Keep monitoring separate from installation.

Provider references include [Liara](https://docs.liara.ir/mirrors/docker/), [ParsPack](https://docs.parspack.com/reference/mirror/), [Runflare](https://runflare.com/mirrors), [IranServer](https://mirror.iranserver.com/), [Kargadan](https://mirror.kargadan.ir/), [Chabokan](https://iran.chabokan.net/) and [MobinHost](https://mirror.mobinhost.com/). [Mirava](https://github.com/MiravaOrg/Mirava) is an additional discovery source.
