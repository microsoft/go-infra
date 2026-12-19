# Sign release archives with MicroBuild

The `signgo` package signs local release archives with [MicroBuild Signing](https://dev.azure.com/devdiv/DevDiv/_wiki/wikis/DevDiv.wiki/650/MicroBuild-Signing) (internal Microsoft link).
In real signing mode, every archive gets both a detached PGP signature and an Authenticode-signed catalog.
The first rule matching the archive's filename determines how `signgo` processes its contents **before** signing the archive:

* `WindowsZIP`: Sign the selected files with Authenticode, then repack the ZIP.
* `MacOSTarGz`: Harden and sign the selected binaries, submit those binaries for notarization, then repack the tarball.
* `ArchiveOnly`: Leave the archive's contents unchanged.

## Example

This example uses one rule to sign every `.exe` in `widget.zip` and produce both signatures for the repacked ZIP.
Pass your project's MicroBuild profile names as `windowsProfile` and `pgpProfile`.

```go
package release

import (
	"context"

	"github.com/microsoft/go-infra/signgo"
)

func signWidget(ctx context.Context, windowsProfile, pgpProfile string) error {
	return signgo.Sign(ctx, signgo.Options{
		FilesGlob:  "widget.zip",
		OutputRoot: "out",
		Mode:       signgo.Real,
		Policy: signgo.Policy{
			WindowsProfile: windowsProfile,
			PGPProfile:     pgpProfile,
			Archives: []signgo.ArchiveRule{
				{Match: "*.zip", Kind: signgo.WindowsZIP, Entries: []string{"*.exe"}},
			},
		},
	})
}
```

On success, `out/signed/` contains:

| File | Contents |
| --- | --- |
| `widget.zip` | The repacked ZIP with its executables signed using `WindowsProfile`. |
| `widget.zip.sig` | A detached signature of the repacked ZIP using `PGPProfile`. |
| `widget.zip.cat` | A catalog of the same ZIP, signed using `WindowsProfile`. |
| `widget.zip.sha256` | The repacked ZIP's checksum for `sha256sum -c`. |

`FilesGlob` can also select multiple archives.
`Sign` skips input `.sha256` files and computes new checksums from the final archives in `signed/`.
It reports an error if any other input has no matching rule.
Start with an empty output directory because `Sign` does not clear previous results.
It collects diagnostics in `diag/` even if signing fails or the caller cancels the context.

For macOS archives, also set `MacHardenProfile` to your project's hardening profile name and `MacAppName` to the app name registered for notarization.
See [ArchiveRule](policy.go) for entry matching, including how to select files in subdirectories.

## Signing modes

`signgo.Real` requires an authorized Windows signing job with a .NET SDK, the MicroBuild signing plugin, and the Windows SDK's MakeCat tool.
Set `Options.NuGetConfigDir` to the directory containing your project's `NuGet.config` to restrict package restore to approved feeds.
By default, `dotnet` runs in the caller's working directory.

`signgo.Test` (the default) runs locally without MicroBuild or .NET.
It writes a placeholder `.sig` instead of a signature and creates an unsigned catalog only if MakeCat is available.
If MakeCat runs and fails, both modes report the error.

On Windows, `signgo` looks for `makecat.exe` in `WindowsSdkDir`, then `PATH`, then the standard Windows Kits installation.
For each SDK root it selects the newest version with MakeCat for the host architecture.
On other platforms it checks only `PATH`.

## Testing the signer

Run `go test ./signgo` from the repository root.
The tests create their own archives in temporary directories.
On Windows with MakeCat, they verify the catalogs against those local archives.
The .NET integration tests use a local NuGet feed and a stand-in for the signing plugin, not a live signing service.
