# ef

`ef` is the command line for [Edgefort](https://edgefort.net). It publishes a static site on
[Edgefort Pages](https://edgefort.net/pages) from a terminal or a CI pipeline: it sends only the files that
changed, and the old version stays live until the new one is complete.

## Install

Linux and macOS:

```sh
curl -fsSL https://edgefort.net/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://edgefort.net/install.ps1 | iex
```

Both put `ef`, a single binary, in `~/.edgefort/bin` after checking it against `SHA256SUMS`. You can also download
a binary from [Releases](../../releases), or build it with Go:
`go install github.com/edgefort-net/cli/cmd/ef@latest`.

Before 0.3.0 the command was named `edgefort`; the installers keep that name as well, so older pipelines go on
working.

## Publish

Create a deploy token on your site's page in Edgefort (Publish from a script). A token publishes that one
site and nothing else.

```sh
export EDGEFORT_TOKEN=efp_...
ef deploy ./dist
```

`deploy` takes a folder, a `.zip` or a single file. It never publishes names that start with a dot (`.env`,
`.git/`, `.npmrc`, ...; `.well-known/` is published), nor `__MACOSX/`, `Thumbs.db` and `desktop.ini`, and it
leaves out a zip's single top folder. A link to a file outside the folder stops the deploy. The token is sent only
over HTTPS.

| Option | |
|---|---|
| `--site NAME` | stop unless the token publishes this site |
| `--json` | print the result as JSON |
| `--quiet` | print only the address |

Exit codes: `0` published, `1` refused or failed, `2` wrong usage.

### GitLab CI

```yaml
pages:
  image: alpine:3
  script:
    - apk add --no-cache curl
    - curl -fsSL https://edgefort.net/install.sh | sh
    - ~/.edgefort/bin/ef deploy public
  rules:
    - if: $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH
```

Add `EDGEFORT_TOKEN` as a masked CI/CD variable.

### GitHub Actions

```yaml
- name: Publish on Edgefort
  run: |
    curl -fsSL https://edgefort.net/install.sh | sh
    ~/.edgefort/bin/ef deploy dist
  env:
    EDGEFORT_TOKEN: ${{ secrets.EDGEFORT_TOKEN }}
```

## Verify a download

Every release lists the SHA-256 of each binary in `SHA256SUMS`, and the binaries on edgefort.net are the same
files. Releases from this repository carry a signed build provenance:

```sh
gh attestation verify edgefort-linux-amd64 --repo edgefort-net/cli
```

The builds are reproducible: `go build -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X main.version=<version>"`
with the Go version in `go.mod` gives the same bytes.

## Support

Questions and problems: support@edgefort.net, or open an issue here.

## License

[Apache License 2.0](LICENSE)
