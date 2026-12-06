// Package page builds keyset pagination requests and navigation tokens.
package page

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

const (
	// DefaultLimit is the default number of rows per page.
	DefaultLimit = 50
	// MaxLimit is the largest supported page size.
	MaxLimit = 100
	// WindowRadius is the number of nearby pages shown on either side of the current page.
	WindowRadius = 2
	// MaxSkipPages limits how many pages a relative jump can skip past its anchor.
	MaxSkipPages = 5
	// MaxOffset limits the row offset of an absolute jump to protect the store.
	MaxOffset = 100_000
	// MaxPage bounds page numbers so that page arithmetic cannot overflow.
	MaxPage = 1_000_000_000
)

// ErrInvalid identifies invalid client input.
var ErrInvalid = errors.New("page: invalid request")

// Request describes a page to fetch in the given sort order.
type Request[S ~string, K any] struct {
	Limit  int
	Sort   S
	Desc   bool
	After  *K  // Exclusive lower bound in display order.
	Before *K  // Exclusive upper bound in display order.
	Skip   int // Rows to skip in fetch order after applying the anchor.
	Last   bool
	Page   int // Zero indicates an unknown page number.
}

// Anchor returns the exclusive key bound, if present.
func (r Request[S, K]) Anchor() *K {
	if r.After != nil {
		return r.After
	}
	return r.Before
}

// Reversed reports whether the store must fetch rows in reverse display order.
func (r Request[S, K]) Reversed() bool {
	return r.Before != nil || r.Last
}

// Ascending reports whether the store should fetch in ascending key order.
func (r Request[S, K]) Ascending() bool {
	return r.Desc == r.Reversed()
}

// FetchLimit returns the number of rows the store should fetch for a valid request.
func (r Request[S, K]) FetchLimit(t Total) int {
	if !r.Last || !t.exact() {
		return r.Limit + 1
	}
	if t.Rows == 0 {
		return 0
	}
	// The final page must start at the same boundary as a forward walk.
	return int((t.Rows-1)%int64(r.Limit)) + 1
}

// Validate checks the request bounds and pagination options.
func (r Request[S, K]) Validate() error {
	if r.Limit < 1 || r.Limit > MaxLimit {
		return fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalid, MaxLimit)
	}
	if r.Page < 0 || r.Page > MaxPage {
		return fmt.Errorf("%w: page must be between 0 and %d", ErrInvalid, MaxPage)
	}
	if r.After != nil && r.Before != nil {
		return fmt.Errorf("%w: after and before are mutually exclusive", ErrInvalid)
	}
	anchor := r.Anchor()
	if r.Last && (anchor != nil || r.Skip != 0) {
		return fmt.Errorf("%w: last excludes anchors and skip", ErrInvalid)
	}
	maxSkip := MaxOffset
	if anchor != nil {
		maxSkip = MaxSkipPages * r.Limit
	}
	if r.Skip < 0 || r.Skip > maxSkip {
		return fmt.Errorf("%w: skip must be between 0 and %d", ErrInvalid, maxSkip)
	}
	return nil
}

// Total is the row count behind a listing.
type Total struct {
	Rows   int64 // A negative value indicates an uncounted listing.
	Capped bool  // The actual count is at least Rows.
}

// Unknown represents a listing whose rows have not been counted.
var Unknown = Total{Rows: -1}

func (t Total) exact() bool {
	return t.Rows >= 0 && !t.Capped
}

func (t Total) lastPage(limit int) int {
	if !t.exact() {
		return 0
	}
	if t.Rows == 0 {
		return 1
	}
	// Compare in int64 so the conversion is safe on 32-bit platforms.
	return int(min((t.Rows-1)/int64(limit)+1, MaxPage))
}

// Link is a numbered page or a gap in the navigation window.
type Link struct {
	Page    int
	Token   string // Empty for the current page and gaps.
	Current bool
	Gap     bool
}

// Result holds display-order items and the available navigation.
type Result[T any] struct {
	Items      []T
	Next, Prev string // Empty when the corresponding page is unavailable.
	Page       int    // Zero indicates an unknown page number.
	Total      Total
	Links      []Link // Nil when the page number is unknown.
}

// Build turns rows fetched in query order for a valid request into a page.
func Build[T any, S ~string, K any](rows []T, req Request[S, K], total Total, keyOf func(T) K) (Result[T], error) {
	lastPage := total.lastPage(req.Limit)
	exactLast := req.Last && total.exact()
	result := Result[T]{Page: req.Page, Total: total}
	if exactLast {
		result.Page = lastPage
	}
	if len(rows) == 0 {
		result.Items = []T{}
		if result.Page > 0 {
			result.Links = []Link{{Page: result.Page, Current: true}}
		}
		return result, nil
	}

	more := len(rows) > req.Limit
	if !exactLast {
		rows = rows[:min(len(rows), req.Limit)]
	}
	var hasNext, hasPrev bool
	switch {
	case exactLast:
		hasPrev = total.Rows > int64(len(rows))
	case req.Last:
		hasPrev = more
	case req.Before != nil:
		hasPrev, hasNext = more, true
	default:
		hasPrev, hasNext = req.After != nil || req.Skip > 0, more
	}
	if result.Page >= MaxPage {
		hasNext = false // a token for the next page would fail ParseToken
	}
	if req.Reversed() {
		rows = slices.Clone(rows)
		slices.Reverse(rows)
	}
	result.Items = rows

	tokenAt := func(page, delta int, last bool) (string, error) {
		target := Request[S, K]{Limit: req.Limit, Sort: req.Sort, Desc: req.Desc, Page: page, Last: last}
		if last || page == 1 {
			return target.Token()
		}
		if delta < 0 {
			key := keyOf(rows[0])
			target.Before, target.Skip = &key, (-delta-1)*req.Limit
		} else {
			key := keyOf(rows[len(rows)-1])
			target.After, target.Skip = &key, (delta-1)*req.Limit
		}
		return target.Token()
	}

	var err error
	if hasNext {
		var nextPage int
		if result.Page > 0 {
			nextPage = result.Page + 1
		}
		result.Next, err = tokenAt(nextPage, 1, false)
		if err != nil {
			return Result[T]{}, err
		}
	}
	if hasPrev {
		result.Prev, err = tokenAt(max(0, result.Page-1), -1, false)
		if err != nil {
			return Result[T]{}, err
		}
	}
	if result.Page > 0 {
		result.Links, err = numberedLinks(result.Page, lastPage, hasNext, tokenAt)
		if err != nil {
			return Result[T]{}, err
		}
	}
	return result, nil
}

func numberedLinks(page, lastPage int, hasNext bool, tokenAt func(int, int, bool) (string, error)) ([]Link, error) {
	var links []Link
	var previous int
	appendPage := func(target int) error {
		if target <= previous {
			return nil
		}
		link := Link{Page: target, Current: target == page}
		if !link.Current {
			token, err := tokenAt(target, target-page, target == lastPage && target != 1)
			if err != nil {
				return err
			}
			link.Token = token
		}
		if previous > 0 && target-previous > 1 {
			links = append(links, Link{Gap: true})
		}
		links = append(links, link)
		previous = target
		return nil
	}

	if err := appendPage(1); err != nil {
		return nil, err
	}
	start := max(1, page-WindowRadius)
	end := page
	switch {
	case lastPage > 0:
		end = min(page+WindowRadius, lastPage)
	case hasNext:
		end = page + 1 // without an exact total only the next page is known to exist
	}
	for target := start; target <= end; target++ {
		if err := appendPage(target); err != nil {
			return nil, err
		}
	}
	if lastPage > 0 {
		if err := appendPage(lastPage); err != nil {
			return nil, err
		}
	} else if hasNext {
		links = append(links, Link{Gap: true})
	}
	return links, nil
}

type wireToken[S ~string] struct {
	Version int             `json:"v"`
	Sort    S               `json:"s,omitempty"`
	Desc    bool            `json:"d,omitempty"`
	Limit   int             `json:"n,omitempty"`
	Key     json.RawMessage `json:"k,omitempty"`
	Before  bool            `json:"b,omitempty"`
	Skip    int             `json:"sk,omitempty"`
	Last    bool            `json:"l,omitempty"`
	Page    int             `json:"p,omitempty"`
}

// Token encodes the request as an opaque URL-safe string.
func (r Request[S, K]) Token() (string, error) {
	wire := wireToken[S]{
		Version: 1, Sort: r.Sort, Desc: r.Desc, Limit: r.Limit, Before: r.Before != nil,
		Skip: r.Skip, Last: r.Last, Page: r.Page,
	}
	if anchor := r.Anchor(); anchor != nil {
		key, err := json.Marshal(anchor)
		if err != nil {
			return "", fmt.Errorf("page: encode anchor: %w", err)
		}
		wire.Key = key
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return "", fmt.Errorf("page: encode token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// ParseToken decodes and validates a token for the given sort and key types.
func ParseToken[S ~string, K any](token string) (Request[S, K], error) {
	var req Request[S, K]
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return req, fmt.Errorf("%w: decode token: %v", ErrInvalid, err)
	}
	var wire wireToken[S]
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return req, fmt.Errorf("%w: decode token: %v", ErrInvalid, err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return req, fmt.Errorf("%w: token must contain a single JSON value", ErrInvalid)
	}
	if wire.Version != 1 {
		return req, fmt.Errorf("%w: unsupported token version %d", ErrInvalid, wire.Version)
	}
	if wire.Before && wire.Key == nil {
		return req, fmt.Errorf("%w: before requires an anchor", ErrInvalid)
	}

	req = Request[S, K]{Limit: wire.Limit, Sort: wire.Sort, Desc: wire.Desc, Skip: wire.Skip, Last: wire.Last, Page: wire.Page}
	if wire.Key != nil {
		// A key that encodes as JSON null is distinct from an absent anchor.
		var key K
		decoder := json.NewDecoder(bytes.NewReader(wire.Key))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&key); err != nil {
			return Request[S, K]{}, fmt.Errorf("%w: decode anchor: %v", ErrInvalid, err)
		}
		if wire.Before {
			req.Before = &key
		} else {
			req.After = &key
		}
	}
	if err := req.Validate(); err != nil {
		return Request[S, K]{}, err
	}
	return req, nil
}
