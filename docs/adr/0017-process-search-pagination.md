# ADR-0017: Process list search and pagination

- Status: Accepted
- Date: 2026-12-10

## Context

The process view was a single on-demand request that returned the top 100
processes by CPU. There was no way to find a process outside that page or to
inspect more than 100 entries. The process list is also the most expensive
on-demand collector: it samples CPU twice and reads per-process metadata.

## Decision

- The agent receives `query`, `offset`, and `limit` in `ProcessRequest`.
- Filtering happens **on the agent**, before sorting and paging, by
  case-insensitive name, user, or PID substring. This makes search cover every
  process, not only a pre-truncated top page.
- The agent sorts by CPU descending, then name, applies `offset`, and returns
  `limit` entries. The agent caps a page at 500; the server caps API requests at
  200.
- The dashboard uses 50-entry pages, a search box, and **Load more**; it keeps the
  search input and refresh action on one row.
- There is no total count. The client infers another page when a full page is
  returned. An empty next page ends the list.

## Consequences

- Search is complete even for low-CPU processes and entries beyond the first
  page.
- The agent fetches name and user for every process before filtering, rather
  than only for the survivors. This increases the cost of a process request,
  which remains on demand.
- The CPU sample is still the existing ~200 ms two-sample window; search and
  paging do not improve CPU accuracy.
- Agents before `v0.0.12` ignore query/offset and return their top page; the
  dashboard should be rolled out with the agent update.
- No server-side process cache or index; the server remains stateless.

## Alternatives considered

- **Client-side filtering** — only filters the top 100 already returned; cannot
  find processes outside that page.
- **Fetch all processes to the browser** — large payload and CPU/user metadata
  exposure; pagination would be client-only.
- **Server-side filtering after the top page** — cannot find processes the agent
  already truncated.
