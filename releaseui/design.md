# Release UI design

These notes are for maintainers adding a release process or changing the Release UI itself.
They explain why the UI works the way it does and what to preserve when changing how releases are reviewed, run, or resumed.

Release UI is a tool that one release runner uses with a desktop browser on the same machine as the server.
Keep the code small enough to review and prefer the standard library.
Local requests are cheap, so let the server do the work rather than keeping a second copy of release state in the browser.
There is no need for a client framework, offline support, or recovery from a dropped browser connection.

See [ADR 0020: Create UI for release management](https://github.com/microsoft/go-lab/blob/main/docs/adr/0020-microsoft-release-ui-for-go.md) for why the server runs locally.

## Browser and server

Go templates render pages, form errors, dashboard cards, and progress updates.
The browser submits forms and swaps in the returned HTML without reloading the surrounding page.

- **Dashboard:** The browser periodically refreshes **Ongoing releases** and **Recent history**.
- **Release page:** The browser receives progress over server-sent events for the open record.
  - The server sends live progress if it is executing that release, or the last published progress otherwise.
  - The [dependency graph](internal/server/web/dependency-graph.js) reads prerequisites from the rendered step list and preserves its layout and selection as progress changes.
  - A step list shows each step's status, prerequisites, and any reported per-step updates.
  - The release runner can edit the saved record directly to repair it.

Bind only to loopback.
A one-time launch token establishes an HTTP-only, same-site session cookie.
State-changing requests require a matching origin.
Keep provider credentials out of the browser and release records.

## Package and process boundaries

The [root package](releaseui.go) configures and starts the server.
[`internal/server`](internal/server) translates HTTP requests and renders responses.
[`processrun.Manager`](internal/processrun/processrun.go) plans, executes, and checkpoints releases.
Each configured process has its own execution session.
[`processrun.History`](internal/processrun/history.go) owns saved-view queries, inspection, export, and import.
The [`runstore`](runstore) contracts keep durable state and published views independent of Azure Boards.

The [command](../cmd/releaseui/serve.go) constructs provider clients and registers process groups.
Process packages set allowed targets and parameters before calling provider clients.
Form input cannot override the configured repository, branch, workflow, or pipeline definition.
See the [Go images](../cmd/releaseui/internal/goimages) and [go-infra](../cmd/releaseui/internal/goinfra) packages for examples.

### Add or change a process

Implement a [`contract.ProcessGroup`](contract/contract.go) for related processes and register it with `WithProcesses`.
Each process has a stable ID saved in its records, one input form, and its own snapshot schema.
Define inputs with [`releaseinput`](releaseinput) and register fields in the same order each time so their IDs stay stable.
Pass a registered field pointer to `releaseinput.NewInvalidInputError` to report an error beside that field.
The [demo process](../cmd/releaseui/internal/demo/demo.go) and [demo run](../cmd/releaseui/internal/demo/run.go) show how to do this without adding routes, templates, or scripts.

`Prepare` validates the form values and creates a snapshot.
`Validate` checks snapshots without changing them or making external requests.
`Load` turns a validated snapshot into a run.
`Run.Plan` provides the review content and `Run.Build` constructs the step graph.
Only step execution may change external state.
A blocking preflight error prevents preparation, start, and resume; it does not prevent reading a published view.

## Starting and resuming

Starting requires confirmation and the digest of the plan the release runner reviewed.
Resuming also requires the reviewed record revision and a fresh readiness check.
Opening a record never starts its steps.

## Published views and checkpoints

The dashboard and release page read the published view.
It contains enough information to display progress and outcomes even if the original process is unavailable.
External run links belong to the steps that monitor them.
Recovery loads the checkpoint, which holds the state needed to rebuild and execute the graph.

The host saves the initial record before executing steps.
It checks the record revision when saving checkpoints, heartbeats, and the final outcome.
If the final save fails, the UI reports the error instead of success.
Repair rejects a stale export, validates the edited checkpoint and graph, and preserves the process ID, inputs, and intent digest.

## Updating state from a step

Use step dependencies to order reads of other steps' results.
Use `ctl.Read` to read state and `ctl.Update` to change it.
With `-race`, `ctl.Read` skips the read lock so the race detector can catch missing step dependencies.
Host reads of snapshots and views still take the lock.
`Update` captures a snapshot and a view under the state lock; the host saves them outside that lock in the order they were captured.
Keep state callbacks short and never nest them or wait for another step inside one.
Use `ctl.ReportProgress` for observations such as a build status or link.
Keep IDs and other values needed for recovery in the checkpoint.

Before queueing an external action that needs a saved intent, call `ctl.EnsurePersisted()` and return any error.
For example, Go images saves its queue intent before requesting a build.
If the queue request succeeded but the build ID wasn't saved, the process looks for the matching build before queueing again.
