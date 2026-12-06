package page

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Sorts lists the sorts a listing allows. The first is the default.
type Sorts[S ~string] []S

func (s Sorts[S]) parse(name string) (S, error) {
	if name == "" && len(s) > 0 {
		return s[0], nil
	}
	if name != "" && slices.Contains(s, S(name)) {
		return S(name), nil
	}
	return "", fmt.Errorf("%w: unsupported sort %q", ErrInvalid, name)
}

// FromQuery builds a pagination request from REST query parameters.
func FromQuery[S ~string, K any](v url.Values, sorts Sorts[S]) (Request[S, K], error) {
	var zero Request[S, K]
	var token *string
	if cursor := v.Get("cursor"); cursor != "" {
		if v.Has("page") || v.Has("last") {
			return zero, fmt.Errorf("%w: cursor excludes page and last", ErrInvalid)
		}
		token = &cursor
	}
	var limit *int
	if v.Get("limit") != "" {
		n, err := strconv.Atoi(v.Get("limit"))
		if err != nil {
			return zero, fmt.Errorf("%w: limit must be an integer", ErrInvalid)
		}
		limit = &n
	}
	var sort *S
	if name := S(v.Get("sort")); name != "" {
		sort = &name
	}
	var desc *bool
	switch order := strings.ToLower(v.Get("order")); order {
	case "":
	case "asc", "desc":
		reverse := order == "desc"
		desc = &reverse
	default:
		return zero, fmt.Errorf("%w: order must be asc or desc", ErrInvalid)
	}

	req, err := requestFromInputs[S, K](token, limit, sort, desc, sorts)
	if err != nil {
		return zero, err
	}
	if v.Has("page") {
		n, err := strconv.Atoi(v.Get("page"))
		if err != nil || n < 1 {
			return zero, fmt.Errorf("%w: page must be a positive integer", ErrInvalid)
		}
		// Check before multiplying so a large page number cannot wrap around.
		if n-1 > MaxOffset/req.Limit {
			return zero, fmt.Errorf("%w: page exceeds the maximum offset of %d", ErrInvalid, MaxOffset)
		}
		req.Page, req.Skip = n, (n-1)*req.Limit
	}
	if v.Has("last") {
		last, err := strconv.ParseBool(v.Get("last"))
		if err != nil {
			return zero, fmt.Errorf("%w: last must be a boolean", ErrInvalid)
		}
		if last {
			req.Last, req.Page = true, 0
		}
	}
	return req, req.Validate()
}

// RelayArgs holds pagination and order arguments from a Relay connection resolver.
type RelayArgs[S ~string] struct {
	First, Last   *int
	After, Before *string
	Sort          *S
	Desc          *bool
}

// FromRelay builds a pagination request from Relay connection arguments.
func FromRelay[S ~string, K any](a RelayArgs[S], sorts Sorts[S]) (Request[S, K], error) {
	var zero Request[S, K]
	if a.After != nil && a.Before != nil {
		return zero, fmt.Errorf("%w: after and before are mutually exclusive", ErrInvalid)
	}
	if a.First != nil && a.Last != nil {
		return zero, fmt.Errorf("%w: first and last are mutually exclusive", ErrInvalid)
	}
	token := a.After
	if a.Before != nil {
		token = a.Before
	}
	limit := a.First
	if a.Last != nil {
		limit = a.Last
	}
	req, err := requestFromInputs[S, K](token, limit, a.Sort, a.Desc, sorts)
	if err != nil {
		return zero, err
	}
	// Anchorless tokens (first page, last page) are valid in either argument: Prev of page 2 is one.
	if req.Anchor() != nil && (req.Before != nil) != (a.Before != nil) {
		return zero, fmt.Errorf("%w: cursor direction does not match the argument", ErrInvalid)
	}
	if a.Last != nil && a.Before == nil {
		req.Last, req.Page = true, 0
	}
	return req, req.Validate()
}

// FromToken builds a pagination request from gRPC page_token, page_size and order_by fields.
func FromToken[S ~string, K any](pageToken string, pageSize int32, orderBy string, sorts Sorts[S]) (Request[S, K], error) {
	var zero Request[S, K]
	var token *string
	if pageToken != "" {
		token = &pageToken
	}
	var limit *int
	if pageSize != 0 {
		n := int(pageSize)
		limit = &n
	}
	var sort *S
	var desc *bool
	fields := strings.Fields(orderBy)
	if len(fields) > 0 {
		if len(fields) > 2 || strings.Contains(fields[0], ",") {
			return zero, fmt.Errorf("%w: order_by must specify a single sort field", ErrInvalid)
		}
		name := S(fields[0])
		reverse := false
		if len(fields) == 2 {
			switch fields[1] {
			case "asc":
			case "desc":
				reverse = true
			default:
				return zero, fmt.Errorf("%w: order_by direction must be asc or desc", ErrInvalid)
			}
		}
		sort, desc = &name, &reverse
	}
	req, err := requestFromInputs[S, K](token, limit, sort, desc, sorts)
	if err != nil {
		return zero, err
	}
	return req, req.Validate()
}

func requestFromInputs[S ~string, K any](token *string, limit *int, sort *S, desc *bool, sorts Sorts[S]) (Request[S, K], error) {
	var zero Request[S, K]
	size := DefaultLimit
	if limit != nil {
		if *limit < 0 {
			return zero, fmt.Errorf("%w: limit must be nonnegative", ErrInvalid)
		}
		if *limit > 0 {
			size = min(*limit, MaxLimit)
		}
	}
	if token == nil {
		var name string
		if sort != nil {
			name = string(*sort)
		}
		selected, err := sorts.parse(name)
		if err != nil {
			return zero, err
		}
		return Request[S, K]{Limit: size, Sort: selected, Desc: desc != nil && *desc, Page: 1}, nil
	}

	req, err := ParseToken[S, K](*token)
	if err != nil {
		return zero, err
	}
	if !slices.Contains(sorts, req.Sort) {
		return zero, fmt.Errorf("%w: unsupported token sort %q", ErrInvalid, req.Sort)
	}
	if sort != nil && *sort != req.Sort {
		return zero, fmt.Errorf("%w: sort does not match the token", ErrInvalid)
	}
	if desc != nil && *desc != req.Desc {
		return zero, fmt.Errorf("%w: order does not match the token", ErrInvalid)
	}
	// Zero means "not given" everywhere, so it keeps the token's size like an omitted limit.
	if limit != nil && *limit > 0 && size != req.Limit {
		req.Limit, req.Page = size, 0
	}
	return req, nil
}
