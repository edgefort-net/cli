# ef

`ef` is the command line for [Edgefort](https://edgefort.net): sites, monitors, visitors, the AI Gateway, mail and your
team, from a terminal or a CI pipeline.

```console
$ ef deploy ./dist --site my-shop
Publishing 42 files (1.3 MB) to my-shop
  sent 3 of 3 changed files
Published in 2.1s: 3 changed, 39 unchanged (18 KB sent). Visitors get it within a minute.
https://my-shop.edgefort.page
```

## Install

Linux and macOS:

```sh
curl -fsSL https://edgefort.net/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://edgefort.net/install.ps1 | iex
```

Both put `ef`, a single binary, in `~/.edgefort/bin` after checking it against `SHA256SUMS`, and make it run as `ef` in
every terminal. In zsh, bash and fish the Tab key then shows the commands and your own sites and monitors
(`ef completion --help` for PowerShell). `ef update` gets the newest version, and
`ef uninstall` takes everything back. You can also download
a binary from [Releases](../../releases), or build it with Go:
`go install github.com/edgefort-net/cli/cmd/ef@latest`.

Before 0.3.0 the command was named `edgefort`; the installers keep that name as well, so older pipelines go on
working.

## Sign in

```sh
ef login
```

Your browser opens and you choose Connect. `ef` can then do everything you can, deleting included. On the same page you can
give it less, module by module, or turn deleting off. You can change that later, or disconnect it, in Edgefort under
Settings, Connected apps. On a server
without a browser, `ef login` prints an address and takes a code instead. Paying, passkeys and deleting your account stay
in the browser.

## Commands

| Command | |
|---|---|
| `ef pages list`, `show`, `files`, `cat`, `download` | see your sites, their versions and files |
| `ef pages create ./dist`, `delete my-shop` | publish as a new site; delete one |
| `ef deploy ./dist --site my-shop` | publish a new version; only changed files are sent |
| `ef deploy menu.html --add --site my-shop` | add or replace files and keep the others |
| `ef pages rollback my-shop <version>` | make an earlier version live again |
| `ef pages domain`, `token`, `password`, `ends`, `rename` | domains, deploy tokens, a password, an end date, the address |
| `ef monitor list`, `show`, `incidents` | what is up or down, and what happened |
| `ef monitor add https://example.com`, `edit`, `check`, `delete` | check a website, port, DNS record or scheduled job |
| `ef monitor pause Shop`, `resume` | stop and start its checks |
| `ef monitor channel`, `status`, `maintenance`, `incident` | alert channels, status pages, planned maintenance, incident updates |
| `ef analytics list`, `stats my-shop`, `add example.com` | visitors, pages and sources |
| `ef ai usage`, `logs` | the AI Gateway's requests, tokens and cost |
| `ef ai key`, `provider`, `route`, `cap` | API keys, AI providers, auto routing, the spend cap |
| `ef mail list`, `read`, `send`, `reply`, `move` | your mail |
| `ef mail box`, `alias`, `domain` | the organization's mailboxes and domains |
| `ef team list`, `invite`, `role`, `remove`, `export` | the members of the organization, and its data |
| `ef message send`, `list` | write to Edgefort support |
| `ef account`, `ef logout` | your organization and plan; sign out |

`ef pages`, `ef mail` and the others list their commands, and every command has `--help`. Before something is gone for
good, `ef` asks you to type its name; `--yes` skips that in a script. `--json` prints the answer as JSON, and
`--profile NAME` keeps a second login, for another organization. Exit codes: `0` done, `1` refused or failed, `2` wrong
usage. The whole guide is in the [docs](https://edgefort.net/docs/start/command-line).

`deploy` takes a folder, a `.zip` or a single file. It never publishes names that start with a dot (`.env`,
`.git/`, `.npmrc`, ...; `.well-known/` is published), nor `__MACOSX/`, `Thumbs.db` and `desktop.ini`, and it
leaves out a zip's single top folder. A link to a file outside the folder stops the deploy.

## In a pipeline

A pipeline does not sign in. Create a deploy token on your site's page in Edgefort (Publish from a script): it publishes
that one site and nothing else. Give it to the job as `EDGEFORT_TOKEN`; it is sent only over HTTPS.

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
