# openvicloud — the OpenViCloud CLI

Manage the resources of your OpenViCloud tenant from a terminal: sign in on the web, create and control VMs, open an
SSH session to a VM that has no public address.

## Install

Download the binary for your machine from the [latest release](https://github.com/OpenViCloud/titan-cli/releases/latest)
(`openvicloud-<linux|darwin|windows>-<amd64|arm64>`), check it, and put it on your `PATH`:

```sh
curl -fsSLO https://github.com/OpenViCloud/titan-cli/releases/latest/download/openvicloud-linux-amd64
curl -fsSLO https://github.com/OpenViCloud/titan-cli/releases/latest/download/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS      # macOS: shasum -a 256 --ignore-missing -c SHA256SUMS
chmod +x openvicloud-linux-amd64 && mv openvicloud-linux-amd64 ~/.local/bin/openvicloud
```

`SHA256SUMS` is signed by the OpenViCloud release key
(`BB74 B8EC F2BA A232 1296  E3BA 6200 9A5A 7C77 9F46`, [openvicloud-release.asc](openvicloud-release.asc)):

```sh
curl -fsSLO https://github.com/OpenViCloud/titan-cli/releases/latest/download/SHA256SUMS.sig
gpg --import openvicloud-release.asc
gpg --verify SHA256SUMS.sig SHA256SUMS
```

Or build it with Go 1.25 or newer:

```sh
go install github.com/OpenViCloud/titan-cli/cmd/openvicloud@latest
```

`go install` works under this path from the first release after v0.1.0; v0.1.0 still declares the repository's
old module path, so take that version's binary from the release instead.

## Sign in

```sh
openvicloud auth login     # prints a link and a code, finish on the web
openvicloud auth status
```

For CI jobs and scripts, create an API token on the portal (API tokens page) and set it as `OPENVICLOUD_TOKEN`;
no browser login is needed then.

## Commands

| Area | Commands |
|---|---|
| Account | `auth login` · `auth logout` · `auth status` · `tenant get` · `tenant members` · `tenant activity` · `version` |
| Catalog | `cluster list` · `template list [--cluster]` · `size list` · `os-image list` |
| VMs | `vm list` · `vm get` · `vm create` · `vm rename` · `vm add-ssh-key` · `vm key-additions` · `vm start` · `vm stop` · `vm delete` · `vm ssh` · `vm cost` · `vm metrics [--range 1h\|24h\|7d]` |
| VM snapshots | `vm snapshot list` · `vm snapshot create` · `vm snapshot revert` · `vm snapshot delete` |
| SSH keys | `ssh-key add` · `ssh-key list` · `ssh-key delete` |
| Networks | `network list` · `network get` · `network create` · `network rename` · `network delete` |
| Firewall rules | `network rule list` · `network rule add` · `network rule delete` |
| Volumes | `volume list` · `volume create` · `volume attach` · `volume detach` · `volume delete` · `volume offering list` |
| Volume snapshots | `volume snapshot list` · `volume snapshot create` · `volume snapshot restore` · `volume snapshot delete` |
| Load balancers | `load-balancer list` · `load-balancer get` · `load-balancer create` · `load-balancer update` · `load-balancer rename` · `load-balancer delete` |
| Billing | `billing summary` · `billing invoice list` · `billing invoice get` |
| Wallet | `wallet get` · `wallet statement` · `wallet topup list` |
| Functions | `function list` · `function get` · `function deploy` · `function delete` · `function logs` · `function versions` |
| Function secrets | `function secret set` · `function secret list` · `function secret delete` |
| Function keys | `function key set` · `function key remove` |
| Function hostnames | `function hostname add` · `function hostname list` · `function hostname delete` |
| Function catalog | `function runtime list` · `function size list` |

`vm create`, `vm start`, `vm stop`, `vm delete`, `network create`, `network delete`, `network rule add`,
`volume create|attach|detach|delete`, `volume snapshot create|restore|delete`, `vm snapshot create|revert|delete` and
`load-balancer create|update|delete` take `--wait` to return only once the request is done. `vm add-ssh-key` is the
other way round: it waits by default (same `--timeout`), and `--no-wait` returns right after sending the request.
The function commands wait like this: `function deploy` always waits until the function is Active (`--timeout` is how
long; `--function-timeout` is the seconds a call to the function's URL may last, 15 to 60, and `--cron-timeout`,
only with `--schedule`, the seconds one run of the schedule may last, 15 to 300); `function key set` and
`function key remove` wait by default, but only on a function that has run a version (a function with no running version stores the key at once
and does not wait); `--no-wait` returns at once and `--timeout` sets how long to wait; `function delete` waits only
with `--wait` (and `--timeout`). `function hostname add` does not wait: it prints the hostname's status and the name to
point a CNAME record at, and `function hostname list` shows the status as it changes; `function hostname delete`
returns once the request is sent.
Commands that print a result take `-o json`; commands that print no result (such as `vm delete`, `function delete`,
`function secret delete` or `function key remove`) print a message on stderr instead. Names or ids are accepted
wherever a VM, network, template, size, SSH key, volume, volume offering, snapshot, load balancer, function, function
cluster or function hostname is chosen; an invoice is chosen by its id. Billing and wallet commands only read: pay an invoice and top up your wallet on the portal.
`vm create --user-data <file>` sends that file's exact content as cloud-init user data (at most 32768 bytes
of UTF-8).
By default a new network denies traffic coming in until a firewall rule allows it. To let SSH in over IPv6 from
anywhere: `openvicloud network rule add <network> --direction ingress --protocol tcp --port 22 --cidr ::/0`.
A load balancer listens with `--listener <protocol>:<port>[:<target port>]` (tcp or udp; the target port is the
port when left out) and sends to `--backend <VM>`, both repeatable: `openvicloud load-balancer create web-lb --network
app-net --listener tcp:80:8080 --backend web-1 --backend web-2`. `load-balancer update` replaces both lists.

`function deploy <name> --zip <file> --runtime <runtime>` creates the function if it does not exist, uploads the zip
(at most 50 MiB) as a new version, makes it the running one, waits until the function is Active, and prints its URL
on stdout; a failed deploy exits 1 with the reason. `function deploy <name> --from-version <number>` takes the code of
a version the function keeps (the number `function versions` lists, or its id) instead of a zip, for a new configuration or
a rotated secret: the function must exist, and the runtime and handler are those of that version unless `--runtime` or
`--handler` say others; memory, timeout, instance counts, variables, secrets and schedule left out get the API's defaults,
not that version's. `--min-instances` (0 to 9, default 0) is how many instances the function keeps running while idle and
`--max-instances` (1 to 10, default 10) the most it scales to; the minimum must be below the maximum, and the minimums of
your tenant's functions together are at most 10. `function versions` lists each version's `MIN` and `MAX`.
A secret's value is read from stdin only
(`printf %s "$DB_PASSWORD" | openvicloud function secret set db-password --value-stdin`), never from an argument;
`function deploy --secret DB_PASSWORD=db-password:3` then hands that secret to the function. `function key set <function>`
makes a key that locks the function's URL (callers send it in the `X-Function-Key` header) and prints it once: it
cannot be shown again, so keep it.

The CLI targets the OpenViCloud API at `https://api.openvicloud.com`; `OPENVICLOUD_API_URL`, `OPENVICLOUD_AUTH_URL`
and `OPENVICLOUD_PORTAL_URL` point it elsewhere.

## Development

```sh
go vet ./...
go test ./...
go build -o openvicloud ./cmd/openvicloud
```

`api/client.gen.go` is generated from `api/openapi-v1.json`, a copy of the public API contract kept in
[OpenViCloud/titan-control-plane](https://github.com/OpenViCloud/titan-control-plane); `api/SOURCE` names the
control-plane commit it was copied from. To take a newer contract:

```sh
scripts/sync-spec.sh <control-plane commit, tag or branch>
```

CI fails when the committed client does not match the committed spec. A tag `vX.Y.Z` publishes a release
(`.github/workflows/release.yml`, `.goreleaser.yaml`) once a maintainer approves the `release` environment. The
design rules of the CLI live in titan-ops (private): `titan-ops features/cli/design.md`.

## License

[MPL-2.0](LICENSE)
