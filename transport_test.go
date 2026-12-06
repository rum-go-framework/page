package page

import (
	"errors"
	"math"
	"net/url"
	"reflect"
	"strconv"
	"testing"
)

const transportPriceSort testSort = "price"

func TestTransportSharedRules(t *testing.T) {
	sorts := Sorts[testSort]{idSort, transportPriceSort}
	fresh := testRequest{Limit: DefaultLimit, Sort: idSort, Page: 1}
	selected := testRequest{Limit: DefaultLimit, Sort: transportPriceSort, Desc: true, Page: 1}
	next := testRequest{Limit: 5, Sort: transportPriceSort, Desc: true, After: transportPtr(12), Page: 3}
	token := transportTestToken(t, next)
	changed := next
	changed.Limit, changed.Page = 7, 0
	clamped := next
	clamped.Limit, clamped.Page = MaxLimit, 0
	maxToken := clamped
	maxToken.Page = next.Page
	skipped := next
	skipped.Skip = MaxSkipPages * next.Limit
	unlisted := next
	unlisted.Sort = "name"
	emptySort := next
	emptySort.Sort = ""

	type inputs struct {
		token string
		limit *int
		sort  testSort
		desc  *bool
	}
	adapters := []struct {
		name string
		call func(inputs, Sorts[testSort]) (testRequest, error)
	}{
		{"query", func(in inputs, allowed Sorts[testSort]) (testRequest, error) {
			v := url.Values{}
			if in.token != "" {
				v.Set("cursor", in.token)
			}
			if in.limit != nil {
				v.Set("limit", strconv.Itoa(*in.limit))
			}
			if in.sort != "" {
				v.Set("sort", string(in.sort))
			}
			if in.desc != nil {
				order := "asc"
				if *in.desc {
					order = "desc"
				}
				v.Set("order", order)
			}
			return FromQuery[testSort, int](v, allowed)
		}},
		{"relay", func(in inputs, allowed Sorts[testSort]) (testRequest, error) {
			a := RelayArgs[testSort]{First: in.limit, Desc: in.desc}
			if in.token != "" {
				a.After = &in.token
			}
			if in.sort != "" {
				a.Sort = &in.sort
			}
			return FromRelay[testSort, int](a, allowed)
		}},
		{"grpc", func(in inputs, allowed Sorts[testSort]) (testRequest, error) {
			var size int32
			if in.limit != nil {
				size = int32(*in.limit)
			}
			order := string(in.sort)
			if in.desc != nil {
				if *in.desc {
					order += " desc"
				} else {
					order += " asc"
				}
			}
			return FromToken[testSort, int](in.token, size, order, allowed)
		}},
	}
	tests := []struct {
		name    string
		input   inputs
		want    testRequest
		invalid bool
		noSorts bool
	}{
		{name: "defaults", want: fresh},
		{name: "zero limit", input: inputs{limit: transportPtr(0)}, want: fresh},
		{name: "explicit sort and order", input: inputs{sort: transportPriceSort, desc: transportPtr(true)}, want: selected},
		{name: "clamp fresh limit", input: inputs{limit: transportPtr(MaxLimit + 1)}, want: testRequest{Limit: MaxLimit, Sort: idSort, Page: 1}},
		{name: "negative limit", input: inputs{limit: transportPtr(-1)}, invalid: true},
		{name: "unknown sort", input: inputs{sort: "name"}, invalid: true},
		{name: "no allowed sorts", invalid: true, noSorts: true},
		{name: "malformed token", input: inputs{token: "!"}, invalid: true},
		{name: "inherit token", input: inputs{token: token}, want: next},
		{name: "matching token inputs", input: inputs{token: token, limit: transportPtr(5), sort: transportPriceSort, desc: transportPtr(true)}, want: next},
		{name: "change token limit", input: inputs{token: token, limit: transportPtr(7)}, want: changed},
		{name: "clamp changed token limit", input: inputs{token: token, limit: transportPtr(MaxLimit + 1)}, want: clamped},
		{name: "retain page with same effective limit", input: inputs{token: transportTestToken(t, maxToken), limit: transportPtr(MaxLimit + 1)}, want: maxToken},
		{name: "negative token limit", input: inputs{token: token, limit: transportPtr(-1)}, invalid: true},
		{name: "sort mismatch", input: inputs{token: token, sort: idSort, desc: transportPtr(true)}, invalid: true},
		{name: "order mismatch", input: inputs{token: token, sort: transportPriceSort, desc: transportPtr(false)}, invalid: true},
		{name: "unlisted token sort", input: inputs{token: transportTestToken(t, unlisted)}, invalid: true},
		{name: "empty token sort", input: inputs{token: transportTestToken(t, emptySort)}, invalid: true},
		{name: "token with no allowed sorts", input: inputs{token: token}, invalid: true, noSorts: true},
		{name: "revalidate skip after changing token limit", input: inputs{token: transportTestToken(t, skipped), limit: transportPtr(1)}, invalid: true},
	}
	for _, adapter := range adapters {
		t.Run(adapter.name, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					allowed := sorts
					if tt.noSorts {
						allowed = nil
					}
					got, err := adapter.call(tt.input, allowed)
					checkTransportRequest(t, got, err, tt.want, tt.invalid)
				})
			}
		})
	}
}

func TestTransportQuery(t *testing.T) {
	sorts := Sorts[testSort]{idSort, transportPriceSort}
	next := testRequest{Limit: 5, Sort: idSort, Desc: true, After: transportPtr(12), Page: 3}
	token := transportTestToken(t, next)
	tests := []struct {
		name, query string
		want        testRequest
		invalid     bool
	}{
		{name: "ascending", query: "order=AsC", want: testRequest{Limit: DefaultLimit, Sort: idSort, Page: 1}},
		{name: "descending jump", query: "page=4&limit=5&sort=price&order=DeSc", want: testRequest{Limit: 5, Sort: transportPriceSort, Desc: true, Skip: 15, Page: 4}},
		{name: "maximum offset", query: "limit=1&page=" + strconv.Itoa(MaxOffset+1), want: testRequest{Limit: 1, Sort: idSort, Skip: MaxOffset, Page: MaxOffset + 1}},
		{name: "offset exceeds maximum", query: "limit=1&page=" + strconv.Itoa(MaxOffset+2), invalid: true},
		{name: "offset would overflow", query: "limit=2&page=" + strconv.Itoa(math.MaxInt), invalid: true},
		{name: "first page", query: "page=1", want: testRequest{Limit: DefaultLimit, Sort: idSort, Page: 1}},
		{name: "zero page", query: "page=0", invalid: true},
		{name: "negative page", query: "page=-1", invalid: true},
		{name: "noninteger page", query: "page=1.5", invalid: true},
		{name: "noninteger limit", query: "limit=1.5", invalid: true},
		{name: "empty limit", query: "limit=", want: testRequest{Limit: DefaultLimit, Sort: idSort, Page: 1}},
		{name: "empty page", query: "page=", invalid: true},
		{name: "unsupported order", query: "order=down", invalid: true},
		{name: "last numeric", query: "last=1", want: testRequest{Limit: DefaultLimit, Sort: idSort, Last: true}},
		{name: "last boolean", query: "last=true", want: testRequest{Limit: DefaultLimit, Sort: idSort, Last: true}},
		{name: "false last", query: "last=false", want: testRequest{Limit: DefaultLimit, Sort: idSort, Page: 1}},
		{name: "invalid last", query: "last=maybe", invalid: true},
		{name: "last excludes offset", query: "last=1&page=2", invalid: true},
		{name: "cursor with page", query: "cursor=" + token + "&page=1", invalid: true},
		{name: "cursor with last", query: "cursor=" + token + "&last=1", invalid: true},
		{name: "cursor with false last", query: "cursor=" + token + "&last=0", invalid: true},
		{name: "cursor with order alone", query: "cursor=" + token + "&order=DESC", want: next},
		{name: "cursor with order mismatch alone", query: "cursor=" + token + "&order=asc", invalid: true},
		{name: "cursor with zero limit", query: "cursor=" + token + "&limit=0", want: next},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			got, err := FromQuery[testSort, int](query, sorts)
			checkTransportRequest(t, got, err, tt.want, tt.invalid)
		})
	}
}

func TestTransportRelay(t *testing.T) {
	sorts := Sorts[testSort]{idSort}
	first := testRequest{Limit: 5, Sort: idSort, Page: 1}
	prev := testRequest{Limit: 5, Sort: idSort, Before: transportPtr(11), Page: 2}
	next := testRequest{Limit: 5, Sort: idSort, After: transportPtr(5), Page: 2}
	last := testRequest{Limit: 5, Sort: idSort, Last: true}
	second := buildTestPage(t, []int{1, 2, 3, 4, 5, 6}, next, Total{Rows: 6})
	firstToken := second.Prev
	if firstToken == "" {
		t.Fatal("second page has no previous token")
	}
	prevToken := transportTestToken(t, prev)
	nextToken := transportTestToken(t, next)
	lastToken := transportTestToken(t, last)
	tests := []struct {
		name    string
		args    RelayArgs[testSort]
		want    testRequest
		invalid bool
	}{
		{name: "first", args: RelayArgs[testSort]{First: transportPtr(5)}, want: first},
		{name: "last without before", args: RelayArgs[testSort]{Last: transportPtr(5)}, want: last},
		{name: "last with before", args: RelayArgs[testSort]{Last: transportPtr(5), Before: &prevToken}, want: prev},
		{name: "last changes before limit", args: RelayArgs[testSort]{Last: transportPtr(3), Before: &prevToken}, want: testRequest{Limit: 3, Sort: idSort, Before: prev.Before}},
		{name: "before without last", args: RelayArgs[testSort]{Before: &prevToken}, want: prev},
		{name: "after with zero first", args: RelayArgs[testSort]{First: transportPtr(0), After: &nextToken}, want: next},
		{name: "first and last", args: RelayArgs[testSort]{First: transportPtr(0), Last: transportPtr(0)}, invalid: true},
		{name: "after and before", args: RelayArgs[testSort]{After: &nextToken, Before: &prevToken}, invalid: true},
		{name: "before token in after", args: RelayArgs[testSort]{After: &prevToken}, invalid: true},
		{name: "after token in before", args: RelayArgs[testSort]{Before: &nextToken}, invalid: true},
		{name: "anchorless token in after", args: RelayArgs[testSort]{After: &firstToken}, want: first},
		{name: "anchorless token in before", args: RelayArgs[testSort]{Before: &firstToken}, want: first},
		{name: "last token in after", args: RelayArgs[testSort]{After: &lastToken}, want: last},
		{name: "last excludes after anchor", args: RelayArgs[testSort]{Last: transportPtr(5), After: &nextToken}, invalid: true},
		{name: "empty cursor", args: RelayArgs[testSort]{After: transportPtr("")}, invalid: true},
		{name: "last rejects negative limit", args: RelayArgs[testSort]{Last: transportPtr(-1)}, invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromRelay[testSort, int](tt.args, sorts)
			checkTransportRequest(t, got, err, tt.want, tt.invalid)
		})
	}
}

func TestTransportToken(t *testing.T) {
	sorts := Sorts[testSort]{idSort, transportPriceSort}
	asc := testRequest{Limit: DefaultLimit, Sort: transportPriceSort, Page: 1}
	desc := asc
	desc.Desc = true
	next := testRequest{Limit: 5, Sort: transportPriceSort, Desc: true, After: transportPtr(12), Page: 3}
	token := transportTestToken(t, next)
	tests := []struct {
		name, token, order string
		size               int32
		want               testRequest
		invalid            bool
	}{
		{name: "bare field", order: " price ", want: asc},
		{name: "explicit asc", order: "price asc", want: asc},
		{name: "explicit desc", order: " \tprice\t desc\n", want: desc},
		{name: "blank order", token: token, order: " \t ", want: next},
		{name: "bare field specifies ascending", token: token, order: "price", invalid: true},
		{name: "invalid direction", order: "price down", invalid: true},
		{name: "multiple fields with comma", order: "price,id", invalid: true},
		{name: "multiple fields with space", order: "price id", invalid: true},
		{name: "extra word", order: "price desc asc", invalid: true},
		{name: "largest page size", size: math.MaxInt32, want: testRequest{Limit: MaxLimit, Sort: idSort, Page: 1}},
		{name: "smallest page size", size: math.MinInt32, invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromToken[testSort, int](tt.token, tt.size, tt.order, sorts)
			checkTransportRequest(t, got, err, tt.want, tt.invalid)
		})
	}
}

func TestTransportNextRoundTrip(t *testing.T) {
	sorts := Sorts[testSort]{idSort}
	rows := []int{1, 2, 3, 4, 5, 6, 7}
	total := Total{Rows: int64(len(rows))}
	first := buildTestPage(t, rows, testRequest{Limit: 3, Sort: idSort, Desc: true, Page: 1}, total)
	if first.Next == "" {
		t.Fatal("first page has no next token")
	}
	tests := []struct {
		name  string
		parse func(string) (testRequest, error)
	}{
		{"query", func(token string) (testRequest, error) {
			return FromQuery[testSort, int](url.Values{"cursor": {token}}, sorts)
		}},
		{"relay", func(token string) (testRequest, error) {
			return FromRelay[testSort, int](RelayArgs[testSort]{After: &token}, sorts)
		}},
		{"grpc", func(token string) (testRequest, error) {
			return FromToken[testSort, int](token, 0, "", sorts)
		}},
	}
	want := testRequest{Limit: 3, Sort: idSort, Desc: true, After: transportPtr(5), Page: 2}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := tt.parse(first.Next)
			checkTransportRequest(t, req, err, want, false)
			next := buildTestPage(t, rows, req, total)
			if next.Page != 2 || !reflect.DeepEqual(next.Items, []int{4, 3, 2}) {
				t.Fatalf("next page = %d, rows = %v; want page 2 with rows [4 3 2]", next.Page, next.Items)
			}
		})
	}
}

func checkTransportRequest(t *testing.T, got testRequest, err error, want testRequest, invalid bool) {
	t.Helper()
	if invalid {
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("error = %v; want ErrInvalid", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v; want %+v", got, want)
	}
}

func transportTestToken(t *testing.T, req testRequest) string {
	t.Helper()
	token, err := req.Token()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func transportPtr[T any](v T) *T {
	return &v
}

func TestTransportZeroLimitKeepsTokenSize(t *testing.T) {
	token := transportTestToken(t, testRequest{Limit: 5, Sort: idSort, After: transportPtr(5), Page: 2})
	for name, v := range map[string]url.Values{
		"zero":  {"cursor": {token}, "limit": {"0"}},
		"empty": {"cursor": {token}, "limit": {""}},
	} {
		got, err := FromQuery[testSort, int](v, Sorts[testSort]{idSort})
		if err != nil || got.Limit != 5 || got.Page != 2 {
			t.Errorf("%s: got %+v, %v; want token size 5 and page 2", name, got, err)
		}
	}
}
