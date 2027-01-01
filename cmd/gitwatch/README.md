# gitwatch

Shows everything that happens in a GitHub organization, as it happens: pushes, pull requests, reviews, checks, releases, issues and repository changes. It only reads.

```bash
make -C cmd/gitwatch build
.bin/gitwatch
```

Open the page it prints, by default http://localhost:8080. The first time, it shows how to get the organization's events with the GitHub CLI:

```bash
gh auth refresh -h github.com -s admin:org_hook
gh extension install cli/gh-webhook
gh webhook forward --org=acme --events='*' --secret=<from the page> --url=http://localhost:8080/webhook
```

You need to be an owner of the organization. Leave the last command running, and run it again next time: gitwatch keeps its secret.

| Flag | |
| --- | --- |
| `--port` | Port on this computer, 8080 by default; 0 for any free one |
| `--dir` | Where to keep the events and the secret: `$XDG_DATA_HOME/gitwatch` by default, or `~/.local/share/gitwatch`. One gitwatch uses a directory at a time |
| `--dev` | Take the page from Vite (`pnpm --dir cmd/gitwatch/www dev`) |

## What to expect

- **It starts empty.** It never asks GitHub for anything, so a repository, branch or pull request shows up with its first event.
- **Events can be missed.** What happens while `gh webhook forward` is not running is not sent again. The command can stop by itself after its connection drops. gitwatch cannot tell that from a quiet organization, and says so after 15 minutes without an event.
- **It is for development, on one computer.** It listens on 127.0.0.1 and refuses requests for any other host. It shows private repositories and the webhook's secret without a sign-in, so anyone who can open a page on this computer can read them.
- **Events are kept for 30 days**, and the newest 500 rows are shown.

## L0 caches

The sidebar leads from the live events to what the caches hold and how they do:

- **Cache metrics** is clicky-ui's cache viewer: entries, size, hit rate and queries of each cache and tier. The other tabs are the rows of each cache, with every field. Hit rates count reads by key, and gitwatch mostly queries, so they stay empty.
- **Pull requests, branches, checks, repositories and accounts** are tables that follow the events, drawn like the live list. The server searches, filters, sorts and pages them. Every row opens a page of its own, with its checks, events and the latest event as logged. The address holds the view, what it is narrowed to and the row, so it can be linked to.
- **A repository** has its pull requests, branches, checks and events in tabs, such as `#repositories/acme/web?tab=checks`.
- **Checks** are in folders, by repository and branch, or in one list. Each says how long it took, or has been running. A commit status has no duration, as GitHub does not say when it started.

The rows are at `GET /api/caches/{pull-requests,branches,checks,repositories,accounts}`, with the [query parameters of clicky's cache registry](https://github.com/flanksource/clicky/blob/main/cache/README.md), and the metrics at `GET /api/v1/devtools/cache`. `GET /api/check-folders?tone=&search=` counts the checks of each branch.

## How it works

`gh webhook forward` posts to `/webhook`, where a [`githubevents`](../../git/README.md#github-app-l0-caches) handler checks the signature and stores the event in a recordstore SQLite file. The projector folds the log into the L0 caches. Its `Applied` hook tells of each event and what it changed, which becomes a row of the list. The overview is added up from the caches.

`GET /api/stream` sends server-sent events: a `snapshot` of everything shown, then `rows` that are new or changed, and the `overview`. A browser that connects again gets a new snapshot, so it needs no position in the stream.

All the checks of a commit are one row, which changes in place. Events that others already tell of, such as `workflow_run` beside its check runs, have no row.
