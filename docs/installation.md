# Installation

SessionMan is a single `sm` executable. It does not install a daemon, create a configuration file, or move native agent data.

## Installer for macOS and Linux

```bash
curl -fsSL https://sessionman.dev/install | sh
```

The installer selects the current operating system and architecture, downloads the matching GitHub Release archive, verifies it against the published SHA-256 checksum, and installs `sm` to `$HOME/.local/bin`.

Choose another destination:

```bash
SM_INSTALL_DIR=/usr/local/bin \
  sh -c "$(curl -fsSL https://sessionman.dev/install)"
```

Install a specific version:

```bash
SM_VERSION=0.1.0 \
  sh -c "$(curl -fsSL https://sessionman.dev/install)"
```

The installer accepts a version with or without the `v` prefix.

## Updates

```bash
sm update
```

Checks the latest stable release immediately, bypassing the daily cache, and installs a newer version without a confirmation prompt. If the installed version is already current or newer, it reports that no update is needed. Lookup and installation errors are reported and exit with a failure status. This command works without a terminal and ignores `SM_NO_UPDATE_CHECK`. Development and prerelease builds cannot self-update through this command.

### Startup updates

Only bare `sm` with both stdin and stdout attached to a terminal checks for updates. The check starts at `https://sessionman.dev/releases/latest`, follows redirects, and has a two-second total network deadline. Network failures do not prevent the home screen from opening. Attempts are cached for 24 hours under the operating system's user cache directory in `sessionman/update-check.json`.

When a newer stable release includes an archive for the current OS and architecture plus `checksums.txt`, SessionMan asks `Update now? [y/N]`. Entering `y` or `yes` downloads and verifies the archive's SHA-256 checksum before replacing the current executable. Declining opens the home screen. A successful update exits without opening the home screen or starting an agent. Installation failures report an error and exit; SessionMan does not request elevated privileges.

macOS and Linux replace the executable in its existing directory. Windows starts a temporary helper that waits for the original process to exit, replaces the executable, and then exits. Symlink installations update the resolved executable. The shell installer is not used for self-updates.

Set `SM_NO_UPDATE_CHECK=1` to disable both startup checking and prompting, including cached prompts. For example, use `SM_NO_UPDATE_CHECK=1 sm` on macOS/Linux, or `$env:SM_NO_UPDATE_CHECK='1'; sm` in PowerShell. Invocations with any arguments skip the startup check; only `sm update` explicitly checks for updates. Development and prerelease version strings skip startup checking as well.

`SM_LOG=debug` records the request URL, final response headers, raw response bytes as base64, and original errors. The lookup endpoint currently redirects to GitHub; until the server changes that response, lookup and artifact downloads still require GitHub access.

The endpoint's JSON contract is `tag_name`, `draft`, `prerelease`, and `assets` entries containing `name` and `browser_download_url`. A future self-hosted response can preserve these fields and point artifact URLs at another origin without changing the client.

## Go install

With Go 1.25 or newer:

```bash
go install github.com/<OWNER>/sessionman/cmd/sm@latest
```

The binary is written to `GOBIN`, or to `GOPATH/bin` when `GOBIN` is unset.

## Prebuilt archives

Every release publishes archives for:

- macOS on Intel and Apple Silicon;
- Linux on x86-64 and ARM64;
- Windows on x86-64 and ARM64.

Download the archive and `checksums.txt` from [GitHub Releases](https://github.com/<OWNER>/sessionman/releases). Verify the artifact before extracting it:

```bash
sha256sum --check checksums.txt --ignore-missing
```

On macOS, use `shasum -a 256 <archive>` and compare the result with `checksums.txt`.

## Build from source

```bash
git clone https://github.com/<OWNER>/sessionman.git
cd sessionMan
make build
./bin/sm version
```

Use `make verify` when developing or validating a checkout.

## Native agent requirements

SessionMan itself has no Node.js runtime dependency. Most `sm agent install` drivers delegate to verified npm packages and require `npm` on `PATH`. `sm agent install agy` uses the official Antigravity installer: Bash and curl on macOS/Linux, PowerShell on Windows. agy version pinning is unsupported by its native installer. Windows command construction is covered by platform tests; a real Windows installer run is not claimed.

Already-installed agents continue to work with their own requirements. Run `sm agent list` to see what SessionMan can locate.

## Uninstall

Remove the single executable from the directory where it was installed:

```bash
rm "$HOME/.local/bin/sm"
```

Native credentials and sessions remain in their native stores. If you used agy through SessionMan, its marked plugin may remain at `~/.gemini/config/plugins/sessionman`, and user skill installations may have links under `~/.gemini/config/skills`. Remove only SessionMan-owned artifacts you no longer use.

## Antigravity CLI setup

```bash
sm agent install agy --dry-run
sm agent install agy
sm auth login agy
sm agent models agy
sm agy
```

Login uses `agy acp --login`; logout opens the native client with the `/logout`
instruction. SessionMan does not read keyring secrets or infer an account status.
Models come from the account's `agy models` command, with its per-effort IDs
(`gemini-4-neon-high`) folded into one model ID (`gemini-4-neon`) plus an
`efforts` list; select the effort with `--effort`.

Launching through `sm` prepares the marked native plugin and passes the project
workspace to its MCP bridge. The native plugin loader also sees this global
plugin in plain `agy`; without the workspace supplied by SessionMan, the bridge
returns an explicit instruction to start through `sm`, rather than running in
the plugin directory. Existing unmarked plugin directories are not overwritten.
