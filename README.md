# page

`page` turns REST, GraphQL Relay, and gRPC pagination inputs into typed keyset
requests and builds navigation tokens from fetched rows. Use it for ordered
listings with next and previous cursors or numbered links.

The store handles queries and any snapshots across requests.

## Install

Add the module to your project.

```sh
go get github.com/rum-go-framework/page
```

## Example

This REST-style example lists products by unique ID and uses the returned
cursor to fetch the second page. The in-memory store applies the same order,
anchor, offset, and limit as a database query.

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

func listProducts(
	query url.Values,
	catalog []product,
) (page.Result[product], error) {
	req, err := page.FromQuery[string, int](query, page.Sorts[string]{"id"})
	if err != nil {
		return page.Result[product]{}, err
	}

	// The catalog is already sorted by ID.
	rows := slices.Clone(catalog)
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
	return page.Build(rows, req, page.Unknown, func(row product) int {
		return row.ID
	})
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
allowlist with the default sort first.

### FromQuery

Parse pagination parameters from a REST query.

```go
func FromQuery[S ~string, K any](
	v url.Values, sorts Sorts[S],
) (Request[S, K], error)
```

Accepts `limit`, `sort`, `cursor`, 1-based `page`, and boolean `last`.
The `order` parameter accepts `asc` or `desc` regardless of case.

A nonempty cursor excludes both `page` and `last`, even `last=false`.
A true `last` excludes a nonzero offset.

### FromRelay

Parse pagination arguments from a GraphQL Relay request.

```go
func FromRelay[S ~string, K any](
	a RelayArgs[S], sorts Sorts[S],
) (Request[S, K], error)
```

`RelayArgs[S]` has four groups of optional fields.

- Sizes `First` and `Last` are `*int`.
- Cursors `After` and `Before` are `*string`.
- `Sort` is `*S`.
- `Desc` is `*bool`.

Supply at most one size and one cursor. Send `Next` as `After` and `Prev` as
`Before`. Anchored cursors must match the direction of the argument.

`Last` without `Before` requests the tail and excludes a forward anchor.

### FromToken

Parse a gRPC page token, page size, and sort order.

```go
func FromToken[S ~string, K any](
	pageToken string, pageSize int32, orderBy string, sorts Sorts[S],
) (Request[S, K], error)
```

The order accepts a single sort field with optional lowercase `asc` or `desc`.
A bare field specifies ascending order. Return `Next` as `next_page_token`.

### Defaults and continuation

- New requests default to ascending order and page 1.
- An omitted or zero size uses `DefaultLimit` (50) for a new request and keeps
  the size stored in a cursor.
- Negative sizes are invalid. Sizes above `MaxLimit` (100) are clamped.

On continuation, omitted sort and order inherit the cursor's settings.
Explicit settings must match, and the token's sort must still be allowed.

Changing the effective size resets `Page` to zero, keeps the anchor and row
skip, and revalidates the skip against the new size.

## Fetch and build

### Sort key

Select the store order from `req.Sort`. For a nonunique sort value, add a unique
tie-breaker such as a product ID to both the key and the order.

With PostgreSQL, use non-null columns and index the sort columns in that order,
for example `(rank, id)`.

### Fetch direction and anchor

Order both columns using `req.Ascending()`. When `req.Anchor()` is present,
apply it as an exclusive tuple bound. Use `>` for ascending fetches and `<`
for descending fetches.

`req.Reversed()` is true for a backward anchor or a last-page request, which
flips the fetch direction relative to `req.Desc`.

### Offset and fetch limit

Apply `req.Skip` as a row offset after the anchor filter, then fetch up to
`req.FetchLimit(total)` rows. Ordinary requests fetch one extra row so `Build`
can detect more results.

A REST request for an absolute page uses `(page - 1) * limit` rows of offset,
up to `MaxOffset` (100,000). Anchored requests can skip at most
`MaxSkipPages * req.Limit` rows, where `MaxSkipPages` is 5.

### Build

Build the page and its navigation from the fetched rows.

```go
func Build[T any, S ~string, K any](
	rows []T, req Request[S, K], total Total, keyOf func(T) K,
) (Result[T], error)
```

Pass the rows in fetch order and use the same total as `FetchLimit`. The
`keyOf` callback returns the full cursor key, which must round-trip through
JSON. `Build` trims the lookahead row and restores display order.

### Manually constructed requests

If you construct a request yourself, call `req.Validate()` before
`FetchLimit`, `Token`, or `Build`.

- The limit must be from 1 to 100.
- The page must be from 0 to `page.MaxPage`.
- The skip must be in range.
- `After` and `Before` are mutually exclusive.
- `Last` excludes anchors and skips.

Validate the sort against your listing's allowlist yourself. `req.Token()`
encodes without validating. `ParseToken[S, K]` checks the token format and
request bounds without checking an allowlist.

## Counting and navigation

### Totals

- Pass `page.Unknown` to skip counting.
- Pass `page.Total{Rows: n}` for an exact count.
- Pass `page.Total{Rows: n, Capped: true}` for a lower bound such as `1000+`.

Use the same filters and authorization for the count and the fetch.

### Last page

An exact total gives numbered navigation a dedicated last-page link when the
last page is a separate destination.

An exact last-page fetch reads in reverse to align the last page with a forward
walk. It fetches the final page's remainder, a full page for a nonzero multiple
of the page size, or zero rows for an empty listing.

With an unknown or capped total, a tail request returns the trailing rows and
the adapters leave the page number unknown.

### Navigation results

For cursor navigation, send back the nonempty `Result.Next` or `Result.Prev`
token. For numbered navigation, render `Result.Links` in order.

- `WindowRadius` is 2.
- Without an exact total, the window shows at most one page ahead and adds a
  gap if a next page exists.
- `Link.Current` and `Link.Gap` have empty tokens.
- If `Result.Page` is zero, `Links` is nil.
- An empty fetch returns an empty `Items` slice and no navigation tokens.

## Errors

Use `errors.Is(err, page.ErrInvalid)` for invalid input and map it to HTTP 400
or gRPC `INVALID_ARGUMENT`.

Handle store errors and errors from `Build` separately. `Build` can fail while
encoding a navigation token.

## Concurrency and lifecycle

The package uses synchronous functions with no resources to close. Pass the
request context to your store.

`Items` may share the fetched slice's backing array, and a request's anchor is
a pointer. Keep shared inputs read-only or synchronize access when using them
from multiple goroutines.

## Anti-patterns

### Fetching only `req.Limit` rows or using display order for backward fetches

Use `req.FetchLimit(total)` and `req.Ascending()`. Keep the lookahead row so
`Build` can detect more results, and preserve the fetch order until `Build`
restores display order.

### Using an inclusive bound or anchoring on a nonunique value alone

Use an exclusive bound on the same unique key that determines row order to
avoid repeats and omissions at the boundary.

### Reusing a cursor after changing sort, direction, or filters

Start a new listing when the sort, direction, or filters change.

### Leaving `page` or `last` on a REST cursor link

Preserve the original filters, clear `page` and `last`, and pass the token as
`cursor`.

### Trusting a token for authorization

Treat tokens as opaque in clients. They contain unsigned base64url JSON, so
enforce authorization on every fetch.

### Assuming a walk is a snapshot

Concurrent writes can move page boundaries, and a forward walk can see new
rows beyond its anchor.
