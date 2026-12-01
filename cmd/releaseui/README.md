# Microsoft build of Go Release UI

The Release UI runs Go image releases and go-infra patch release actions from your browser.

## Start the UI

Run `az login` with an account that has access to the release tracking project in Azure DevOps.
For go-infra actions, also run `gh auth login`.
From the repository root, run:

```console
go run ./cmd/releaseui serve
```

The command opens your default browser on the machine running the server.
Run `go run ./cmd/releaseui serve -h` to list the available flags.

## Review and start a release

Select **Instructions** in the top bar to open the [internal, detailed instructions](https://github.com/microsoft/go-lab/tree/main/docs/release).

1. Select **New process** and choose a release action.
2. Fill in the form and select **Prepare release** or **Review GitHub action**.
3. Check the target and planned actions. If you're authorized to proceed, open the run confirmation and select **Confirm run**.

Confirmed runs create Azure Boards tracking items, including test releases and dry runs.

## Monitor and close a release

Open a release from the dashboard to see its steps and last reported progress.
Each step lists its dependencies under **Requires**.
When available, **Open external run** opens the Azure build or GitHub workflow for that step.

Use **Record** to open the Azure Boards tracking item.
A release stays in **Ongoing releases** until the run finishes and its tracking item is closed.
Close the item manually in Azure DevOps when you're done tracking the release.
Closing it does not cancel the build or workflow.
Add your notes as work-item comments rather than editing the managed description.
Use **Query** in **Recent history** to find older tracking items.
If you already have the work item ID, select **Open by ID** in the top bar.

## Resume an interrupted release

Ctrl+C stops the local server and attempts a final save.
External builds and workflows keep running.
**Probably interrupted** means the server hasn't saved a heartbeat for at least a minute; it doesn't tell you whether the build or workflow is still running.
If the UI shows **Interrupted** or **Probably interrupted**, check the build or workflow before resuming.
To continue, review the saved release, check the authorization box, and select **Resume release** if available.

If the server cannot save the final result, the release page shows **uncertain** and blocks resume from the older checkpoint on that server.
This warning is kept only in memory, so check the external build or workflow before resuming from another server or after a restart.

If a card says **Cannot open in this session**, check **Technical details** or open the tracking item.
The UI may not be able to read records from older prototype builds.

### Inspect or repair saved state

Select **Inspect saved inputs and state** to see the JSON and its saved revision.
Reload the page to inspect a newer revision.
Stop any server still running the release before using **Repair saved JSON**.
The editor loads a copy of the release record, including its checkpoint.
If the record changes while you're editing, reopen the editor to get the current revision before trying again.

## Try a simulated release

To try the demo processes without Azure DevOps or GitHub authentication, run:

```console
go run ./cmd/releaseui serve -demo-storage
```

Only demo processes are available in this mode.
Their records are stored in memory, not Azure Boards, and disappear when the server stops.
Select **New process** and choose a demo process to review and run it.

To include the demo processes alongside real release actions using Azure Boards tracking, run:

```console
go run ./cmd/releaseui serve -demo
```

Processes in the Demo group never take any external actions in their steps.
However, with `-demo` rather than `-demo-storage`, running a demo does create a real Azure Boards test work item.
It's fine to do this, but be aware that it will create an item that you should clean up afterward.

For process maintenance, see [Add or change a process](../../releaseui/design.md#add-or-change-a-process).
