package page

import (
	"encoding/base64"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type testSort string

const idSort testSort = "id"

type testRequest = Request[testSort, int]

func fetchTestRows(sorted []int, req testRequest, total Total) []int {
	rows := slices.Clone(sorted)
	if !req.Ascending() {
		slices.Reverse(rows)
	}
	anchor := req.Anchor()
	if anchor != nil {
		rows = slices.DeleteFunc(rows, func(row int) bool {
			if req.Ascending() {
				return row <= *anchor
			}
			return row >= *anchor
		})
	}
	rows = rows[min(req.Skip, len(rows)):]
	return rows[:min(req.FetchLimit(total), len(rows))]
}

func buildTestPage(t *testing.T, sorted []int, req testRequest, total Total) Result[int] {
	t.Helper()
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	result, err := Build(fetchTestRows(sorted, req, total), req, total, func(row int) int { return row })
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func parseTestToken(t *testing.T, token string) testRequest {
	t.Helper()
	req, err := ParseToken[testSort, int](token)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func linkTestToken(t *testing.T, links []Link, page int) string {
	t.Helper()
	for _, link := range links {
		if link.Page == page && link.Token != "" {
			return link.Token
		}
	}
	t.Fatalf("no token for page %d in %+v", page, links)
	return ""
}

func TestWalkPages(t *testing.T) {
	sorted := make([]int, 23)
	for i := range sorted {
		sorted[i] = i + 1
	}
	total := Total{Rows: int64(len(sorted))}
	for _, order := range []struct {
		name string
		desc bool
	}{
		{name: "ascending"},
		{name: "descending", desc: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			const limit, last = 5, 5
			display := slices.Clone(sorted)
			if order.desc {
				slices.Reverse(display)
			}
			firstReq := testRequest{Limit: limit, Sort: idSort, Desc: order.desc, Page: 1}
			firstToken, err := firstReq.Token()
			if err != nil {
				t.Fatal(err)
			}
			for _, walk := range []struct {
				name  string
				start testRequest
				page  int
				step  int
			}{
				{"forward", firstReq, 1, 1},
				{"backward", testRequest{Limit: limit, Sort: idSort, Desc: order.desc, Last: true}, last, -1},
			} {
				t.Run(walk.name, func(t *testing.T) {
					req := walk.start
					var all []int
					for page := walk.page; page >= 1 && page <= last; page += walk.step {
						got := buildTestPage(t, sorted, req, total)
						start := (page - 1) * limit
						want := display[start:min(start+limit, len(display))]
						if got.Page != page || !slices.Equal(got.Items, want) || got.Total != total {
							t.Fatalf("page %d: got %+v, want rows %v and total %+v", page, got, want, total)
						}
						if (got.Prev == "") != (page == 1) || (got.Next == "") != (page == last) {
							t.Fatalf("page %d: unexpected navigation %+v", page, got)
						}
						if page == 2 && got.Prev != firstToken {
							t.Fatalf("page 2 prev = %q, want first-page token %q", got.Prev, firstToken)
						}
						if walk.step > 0 {
							all = append(all, got.Items...)
							if got.Next != "" {
								req = parseTestToken(t, got.Next)
							}
						} else {
							all = append(slices.Clone(got.Items), all...)
							if got.Prev != "" {
								req = parseTestToken(t, got.Prev)
							}
						}
					}
					if !slices.Equal(all, display) {
						t.Fatalf("walk got %v, want %v", all, display)
					}
				})
			}

			for _, jump := range []struct {
				from, to      int
				last          bool
				after, before int
				skip          int
			}{
				{from: 2, to: 4, after: 9, skip: limit},
				{from: 4, to: 2, before: 15, skip: limit},
				{from: 4, to: 1},
				{from: 3, to: 5, last: true},
				{from: 5, to: 3, before: 20, skip: limit},
			} {
				from := firstReq
				from.Page, from.Skip = jump.from, (jump.from-1)*limit
				got := buildTestPage(t, sorted, from, total)
				token := linkTestToken(t, got.Links, jump.to)
				req := parseTestToken(t, token)
				want := testRequest{Limit: limit, Sort: idSort, Desc: order.desc, Page: jump.to, Last: jump.last, Skip: jump.skip}
				if jump.after != 0 {
					want.After = &display[jump.after]
				}
				if jump.before != 0 {
					want.Before = &display[jump.before]
				}
				if !reflect.DeepEqual(req, want) {
					t.Fatalf("jump %d to %d: got %+v, want %+v", jump.from, jump.to, req, want)
				}
				got = buildTestPage(t, sorted, req, total)
				start := (jump.to - 1) * limit
				if got.Page != jump.to || !slices.Equal(got.Items, display[start:min(start+limit, len(display))]) {
					t.Fatalf("jump %d to %d: got %+v", jump.from, jump.to, got)
				}
			}
		})
	}
}

func TestLinks(t *testing.T) {
	sorted := make([]int, 49)
	for i := range sorted {
		sorted[i] = i + 1
	}
	exact := Total{Rows: int64(len(sorted))}
	for _, tt := range []struct {
		name        string
		total       Total
		page, skip  int
		last        bool
		want        []int
		wantCurrent int
	}{
		{"first", exact, 1, 0, false, []int{1, 2, 3, 0, 10}, 1},
		{"middle", exact, 5, 20, false, []int{1, 0, 3, 4, 5, 6, 7, 0, 10}, 5},
		{"last", exact, 0, 0, true, []int{1, 0, 8, 9, 10}, 10},
		{"unknown with next", Unknown, 4, 15, false, []int{1, 2, 3, 4, 5, 0}, 4},
		{"unknown at end", Unknown, 10, 45, false, []int{1, 0, 8, 9, 10}, 10},
		{"unknown page", Unknown, 0, 0, false, nil, 0},
		{"capped", Total{Rows: 10, Capped: true}, 4, 15, false, []int{1, 2, 3, 4, 5, 0}, 4},
		{"empty", exact, 11, 50, false, []int{11}, 11},
		{"empty last", Total{}, 0, 0, true, []int{1}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows := sorted
			if tt.total == (Total{}) {
				rows = nil
			}
			got := buildTestPage(t, rows, testRequest{Limit: 5, Sort: idSort, Page: tt.page, Skip: tt.skip, Last: tt.last}, tt.total)
			if got.Page != tt.wantCurrent || len(got.Links) != len(tt.want) || (got.Links == nil) != (tt.want == nil) {
				t.Fatalf("got page %d and links %+v, want page %d and links %v", got.Page, got.Links, tt.wantCurrent, tt.want)
			}
			if len(got.Items) == 0 && (got.Items == nil || got.Next != "" || got.Prev != "") {
				t.Fatalf("unexpected empty result: %+v", got)
			}
			for i, page := range tt.want {
				link := got.Links[i]
				current := page > 0 && page == tt.wantCurrent
				if link.Page != page || link.Gap != (page == 0) || link.Current != current || (link.Token == "") != (link.Gap || current) {
					t.Fatalf("link %d = %+v, want page %d, current %t", i, link, page, current)
				}
				if link.Token != "" {
					req := parseTestToken(t, link.Token)
					if req.Page != page || req.Last != (tt.total == exact && page == 10) {
						t.Fatalf("link for page %d decoded to %+v", page, req)
					}
				}
			}
		})
	}
}

func TestLastFetchLimit(t *testing.T) {
	for _, tt := range []struct {
		name  string
		total Total
		last  bool
		want  int
	}{
		{"remainder", Total{Rows: 23}, true, 3},
		{"full last page", Total{Rows: 25}, true, 5},
		{"zero", Total{}, true, 0},
		{"unaccounted", Unknown, true, 6},
		{"capped", Total{Rows: 23, Capped: true}, true, 6},
		{"forward", Total{Rows: 23}, false, 6},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := (testRequest{Limit: 5, Last: tt.last}).FetchLimit(tt.total); got != tt.want {
				t.Fatalf("FetchLimit = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestTokenRoundTrip(t *testing.T) {
	type compositeKey struct {
		Name string `json:"name"`
		ID   int    `json:"id"`
	}
	type request = Request[testSort, compositeKey]
	key := compositeKey{Name: "a/b?", ID: 4}
	for _, tt := range []struct {
		name, json string
		req        request
	}{
		{"first", `{"v":1,"s":"id","n":5,"p":1}`, request{Limit: 5, Sort: idSort, Page: 1}},
		{"after", `{"v":1,"s":"id","d":true,"n":5,"k":{"name":"a/b?","id":4},"p":2}`, request{Limit: 5, Sort: idSort, Desc: true, After: &key, Page: 2}},
		{"before", `{"v":1,"n":5,"k":{"name":"a/b?","id":4},"b":true,"sk":5,"p":2}`, request{Limit: 5, Before: &key, Skip: 5, Page: 2}},
		{"last", `{"v":1,"n":5,"l":true}`, request{Limit: 5, Last: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			token, err := tt.req.Token()
			if err != nil {
				t.Fatal(err)
			}
			if token != base64.RawURLEncoding.EncodeToString([]byte(tt.json)) {
				t.Fatalf("token = %q, want encoding of %s", token, tt.json)
			}
			got, err := ParseToken[testSort, compositeKey](token)
			if err != nil || !reflect.DeepEqual(got, tt.req) {
				t.Fatalf("round trip got %+v, %v, want %+v", got, err, tt.req)
			}
		})
	}
	t.Run("null key", func(t *testing.T) {
		var key []int
		req := Request[testSort, []int]{Limit: 5, Before: &key}
		token, err := req.Token()
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseToken[testSort, []int](token)
		if err != nil || !reflect.DeepEqual(got, req) {
			t.Fatalf("round trip got %+v, %v, want %+v", got, err, req)
		}
	})
}

func TestParseTokenInvalid(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		raw         bool
	}{
		{"garbage base64", "!garbage!", true},
		{"garbage JSON", "garbage", false},
		{"unknown field", `{"v":1,"n":5,"extra":true}`, false},
		{"wrong version", `{"v":2,"n":5}`, false},
		{"missing version", `{"n":5}`, false},
		{"second value", `{"v":1,"n":5} null`, false},
		{"trailing garbage", `{"v":1,"n":5} garbage`, false},
		{"bad key", `{"v":1,"n":5,"k":"five"}`, false},
		{"before without key", `{"v":1,"n":5,"b":true}`, false},
		{"last with anchor", `{"v":1,"n":5,"l":true,"k":1}`, false},
		{"last with skip", `{"v":1,"n":5,"l":true,"sk":1}`, false},
		{"relative skip too large", `{"v":1,"n":5,"k":1,"sk":26}`, false},
		{"absolute skip too large", `{"v":1,"n":5,"sk":100001}`, false},
		{"negative skip", `{"v":1,"n":5,"sk":-1}`, false},
		{"missing limit", `{"v":1}`, false},
		{"limit too large", `{"v":1,"n":101}`, false},
		{"negative page", `{"v":1,"n":5,"p":-1}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			token := tt.input
			if !tt.raw {
				token = base64.RawURLEncoding.EncodeToString([]byte(token))
			}
			if _, err := ParseToken[testSort, int](token); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want error wrapping ErrInvalid", err)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	key := 1
	for _, tt := range []struct {
		name    string
		req     testRequest
		invalid bool
	}{
		{"both anchors", testRequest{Limit: 5, After: &key, Before: &key}, true},
		{"last before", testRequest{Limit: 5, Before: &key, Last: true}, true},
		{"relative boundary", testRequest{Limit: 1, After: &key, Skip: MaxSkipPages}, false},
		{"page overflow", testRequest{Limit: 5, Page: math.MaxInt}, true},
		{"page boundary", testRequest{Limit: 5, Page: MaxPage}, false},
		{"absolute boundary", testRequest{Limit: MaxLimit, Skip: MaxOffset, Sort: "any"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if (err != nil) != tt.invalid || (tt.invalid && !errors.Is(err, ErrInvalid)) {
				t.Fatalf("Validate = %v, invalid = %t", err, tt.invalid)
			}
		})
	}
}

func TestBuildEncodingError(t *testing.T) {
	req := Request[testSort, func()]{Limit: 1}
	_, err := Build([]int{1, 2}, req, Unknown, func(int) func() { return func() {} })
	if err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("Build = %v, want anchor encoding error", err)
	}
}

func TestBuildTokensAlwaysParse(t *testing.T) {
	for _, tt := range []struct {
		name  string
		req   testRequest
		total Total
	}{
		{"next beyond MaxPage", testRequest{Limit: 2, Sort: idSort, Page: MaxPage}, Unknown},
		{"huge exact total", testRequest{Limit: 2, Sort: idSort, Page: 1}, Total{Rows: math.MaxInt64}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, err := Build([]int{1, 2, 3}, tt.req, tt.total, func(row int) int { return row })
			if err != nil {
				t.Fatal(err)
			}
			if tt.req.Page == MaxPage && res.Next != "" {
				t.Fatalf("Next = %q at MaxPage, want empty", res.Next)
			}
			tokens := []string{res.Next, res.Prev}
			for _, l := range res.Links {
				tokens = append(tokens, l.Token)
			}
			for _, tok := range tokens {
				if tok == "" {
					continue
				}
				if _, err := ParseToken[testSort, int](tok); err != nil {
					t.Fatalf("Build emitted token ParseToken rejects: %v", err)
				}
			}
		})
	}
}
