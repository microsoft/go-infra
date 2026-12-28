# Azure Pipeline CSS rules for readability

Some of the Azure Pipelines in use for Microsoft build of Go have a very large number of steps, jobs, and stages.
The Azure Pipelines UI uses a large amount of whitespace and a fixed-size left column, which can make it difficult to understand.

Here are some CSS rules that can be applied by a browser extension like [Stylus](https://en.wikipedia.org/wiki/Stylus_(browser_extension)) to make the build results easier to read without hovering over and clicking various items to see full names.

These rules also include some adjustments for the AzDO UI related to pipelines and pull requests.

> [!NOTE]
> These rules may break the Azure Pipelines UI at any time.
> Try disabling these first if something seems wrong.

```css
/*
Make the job log sidebar wide enough to avoid cutting off detailed job names,
build step names, and stage names.
*/
.bolt-master-panel {
    width: 440px;
}

/*
Trim a significant amount of padding around each build step in job log sidebar.
This shows many more steps at once by saving vertical space.
*/
.run-logs-tree .run-tree-cell {
    height: 8px;
}

.bolt-tree-cell .bolt-table-cell-content {
    padding-top: 0px;
    padding-bottom: 0px;
}

/*
Trim whitespace from Stage cells (labels).
*/
.bolt-table-header-cell-content {
    margin: 1px 0;
    padding: .1rem .1rem;
}

/*
Trim whitespace from the build/run name at the top-left of the job log sidebar.
*/
.bolt-master-panel-header {
    padding-top: 2px;
    padding-bottom: 8px;
}

/* --- Other AzDO UI adjustments and fixes. --- */

/*
Make variable group description resizable.
*/
.lib-item-desc .bolt-textfield textarea {
   resize: both
}

/*
Fix missing sidebar in Component Governance when a code block is too wide
by making code blocks wrap.

https://developercommunity.visualstudio.com/t/Component-Governance-CVE-details-clip-co/11198136
*/
.alert-markdown-render-area pre {
    white-space: pre-wrap;
}

/* --- Pull request whitespace reduction. --- */

/* Iteration card whitespace. */
.bolt-timeline-row .padding-bottom-16 {
    padding-bottom: 12px !important;
}
.bolt-timeline-row .bolt-card-content {
    padding: 0px 4px !important;
}
.bolt-timeline-row .iteration-header {
    padding: 4px 0 !important;
}
.bolt-timeline-row .bolt-table-two-line-cell-item {
    margin-top: 0 !important;
    margin-bottom: 0 !important;
}

/* Comment viewer. */
.bolt-timeline-row .repos-comment-viewer {
    padding: 1px 0px !important;
    margin: 1px !important;
}

/* Comment header margin. */
.bolt-timeline-row .repos-discussion-comment-header {
    margin-bottom: 0px !important;
}

.bolt-timeline-row .comment-file-header {
    padding: 2px 0px !important;
}

/* Some whitespace where it shows the filename of the diff just below. */
.bolt-timeline-row .comment-file-diff-container {
    margin: 4px 0px !important;
}

.bolt-timeline-row .repos-discussion-comment {
    margin: 2px 0px !important;
    padding: 2px 0px !important;
}

/* The auto-hiding buttons stretch the username row vertically with their padding. */
.bolt-timeline-row .repos-discussion-comment-header button {
    padding: 2px 4px !important
}

/* Markdown paragraph spacing. Slightly more snug. */
.bolt-timeline-row .markdown-content p {
    margin-top: 4px !important;
    margin-bottom: 4px !important;
}

/* Inline-styled tables inside comments (e.g. PR Assistant). */
.bolt-timeline-row .markdown-content table {
    margin: 4px 0 !important;
}
```
