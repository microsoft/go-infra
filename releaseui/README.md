# Release UI

`releaseui` is a Go package that serves a local browser UI for release workflows.
Release runners use it to review a plan, confirm a run, and monitor or resume it.
To run microsoft/go-images or microsoft/go-infra releases, see the [Microsoft build of Go releaseui command README](../cmd/releaseui/README.md).

## Use Release UI in a Go command

Pass one or more `contract.ProcessGroup` values to `releaseui.WithProcesses`:

```go
err := releaseui.ListenAndServe(ctx, "127.0.0.1:0",
	releaseui.WithProcesses(processGroup),
	releaseui.WithBrowser(),
)
```

`ListenAndServe` prints the launch URL when the server is ready and shuts down when `ctx` is canceled.
`WithBrowser` opens the URL in the default browser.
Without that option, open the printed URL in a browser on the same machine.

The default release store uses Azure Boards.
Use `WithRunStore` to supply a different store, or `WithStyle` to set the brand and instructions link.
The [design notes](design.md) explain how to implement a release process and how the server uses saved checkpoints to allow a release runner to resume interrupted releases.
