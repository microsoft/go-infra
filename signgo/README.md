# Sign release archives with MicroBuild

The `github.com/microsoft/go-infra/signgo` package signs release archives with
Microsoft MicroBuild. Call it from your project's release command and define
your signing profiles and archive rules in Go. The package embeds the
[MSBuild project](Sign.csproj) and ships with the root `go-infra` module.

The package signs selected files in Windows ZIPs and hardens and notarizes
selected binaries in macOS tarballs. It repacks those archives before signing
the archive itself. Archive-only rules leave the input unchanged. Every release archive gets
a detached PGP signature (`.sig`), SHA-256 checksum (`.sha256`, suitable for
`sha256sum -c`), and an Authenticode catalog (`.cat`). macOS
notarization applies to the binaries; no ticket is stapled to the tarball.

## Use the package

Pass a context, an input glob, an output root, and your signing policy to
`signgo.Sign`. Use `context.WithTimeout` to limit the signing run. On
cancellation, the signer still collects diagnostics and cleans up. Use
`errors.Is` to check for `context.Canceled` or `context.DeadlineExceeded`.

```go
package release

import (
    "context"
    "path/filepath"

    "github.com/microsoft/go-infra/signgo"
)

func signRelease(ctx context.Context, input, output string) error {
    return signgo.Sign(ctx, signgo.Options{
        FilesGlob:  filepath.Join(input, "*"),
        OutputRoot: output,
        Mode:       signgo.Test,
        Policy: signgo.Policy{
            WindowsProfile:   "YourWindowsProfile",
            PGPProfile:       "YourPGPProfile",
            MacHardenProfile: "YourMacHardenProfile",
            MacAppName:       "YourNotarizationApp",
            Archives: []signgo.ArchiveRule{
                {Match: "widget-*-win.zip", Kind: signgo.WindowsZIP, Entries: []string{"*.exe", "*.dll"}},
                {Match: "widget-*-mac.tgz", Kind: signgo.MacOSTarGz, Entries: []string{"widget/bin/*"}},
                {Match: "widget-*.tar.gz", Kind: signgo.ArchiveOnly},
            },
        },
    })
}
```

Under `OutputRoot`, `signed/` contains the finished archives and their
signatures, catalogs, and checksums; `diag/` contains diagnostics. Start with
both directories clean: the signer does not clear previous outputs. Publish
only `signed/` from a successful **real** signing run.

The signer removes its private temporary directory after collecting diagnostics,
even if a signing step fails. It ignores and regenerates input `.sha256` files
and rejects unrecognized archive names.

## Signing modes

| Signing mode | Behavior |
| --- | --- |
| `signgo.Test` (default) | Extracts and repacks without MicroBuild on any OS. Writes a placeholder `.sig` containing the final archive's SHA-256, not a signature. |
| `signgo.Real` | Builds the bundled project in a private temporary directory for each nonempty signing pass. Requires an authorized Windows signing job with .NET and the MicroBuild signing plugin. |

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

Rules match archive **basenames**, in order; the first match wins. `ArchiveOnly`
signs the whole file without inspecting or repacking it. For `WindowsZIP` and
`MacOSTarGz`, the entry patterns must match at least one regular file in
each archive. Otherwise `Sign` fails before sending any files to MicroBuild.

Entry patterns without `/` match a basename at any depth; patterns with `/`
match a full archive path. Use `path.Join("bin", "*.exe")` for archive
patterns, not `filepath.Join`: on Windows the latter inserts backslashes,
which escape glob characters. Use `filepath.Join` for `FilesGlob` on disk.
All policy patterns use case-sensitive [Go path globs](https://pkg.go.dev/path#Match);
`*` does not cross `/`. Selected macOS binaries must have unique basenames
because MicroBuild receives them together in a flat ZIP.

Every policy requires `PGPProfile` for detached signatures and `WindowsProfile`
for catalogs. Only policies with a `MacOSTarGz` rule also require
`MacHardenProfile` for hardening the selected binaries and `MacAppName` for
their subsequent notarization. Use profiles and an app name authorized for
**your** project.

Real signing restores `Microsoft.VisualStudioEng.MicroBuild.Core` using
NuGet's normal package sources unless a `NuGet.config` is present in the
working directory. Set `Options.NuGetConfigDir` to run `dotnet` in a directory
containing your project's `NuGet.config` to restrict restore to approved feeds.
Test mode needs neither .NET nor `NuGet.config`.

## Testing the signer

Run `go test ./signgo` from the go-infra root. On Windows, the catalog
tests verify the published archives. Tests that require MakeCat skip automatically
if it is not installed. If a .NET SDK is also installed, a local test feed
exercises the bundled project without MicroBuild, credentials, or a signing service.
