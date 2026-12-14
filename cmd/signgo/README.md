# Sign release archives with MicroBuild

`signgo` prepares release archives for Microsoft MicroBuild signing. Every run
requires `-policy <file>`, `-files <glob>`, and `-o <artifact-root>`. The
caller owns the archive rules and signing profiles; the command supplies the
[MSBuild project](Sign.csproj), not the policy.

The command signs selected files in Windows ZIPs and hardens and notarizes
selected binaries in macOS tarballs. It repacks those archives before signing
the archive itself. Archive-only rules leave the input unchanged. Every release archive gets
a detached PGP signature (`.sig`), SHA-256 checksum (`.sha256`, suitable for
`sha256sum -c`), and an Authenticode catalog (`.cat`). macOS
notarization applies to the binaries; no ticket is stapled to the tarball.

## Install and run

`signgo` is part of the `github.com/microsoft/go-infra` module and uses its
Go toolchain requirement (currently Go 1.26). To pin it as a tool, run this
from your module's root and check in the module changes:

```powershell
go get -tool 'github.com/microsoft/go-infra/cmd/signgo@latest'
```

To select a specific go-infra release, replace `@latest` with its tag (for
example, `@vX.Y.Z`). Alternatively, install a standalone executable with
`go install github.com/microsoft/go-infra/cmd/signgo@latest` and use `signgo`
instead of `go tool signgo`.

Create a [signing policy](#signing-policy) for your archives, then try it in
test mode:

```powershell
go tool signgo -policy .\policy.json -files '.\unsigned\*' -o .\artifacts -sign-type test
```

Under the `-o` root, `signed/` contains the finished archives and their
signatures, catalogs, and checksums; `diag/` contains diagnostics. Start with
both directories clean: the signer does not clear previous outputs. Publish
only `signed/` from a successful **real** signing run.

The signer removes its private temporary directory after collecting diagnostics,
even if a signing step fails. It ignores and regenerates input `.sha256` files
and rejects unrecognized archive names. `go tool signgo -h` lists all flags.

## Signing modes

| Signing mode | Behavior |
| --- | --- |
| `-sign-type test` (default) | Extracts and repacks without MicroBuild on any OS. Writes a placeholder `.sig` containing the final archive's SHA-256, not a signature. |
| `-sign-type real` | Builds the bundled project in a private temporary directory for each nonempty signing pass. Requires an authorized Windows signing job with .NET and the MicroBuild signing plugin. |

On Windows the signer looks for `makecat.exe` in this order:

1. The SDK root named by the optional `WindowsSdkDir` environment variable.
2. `PATH`.
3. The standard `Windows Kits\10` installation under `Program Files (x86)` (or `Program Files` on 32-bit Windows).

For each SDK root it picks the newest `bin\<version>\<host-architecture>`
directory containing MakeCat. A standard Windows SDK install needs no `PATH`
setup. On other platforms only `PATH` is searched.

Test signing generates unsigned catalogs if MakeCat is available. If it is
missing, test signing skips the catalog and real signing fails. The `.cdf`
definition is retained in `diag/sign-work-archives.nonproduction.tar.gz`.
A MakeCat execution error fails either mode.

## Signing policy

Keep a policy in the project's repository and pass its path with `-policy`.
For example:

```json
{
  "windowsProfile": "YourWindowsProfile",
  "pgpProfile": "YourPGPProfile",
  "macHardenProfile": "YourMacHardenProfile",
  "macAppName": "YourNotarizationApp",
  "archives": [
    {"match": "widget-*-win.zip", "kind": "windows-zip", "entries": ["*.exe", "*.dll"]},
    {"match": "widget-*-mac.tgz", "kind": "macos-tar-gz", "entries": ["widget/bin/*"]},
    {"match": "widget-*.tar.gz", "kind": "archive"}
  ]
}
```

Rules match archive **basenames**, in order; the first match wins. `archive`
signs the whole file without inspecting or repacking it. The other kinds
expect a ZIP or gzipped tar respectively. Entry patterns without `/` match a
basename at any depth; patterns with `/` match a full archive path. All policy
patterns use case-sensitive [Go path globs](https://pkg.go.dev/path#Match);
`*` does not cross `/`. Selected macOS binaries must have unique basenames
because MicroBuild receives them together in a flat ZIP.

Every policy requires `pgpProfile` for detached signatures and `windowsProfile`
for catalogs. Only policies with a `macos-tar-gz` rule also require
`macHardenProfile` for hardening the selected binaries and `macAppName` for
their subsequent notarization. Use profiles and an app name authorized for
**your** project. Real signing restores `Microsoft.VisualStudioEng.MicroBuild.Core`
using NuGet's normal package sources unless a `NuGet.config` is present beside
the policy. Use that file to restrict restore to your approved feeds.
You do not need a `Sign.csproj`. Test mode needs neither .NET nor `NuGet.config`.

## Testing the signer

Run `go test ./cmd/signgo` from the go-infra root. On Windows, the catalog
tests verify the published archives. Tests that require MakeCat skip automatically
if it is not installed. If a .NET SDK is also installed, a local test feed
exercises the bundled project without MicroBuild, credentials, or a signing service.
