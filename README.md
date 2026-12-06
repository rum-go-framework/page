# page

REST, GraphQL Relay, and gRPC AIP-158 adapters all build the same typed
`Request[S, K]` and pass it to the store. Pagination uses keyset (seek) queries
underneath. The module parses inputs and builds navigation tokens and results.
It never runs queries.

## Choosing a style

**Numbered pages** (`1 … 48 49 50 … 445`) suit catalogs, search results people
compare or return to, and back-office tables. Users already know how to navigate
them and can use page numbers as landmarks.

- The first page reads from the start of the index. The last page reads in
  reverse order, with a limit equal to the remainder of the exact count divided
  by the page size. A zero remainder uses a full page for a nonempty listing.
  This puts the last page on the same boundary as counting forward from page 1.
- Nearby pages seek from an edge of the current page and may skip a bounded
  number of rows after the anchor. Only a typed-in absolute page number uses an
  offset from the start of the listing, capped at `MaxOffset` rows.
- The window needs an exact total to show the last-page link. Without one it
  shows page 1, nearby pages through the current page, and the next page and a
  trailing gap when another page exists.

**Cursors** (`Next` and `Prev`) suit infinite scroll, feeds, APIs, exports, and
listings that change often. A cursor resumes from the last row seen in the
direction of travel and needs no total. Both styles use the same `Request`.
A cursor client simply ignores `Result.Page` and `Result.Links`.

## Why keyset, not OFFSET

PostgreSQL reads and discards every row skipped by `OFFSET`, so deep pages get
slower. Inserts or deletes ahead of an offset shift the remaining rows and can
make consecutive pages repeat or skip rows.

A keyset query seeks from the last row seen using its sort value and unique
tie-breaker. Page numbers can drift under concurrent writes. Walking forward
with an exclusive anchor and unchanged sort keys avoids duplicates and omissions
caused by shifts before the anchor. A forward walk can see new rows that sort
after its current anchor.

## Counting

PostgreSQL must scan the matching rows or index entries for `COUNT(*)`. Counting
is optional. Pass `page.Unknown` when the listing needs no count, or
`page.Total{Rows: n}` for an exact count. Apply the same filters and authorization
as in the page query.

For a display like `1000+`, stop counting at 1000 with a limited subquery.
Set `Capped` when the count reaches 1000 to report a lower bound.

```sql
SELECT count(*) FROM (
    SELECT 1 FROM products WHERE catalog_id = $1 LIMIT 1000
) AS counted;
```

Only an exact `Total` produces a dedicated last-page link. An explicit last-page
request with `Unknown` or a capped total returns the trailing rows with an unknown
page number. With an exact total it returns the numbered last page.

## Store side

Use a sort column and a unique `NOT NULL` tie-breaker, both ordered in the same
direction. Back them with an index on `(sort_col, id)`. Nullable sort columns
are unsupported.

For a validated request, pass `req.FetchLimit(total)` as `LIMIT` and `req.Skip`
as `OFFSET`. Apply `req.Anchor()` as an exclusive tuple bound when it is present.
Use `>` and ascending order when `req.Ascending()` is true, or `<` and descending
order otherwise. `Ascending()` accounts for backward requests and last-page
requests as well as display order.

For one sort, the four PostgreSQL query shapes are below. `$1` is the catalog
filter, `$2` is the fetch limit, `$3` is the row skip, and `$4` and `$5` are the
anchor's sort value and ID.

```sql
SELECT sort_col, id FROM products WHERE catalog_id = $1
ORDER BY sort_col ASC, id ASC LIMIT $2 OFFSET $3;

SELECT sort_col, id FROM products WHERE catalog_id = $1
ORDER BY sort_col DESC, id DESC LIMIT $2 OFFSET $3;

SELECT sort_col, id FROM products
WHERE catalog_id = $1 AND (sort_col, id) > ($4, $5)
ORDER BY sort_col ASC, id ASC LIMIT $2 OFFSET $3;

SELECT sort_col, id FROM products
WHERE catalog_id = $1 AND (sort_col, id) < ($4, $5)
ORDER BY sort_col DESC, id DESC LIMIT $2 OFFSET $3;
```

The companion `sqlc-gen-paginate` plugin generates these query shapes (work in
progress).

Pass the rows in query order to `Build`. For ordinary fetches, `FetchLimit`
requests one extra row so `Build` can detect whether there are more rows. `Build`
returns `Items` in display order, along with the available navigation.

```go
type ProductKey struct {
    SortValue int64
    ID        int64
}

type Product struct {
    Rank int64
    ID   int64
}

func buildProducts(rows []Product, req page.Request[string, ProductKey], total page.Total) (page.Result[Product], error) {
    return page.Build(rows, req, total, func(p Product) ProductKey {
        return ProductKey{SortValue: p.Rank, ID: p.ID}
    })
}
```

## Where it belongs (DDD)

Pagination belongs in the application read side. Keep it out of the domain
model and leave domain repositories unpaginated. The query service port accepts
`Request[S, K]` and returns read DTOs in `Result[T]`. Define `S` (sort) and `K`
(key) as application types and convert them to database types in the adapter.

## Transports

`Sorts[S]` lists the allowed sort values. Its first entry is the default, with
ascending order by default. A missing or zero size starts a new listing at
`DefaultLimit`. A negative size is invalid and a positive size above `MaxLimit`
is clamped. With a cursor, an omitted size keeps the token's size. An explicit
size change clears the page number.

| Transport | Entry point | Inputs |
| --- | --- | --- |
| REST | `FromQuery` | `limit`, `sort`, `order` (`asc` or `desc`), `cursor`, `page` (1-based), `last` (boolean). A cursor excludes `page` and `last`. |
| GraphQL Relay | `FromRelay` | `RelayArgs[S]` has `First`, `Last`, `After`, `Before`, `Sort`, and `Desc`. Send `Next` in `after` and `Prev` in `before`. |
| gRPC AIP-158 | `FromToken` | `page_token`, `page_size` (`int32`), and `order_by` (one sort field with an optional `asc` or `desc`). Return `Next` as `next_page_token`. |

Invalid inputs wrap `ErrInvalid`. Map it to HTTP 400 or gRPC `INVALID_ARGUMENT`.
For example, the REST handler can parse the request before calling the store.

```go
func readPage(w http.ResponseWriter, r *http.Request) (page.Request[string, ProductKey], bool) {
    req, err := page.FromQuery[string, ProductKey](r.URL.Query(), page.Sorts[string]{"rank"})
    if errors.Is(err, page.ErrInvalid) {
        http.Error(w, "invalid pagination", http.StatusBadRequest)
        return req, false
    }
    if err != nil {
        http.Error(w, "pagination failed", http.StatusInternalServerError)
        return req, false
    }
    return req, true
}
```

## Rendering the window

Render the entries of `Result.Links` in order. A gap or current page has an empty
`Token`. A numbered link sends its `Token` as the REST `cursor` parameter. Keep
any listing filters in the link URL.

```go
for _, link := range result.Links {
    switch {
    case link.Gap:
        fmt.Fprint(w, "… ")
    case link.Current:
        fmt.Fprintf(w, `<strong aria-current="page">%d</strong> `, link.Page)
    default:
        query := r.URL.Query()
        query.Del("page")
        query.Del("last")
        query.Set("cursor", link.Token)
        fmt.Fprintf(w, `<a href="?%s">%d</a> `, html.EscapeString(query.Encode()), link.Page)
    }
}
```

## Tokens

Treat tokens as opaque. They contain unsigned base64url JSON. Tampering can
select another page of data the caller can already list. Enforce authorization
in every query and keep authorization decisions out of tokens. Changing the
sort or order while supplying a cursor is an error. Start again from page 1
without the cursor when changing either.

## Limits

| Constant | Value | Meaning |
| --- | ---: | --- |
| `DefaultLimit` | 50 | Default rows per page |
| `MaxLimit` | 100 | Maximum rows per page |
| `WindowRadius` | 2 | Nearby pages on either side of the current page |
| `MaxSkipPages` | 5 | Maximum pages' worth of rows skipped after an anchor |
| `MaxOffset` | 100,000 | Maximum row offset for an absolute jump |
