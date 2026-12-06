# page

`page` turns REST, GraphQL Relay, and gRPC pagination inputs into typed keyset requests and builds navigation tokens from fetched rows. Use it for ordered listings with next and previous cursors or numbered links. If you need a component that runs queries or maintains a snapshot across requests, the store must provide that separately.

## Install

```sh
go get github.com/rum-go-framework/page
```

## Example

This REST-style example lists products by unique ID and uses the returned cursor to fetch the second page. The in-memory store applies the same order, anchor, offset, and limit as a database query.

```go
package main

import (
	"fmt"
	"log"
	"net/url"
	"slices"

	"github.com/rum-go-framework/page"
)

type product struct {
	ID   int
	Name string
}

func listProducts(query url.Values, catalog []product) (page.Result[product], error) {
	req, err := page.FromQuery[string, int](query, page.Sorts[string]{"id"})
	if err != nil {
		return page.Result[product]{}, err
	}

	rows := slices.Clone(catalog) // The catalog is already sorted by ID.
	ascending := req.Ascending()
	if !ascending {
		slices.Reverse(rows)
	}
	if anchor := req.Anchor(); anchor != nil {
		rows = slices.DeleteFunc(rows, func(row product) bool {
			if ascending {
				return row.ID <= *anchor
			}
			return row.ID >= *anchor
		})
	}
	rows = rows[min(req.Skip, len(rows)):]
	rows = rows[:min(req.FetchLimit(page.Unknown), len(rows))]
	return page.Build(rows, req, page.Unknown, func(row product) int { return row.ID })
}

func main() {
	catalog := []product{{1, "Mug"}, {2, "Plate"}, {3, "Bowl"}}
	first, err := listProducts(url.Values{"limit": {"2"}}, catalog)
	if err != nil {
		log.Fatal(err)
	}
	second, err := listProducts(url.Values{"cursor": {first.Next}}, catalog)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(first.Items)
	fmt.Println(second.Items)
	// Output:
	// [{1 Mug} {2 Plate}]
	// [{3 Bowl}]
}
```

## Parse client input

The three adapters return a validated `Request[S, K]`. `S` is a string type for
the sort name, and `K` is the cursor key type. Supply a nonempty `Sorts[S]`
allowlist with the default sort first. New requests default to ascending order
and page 1. An omitted or zero size uses `DefaultLimit` (50) for a new request
and keeps the size stored in a cursor. Negative sizes are invalid, and positive
sizes above `MaxLimit` (100) are clamped.

| Adapter | Inputs and navigation |
| --- | --- |
| `FromQuery[S, K](v url.Values, sorts Sorts[S])` | Accepts `limit`, `sort`, case-insensitive `order=asc` or `order=desc`, `cursor`, 1-based `page`, and boolean `last`. A nonempty cursor excludes both the `page` and `last` parameters, even `last=false`. A true `last` excludes a nonzero offset. |
| `FromRelay[S, K](a RelayArgs[S], sorts Sorts[S])` | `RelayArgs[S]` has optional `First, Last *int`, `After, Before *string`, `Sort *S`, and `Desc *bool`. Supply at most one size and one cursor. Send `Next` as `After` and `Prev` as `Before`. Anchored cursors must match the direction of the argument. `Last` without `Before` requests the tail and cannot be combined with a forward anchor. |
| `FromToken[S, K](pageToken string, pageSize int32, orderBy string, sorts Sorts[S])` | Accepts a gRPC page token, page size, and a single sort field with optional lowercase `asc` or `desc`. A bare field specifies ascending order. Return `Next` as `next_page_token`. |

On continuation, omitted sort and order inherit the cursor's settings.
Explicit settings must match, and the token's sort must still be allowed.
Changing the effective size resets `Page` to zero, keeps the anchor and row
skip, and revalidates the skip against the new size.

Use `errors.Is(err, page.ErrInvalid)` for invalid input and map it to HTTP 400
or gRPC `INVALID_ARGUMENT`. Handle store errors and errors from `Build`
separately. `Build` can fail while encoding a navigation token.

## Fetch and build

1. Select the store order from `req.Sort`. For a nonunique sort value, add a
   unique tie-breaker such as a product ID to both the key and the order.
   With PostgreSQL, use non-null columns and index the sort columns in that
   order, for example `(rank, id)`.
2. Order both columns using `req.Ascending()` and apply `req.Anchor()` as an
   exclusive tuple bound when present. Use `>` for ascending fetches and `<`
   for descending fetches. `req.Reversed()` is true for a backward anchor or a
   last-page request, which flips the fetch direction relative to `req.Desc`.
3. Apply `req.Skip` as a row offset after the anchor filter, then fetch up to
   `req.FetchLimit(total)` rows. Ordinary requests fetch one extra row so
   `Build` can detect more results. A REST request for an absolute page uses
   `(page - 1) * limit` rows of offset, up to `MaxOffset` (100,000). Anchored
   requests can skip at most `MaxSkipPages * req.Limit` rows, where
   `MaxSkipPages` is 5.
4. Call `Build(rows, req, total, keyOf)` with the rows in fetch order and the
   same total used for `FetchLimit`. The `keyOf` callback returns the full
   cursor key, which must round-trip through JSON. `Build` trims the lookahead
   row and restores display order.

If you construct a request yourself, call `req.Validate()` before
`FetchLimit`, `Token`, or `Build`. Validation requires a limit from 1 to 100,
a page from 0 to `page.MaxPage` and an in-range skip. `After` and `Before` are mutually
exclusive, and `Last` excludes anchors and skips. Validate the sort against
your listing's allowlist yourself. `req.Token()` encodes without validating,
and `ParseToken[S, K](token)` checks the token format and request bounds without
checking an allowlist.

The package uses synchronous functions with no resources to close. Pass the
request context to your store. `Items` may share the fetched slice's backing
array, and a request's anchor is a pointer. Keep shared inputs read-only or
synchronize access when using them from multiple goroutines.

## Counting and navigation

- Pass `page.Unknown` to skip counting, `page.Total{Rows: n}` for an exact count,
  or `page.Total{Rows: n, Capped: true}` for a lower bound such as `1000+`.
  Use the same filters and authorization for the count and the fetch.
- An exact total gives numbered navigation a dedicated last-page link when the
  last page is a separate destination. An exact last-page fetch reads in
  reverse and uses the final page's remainder, a full page for a nonzero
  multiple of the page size, or zero rows for an empty listing. This aligns
  the last page with a forward walk. With an unknown or capped total, a tail
  request returns the trailing rows and the adapters leave the page number
  unknown.
- For cursor navigation, send back the nonempty `Result.Next` or `Result.Prev`
  token. For numbered navigation, render `Result.Links` in order. The
  `WindowRadius` is 2. Without an exact total, the window shows at most one
  page ahead, followed by a gap if a next page exists. `Link.Current` and
  `Link.Gap` have empty tokens. If `Result.Page` is zero, `Links` is nil.
  An empty fetch returns an empty `Items` slice and no navigation tokens.

## Anti-patterns

| Avoid | Do this |
| --- | --- |
| Fetch only `req.Limit` rows or use display order for backward fetches. | Use `req.FetchLimit(total)` and `req.Ascending()`. Keep the lookahead row and fetch order until `Build` runs. |
| Use an inclusive bound or anchor on a nonunique value alone. | Use an exclusive bound on the same unique key that determines row order to avoid repeats and omissions at the boundary. |
| Keep a cursor when switching sort, direction, or filters, or leave `page` or `last` on a REST cursor link. | Start a new listing when the sort, direction, or filters change. On a cursor link, preserve the original filters, clear `page` and `last`, and pass the token as `cursor`. |
| Trust a token for authorization or assume a walk is a snapshot. | Treat tokens as opaque in clients. They contain unsigned base64url JSON, so enforce authorization on every fetch. Concurrent writes can move page boundaries, and a forward walk can see new rows beyond its anchor. |
