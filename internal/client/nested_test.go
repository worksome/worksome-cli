package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const nestedQuery = `query Timesheets($first: Int! = 10, $page: Int) {
	timesheets(first: $first, page: $page) { paginatorInfo { hasMorePages total } data { id registrations { paginatorInfo { total } data { date } } } }
}`

var registrationsPage = regexp.MustCompile(`registrations\(first: (\d+)(?:, page: (\d+))?\)`)

// registrationsServer serves timesheets whose registration counts are given
// per row, honouring the nested first/page arguments the way the API does.
// rowID lets a test change which row sits at a position between requests.
func registrationsServer(t *testing.T, counts []int, rowID func(call, row int) string) (*httptest.Server, *[]string) {
	t.Helper()
	var queries []string
	srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
		var body graphqlRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		queries = append(queries, body.Query)
		call := len(queries)

		first, page := 10, 1
		if m := registrationsPage.FindStringSubmatch(body.Query); m != nil {
			first, _ = strconv.Atoi(m[1])
			if m[2] != "" {
				page, _ = strconv.Atoi(m[2])
			}
		}

		rows := make([]any, len(counts))
		for i, n := range counts {
			var items []any
			for j := (page - 1) * first; j < n && j < page*first; j++ {
				items = append(items, map[string]any{"date": fmt.Sprintf("d%d", j)})
			}
			if items == nil {
				items = []any{}
			}
			info := map[string]any{"total": n}
			if strings.Contains(body.Query, "hasMorePages") {
				info["hasMorePages"] = page*first < n
			}
			rows[i] = map[string]any{
				"id":            rowID(call, i),
				"registrations": map[string]any{"paginatorInfo": info, "data": items},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"timesheets": map[string]any{
			"paginatorInfo": map[string]any{"hasMorePages": false, "total": len(counts)},
			"data":          rows,
		}}})
	})
	return srv, &queries
}

func stableIDs(_, row int) string { return strconv.Itoa(row) }

func registrationDates(t *testing.T, result map[string]any) [][]string {
	t.Helper()
	var out [][]string
	rows := result["timesheets"].(map[string]any)["data"].([]any)
	for _, row := range rows {
		var dates []string
		for _, item := range row.(map[string]any)["registrations"].(map[string]any)["data"].([]any) {
			dates = append(dates, item.(map[string]any)["date"].(string))
		}
		out = append(out, dates)
	}
	return out
}

func runNested(t *testing.T, counts []int, rowID func(call, row int) string, opts ...Option) (map[string]any, []string, string) {
	t.Helper()
	srv, queries := registrationsServer(t, counts, rowID)
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", append(opts, WithWarnWriter(&warn))...)
	var result map[string]any
	if err := c.Execute(context.Background(), nestedQuery, nil, &result); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	return result, *queries, warn.String()
}

// A row with more registrations than one page gets all of them; the server's
// default of ten no longer cuts the list silently.
func TestExecute_CompletesNestedLists(t *testing.T) {
	result, queries, warn := runNested(t, []int{250, 5, 0}, stableIDs)

	dates := registrationDates(t, result)
	if len(dates[0]) != 250 || len(dates[1]) != 5 || len(dates[2]) != 0 {
		t.Fatalf("registrations per row = %d, %d, %d, want 250, 5, 0", len(dates[0]), len(dates[1]), len(dates[2]))
	}
	for i, d := range dates[0] {
		if d != fmt.Sprintf("d%d", i) {
			t.Fatalf("registration %d = %s, want d%d: pages appended out of order", i, d, i)
		}
	}
	if len(queries) != 3 {
		t.Errorf("sent %d requests, want 3 (pages 1 to 3 of the longest list)", len(queries))
	}
	if !strings.Contains(queries[0], "registrations(first: 100) { paginatorInfo { total hasMorePages } data { date } }") {
		t.Errorf("first request = %s, want the nested list asked for 100 items and hasMorePages", queries[0])
	}
	if !strings.Contains(queries[2], "registrations(first: 100, page: 3)") {
		t.Errorf("third request = %s, want page 3 of the nested list", queries[2])
	}
	if warn != "" {
		t.Errorf("unexpected warning: %s", warn)
	}

	info := result["timesheets"].(map[string]any)["data"].([]any)[0].(map[string]any)["registrations"].(map[string]any)["paginatorInfo"].(map[string]any)
	if _, ok := info["hasMorePages"]; ok {
		t.Errorf("paginatorInfo = %v: hasMorePages was added by the CLI and must not be printed", info)
	}
	if info["total"] != float64(250) {
		t.Errorf("paginatorInfo.total = %v, want 250", info["total"])
	}
}

func TestExecute_ShortNestedListsNeedOneRequest(t *testing.T) {
	_, queries, warn := runNested(t, []int{3, 100}, stableIDs)
	if len(queries) != 1 || warn != "" {
		t.Errorf("sent %d requests with warning %q, want 1 and none", len(queries), warn)
	}
}

// Rows are matched by position across requests; when a row moves, its list is
// left as it was and the cut is reported rather than filled with another
// row's items.
func TestExecute_NestedListOfAMovedRowIsReported(t *testing.T) {
	moved := func(call, row int) string {
		if call > 1 {
			return strconv.Itoa(row + 1)
		}
		return strconv.Itoa(row)
	}
	result, _, warn := runNested(t, []int{150}, moved)
	if got := len(registrationDates(t, result)[0]); got != 100 {
		t.Errorf("registrations = %d, want the first page of 100 kept", got)
	}
	if want := "warning: timesheets.data[0].registrations: only 100 of 150 items were fetched, because the data changed between requests"; !strings.Contains(warn, want) {
		t.Errorf("warning = %q, want %q", warn, want)
	}
}

func TestExecute_NestedListsStopAtThePageCap(t *testing.T) {
	result, queries, warn := runNested(t, []int{nestedPageSize*maxNestedPage + 1}, stableIDs)
	if len(queries) != maxNestedPage {
		t.Errorf("sent %d requests, want %d", len(queries), maxNestedPage)
	}
	if got := len(registrationDates(t, result)[0]); got != nestedPageSize*maxNestedPage {
		t.Errorf("registrations = %d, want %d", got, nestedPageSize*maxNestedPage)
	}
	if !strings.Contains(warn, fmt.Sprintf("because the CLI stops after %d pages", maxNestedPage)) {
		t.Errorf("warning = %q, want the page cap named", warn)
	}
}

// A list inside another nested list's items cannot be completed: its parent
// row moves between the outer list's pages. It is reported instead.
func TestExecute_InnerNestedListIsReported(t *testing.T) {
	const query = `query Hires { hires { paginatorInfo { total } data { id timesheets { paginatorInfo { total } data { id registrations { paginatorInfo { total } data { date } } } } } } }`
	srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"hires":{"paginatorInfo":{"total":1},"data":[{"id":"h","timesheets":{"paginatorInfo":{"total":1,"hasMorePages":false},"data":[{"id":"t","registrations":{"paginatorInfo":{"total":120,"hasMorePages":true},"data":[{"date":"d0"}]}}]}}]}}}`))
	})
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", WithWarnWriter(&warn))
	if err := c.Execute(context.Background(), query, nil, nil); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if want := "warning: hires.data[0].timesheets.data[0].registrations: only 1 of 120 items were fetched, because it is inside another paginated list"; !strings.Contains(warn.String(), want) {
		t.Errorf("warning = %q, want %q", warn.String(), want)
	}
}

// Mutations are never re-sent, so their nested lists are left alone.
func TestPlanNestedPages_SkipsMutationsAndFlatQueries(t *testing.T) {
	for _, q := range []string{
		`mutation M { m { id items { paginatorInfo { total } data { id } } } }`,
		listQuery,
		"not graphql",
	} {
		if plan := planNestedPages(q, nil, ""); plan != nil {
			t.Errorf("planNestedPages(%q) = %q, want nil", q, plan.query)
		}
	}
}

func TestWithArg(t *testing.T) {
	tests := map[string]string{
		"registrations":                          "registrations(first: 100)",
		"registrations(first: 5)":                "registrations(first: 5)",
		"r: registrations(orderBy: DATE)":        "r: registrations(orderBy: DATE, first: 100)",
		"registrations(orderBy: DATE, first: 5)": "registrations(orderBy: DATE, first: 5)",
		"registrations(orderBy: DATE first: 5)":  "registrations(orderBy: DATE first: 5)",
		`registrations(search: "a, first: 1")`:   `registrations(search: "a, first: 1", first: 100)`,
	}
	for head, want := range tests {
		if got := withArg(head, "first", "100"); got != want {
			t.Errorf("withArg(%q) = %q, want %q", head, got, want)
		}
	}
}

// Rows in a list are matched by id; without one a cut list is reported
// instead of being filled with another row's items.
func TestExecute_NestedListOfARowWithoutIDIsReported(t *testing.T) {
	const query = `query Timesheets { timesheets { paginatorInfo { total } data { startDate registrations { paginatorInfo { total } data { date } } } } }`
	requests := 0
	srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"timesheets":{"paginatorInfo":{"total":1},"data":[{"startDate":"s","registrations":{"paginatorInfo":{"total":150,"hasMorePages":true},"data":[{"date":"d0"}]}}]}}}`))
	})
	defer srv.Close()
	var warn bytes.Buffer
	if err := New(srv.URL, "token", WithWarnWriter(&warn)).Execute(context.Background(), query, nil, nil); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if requests != 1 {
		t.Errorf("sent %d requests, want 1", requests)
	}
	if want := "timesheets.data[0].registrations: only 1 of 150 items were fetched, because its row has no id"; !strings.Contains(warn.String(), want) {
		t.Errorf("warning = %q, want %q", warn.String(), want)
	}
}

var nestedSchema = Schema{
	"Timesheet":             {Fields: map[string]FieldInfo{"id": {}, "registrations": {Type: "TimesheetRegistration", Paginated: true}}, Get: "timesheet"},
	"TimesheetRegistration": {Fields: map[string]FieldInfo{"date": {}}},
}

var rowPage = regexp.MustCompile(`(row\d+): timesheet\(id: "(\d+)"\) \{ registrations\(first: (\d+), page: (\d+)\)`)

// rowServer serves timesheets list pages, and the row-by-row follow-ups,
// from per-row registration counts; row i has id i. Each list page holds
// pageRows rows, chosen by the page variable. fail makes a request fail.
func rowServer(t *testing.T, counts []int, pageRows int, fail func(query string) bool) (*httptest.Server, *[]string) {
	t.Helper()
	var queries []string
	registrations := func(row, first, page int, more bool) map[string]any {
		var items []any
		for j := (page - 1) * first; j < counts[row] && j < page*first; j++ {
			items = append(items, map[string]any{"date": fmt.Sprintf("d%d", j)})
		}
		if items == nil {
			items = []any{}
		}
		info := map[string]any{"total": counts[row]}
		if more {
			info["hasMorePages"] = page*first < counts[row]
		}
		return map[string]any{"paginatorInfo": info, "data": items}
	}
	srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
		var body graphqlRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		queries = append(queries, body.Query)
		w.Header().Set("Content-Type", "application/json")
		if fail != nil && fail(body.Query) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		more := strings.Contains(body.Query, "hasMorePages")
		data := map[string]any{}
		if matches := rowPage.FindAllStringSubmatch(body.Query, -1); matches != nil {
			for _, m := range matches {
				row, _ := strconv.Atoi(m[2])
				first, _ := strconv.Atoi(m[3])
				page, _ := strconv.Atoi(m[4])
				data[m[1]] = map[string]any{"registrations": registrations(row, first, page, more)}
			}
		} else {
			outer := 1
			if p, ok := body.Variables["page"].(float64); ok {
				outer = int(p)
			}
			var rows []any
			for i := (outer - 1) * pageRows; i < len(counts) && i < outer*pageRows; i++ {
				rows = append(rows, map[string]any{"id": strconv.Itoa(i), "registrations": registrations(i, nestedPageSize, 1, more)})
			}
			data["timesheets"] = map[string]any{"paginatorInfo": map[string]any{"hasMorePages": outer*pageRows < len(counts), "total": len(counts)}, "data": rows}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	return srv, &queries
}

// One long row among many short ones: follow-ups ask for that row alone,
// through its get query, instead of re-sending the whole page.
func TestExecuteFor_PagesOnlyTheIncompleteRow(t *testing.T) {
	counts := make([]int, 100)
	for i := range counts {
		counts[i] = 3
	}
	counts[42] = 1000
	srv, queries := rowServer(t, counts, len(counts), nil)
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", WithWarnWriter(&warn))
	var result map[string]any
	if err := c.ExecuteFor(context.Background(), nestedQuery, nestedSchema, "Timesheet", nil, &result); err != nil {
		t.Fatalf("ExecuteFor() error = %v", err)
	}
	dates := registrationDates(t, result)
	if len(dates[42]) != 1000 || len(dates[0]) != 3 || dates[42][999] != "d999" {
		t.Fatalf("registrations = %d (row 42), %d (row 0), want 1000 and 3", len(dates[42]), len(dates[0]))
	}
	if len(*queries) != 10 {
		t.Errorf("sent %d requests, want 10 (the page and 9 follow-ups)", len(*queries))
	}
	for _, q := range (*queries)[1:] {
		if strings.Contains(q, "timesheets(") || !strings.Contains(q, `row0: timesheet(id: "42") { registrations(first: 100, page: `) || strings.Contains(q, "row1:") {
			t.Fatalf("follow-up = %s, want row 42 alone", q)
		}
	}
	if warn.Len() != 0 {
		t.Errorf("unexpected warning: %s", warn.String())
	}
}

// --all fetches each page through the same client, so the follow-up budget
// covers the whole command, not each page.
func TestExecuteFor_FollowUpBudgetSpansPages(t *testing.T) {
	counts := []int{350, 350, 350, 350}
	srv, queries := rowServer(t, counts, 1, nil)
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", WithWarnWriter(&warn))
	c.nestedLimit = 5
	for page := 1; page <= len(counts); page++ {
		if err := c.ExecuteFor(context.Background(), nestedQuery, nestedSchema, "Timesheet", map[string]any{"page": page}, nil); err != nil {
			t.Fatalf("ExecuteFor(page %d) error = %v", page, err)
		}
	}
	// Each row needs 3 follow-ups: page 1 completes, page 2 is cut when the
	// budget runs out, pages 3 and 4 get none.
	if want := len(counts) + 5; len(*queries) != want {
		t.Errorf("sent %d requests, want %d", len(*queries), want)
	}
	for _, want := range []string{
		"warning: timesheets.data[0].registrations: only 300 of 350 items were fetched, because the CLI stops after 5 follow-up requests in one command",
		"warning: timesheets.data[0].registrations: only 100 of 350 items were fetched, because the CLI stops after 5 follow-up requests in one command",
	} {
		if !strings.Contains(warn.String(), want) {
			t.Errorf("warning = %q, want %q", warn.String(), want)
		}
	}
}

// A --watch refresh resets the budget, so a long session is not cut after
// its first 200 follow-ups.
func TestResetFollowUps_RestoresTheBudget(t *testing.T) {
	srv, queries := rowServer(t, []int{350}, 1, nil)
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", WithWarnWriter(&warn))
	c.nestedLimit = 3
	for range 2 {
		c.ResetFollowUps()
		var result map[string]any
		if err := c.ExecuteFor(context.Background(), nestedQuery, nestedSchema, "Timesheet", nil, &result); err != nil {
			t.Fatalf("ExecuteFor() error = %v", err)
		}
		if got := len(registrationDates(t, result)[0]); got != 350 {
			t.Errorf("registrations = %d, want 350 on every refresh", got)
		}
	}
	if len(*queries) != 8 || warn.Len() != 0 {
		t.Errorf("sent %d requests with warning %q, want 8 and none", len(*queries), warn.String())
	}
}

// A failed follow-up keeps what was fetched and warns instead of failing the
// command.
func TestExecuteFor_FailedFollowUpKeepsFetchedPages(t *testing.T) {
	srv, _ := rowServer(t, []int{250, 2}, 2, func(q string) bool { return strings.Contains(q, "page: 3") })
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", WithWarnWriter(&warn))
	var result map[string]any
	if err := c.ExecuteFor(context.Background(), nestedQuery, nestedSchema, "Timesheet", nil, &result); err != nil {
		t.Fatalf("ExecuteFor() error = %v, want the fetched data with a warning", err)
	}
	if got := len(registrationDates(t, result)[0]); got != 200 {
		t.Errorf("registrations = %d, want the 200 fetched before the failure", got)
	}
	if want := "warning: timesheets.data[0].registrations: only 200 of 250 items were fetched, because a follow-up request failed"; !strings.Contains(warn.String(), want) {
		t.Errorf("warning = %q, want %q", warn.String(), want)
	}
}

// A cancelled command fails instead of printing partial data with a warning.
func TestExecuteFor_CancelledFollowUpFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, _ := rowServer(t, []int{250, 2}, 2, func(q string) bool {
		if strings.Contains(q, "page: 2") {
			cancel()
			return true
		}
		return false
	})
	defer srv.Close()
	var warn bytes.Buffer
	c := New(srv.URL, "token", WithWarnWriter(&warn))
	var result map[string]any
	err := c.ExecuteFor(ctx, nestedQuery, nestedSchema, "Timesheet", nil, &result)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ExecuteFor() error = %v, want context.Canceled", err)
	}
	if result != nil || warn.Len() != 0 {
		t.Errorf("result = %v, warning = %q, want neither", result, warn.String())
	}
}

var timesheetsPage = regexp.MustCompile(`timesheets\(first: (\d+)(?:, page: (\d+))?\)`)

func pageArgs(re *regexp.Regexp, query string) (first, page int) {
	first, page = 10, 1
	if m := re.FindStringSubmatch(query); m != nil {
		first, _ = strconv.Atoi(m[1])
		if m[2] != "" {
			page, _ = strconv.Atoi(m[2])
		}
	}
	return first, page
}

// The whole-query fallback pages only the list it completes: a timesheet
// first seen on page 2 gets its registrations from page 1, not page 2.
func TestExecute_WholeQueryFallbackKeepsInnerListsOnTheirFirstPage(t *testing.T) {
	const query = `query Hires { hires { paginatorInfo { total } data { id timesheets { paginatorInfo { total } data { id registrations { paginatorInfo { total } data { date } } } } } } }`
	counts := make([]int, 150)
	for i := range counts {
		counts[i] = 3
	}
	counts[120] = 150
	srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
		var body graphqlRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		tFirst, tPage := pageArgs(timesheetsPage, body.Query)
		rFirst, rPage := pageArgs(registrationsPage, body.Query)
		var rows []any
		for i := (tPage - 1) * tFirst; i < len(counts) && i < tPage*tFirst; i++ {
			items := []any{}
			for j := (rPage - 1) * rFirst; j < counts[i] && j < rPage*rFirst; j++ {
				items = append(items, map[string]any{"date": fmt.Sprintf("d%d", j)})
			}
			rows = append(rows, map[string]any{"id": strconv.Itoa(i), "registrations": map[string]any{
				"paginatorInfo": map[string]any{"total": counts[i], "hasMorePages": rPage*rFirst < counts[i]},
				"data":          items,
			}})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"hires": map[string]any{
			"paginatorInfo": map[string]any{"total": 1},
			"data": []any{map[string]any{"id": "h", "timesheets": map[string]any{
				"paginatorInfo": map[string]any{"total": len(counts), "hasMorePages": tPage*tFirst < len(counts)},
				"data":          rows,
			}}},
		}}})
	})
	defer srv.Close()
	var warn bytes.Buffer
	var result map[string]any
	if err := New(srv.URL, "token", WithWarnWriter(&warn)).Execute(context.Background(), query, nil, &result); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	timesheets := result["hires"].(map[string]any)["data"].([]any)[0].(map[string]any)["timesheets"].(map[string]any)["data"].([]any)
	if len(timesheets) != len(counts) {
		t.Fatalf("timesheets = %d, want %d", len(timesheets), len(counts))
	}
	for i, ts := range timesheets {
		regs := ts.(map[string]any)["registrations"].(map[string]any)
		if got, want := len(regs["data"].([]any)), min(counts[i], nestedPageSize); got != want {
			t.Fatalf("timesheet %d has %d registrations, want %d from page 1", i, got, want)
		}
		if _, ok := regs["paginatorInfo"].(map[string]any)["hasMorePages"]; ok {
			t.Fatalf("timesheet %d paginatorInfo keeps hasMorePages, which the CLI added", i)
		}
	}
	if want := "warning: hires.data[0].timesheets.data[120].registrations: only 100 of 150 items were fetched, because it is inside another paginated list"; !strings.Contains(warn.String(), want) {
		t.Errorf("warning = %q, want %q", warn.String(), want)
	}
}

// A follow-up page that cannot show the list ended keeps its items and warns.
func TestExecute_FollowUpPageWithoutAnEndIsReported(t *testing.T) {
	const query = `query Timesheets { timesheets { paginatorInfo { total } data { id registrations { paginatorInfo { total } data { date } } } } }`
	for name, tc := range map[string]struct{ info, reason string }{
		"empty page says more": {`{"total":150,"hasMorePages":true}`, "a follow-up page was empty but said more items exist"},
		"hasMorePages missing": {`{"total":150}`, "a follow-up page did not say whether more items exist"},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			srv := newTestServer(func(w http.ResponseWriter, r *http.Request) {
				requests++
				info, items := `{"total":150,"hasMorePages":true}`, `[{"date":"d0"}]`
				if requests > 1 {
					info, items = tc.info, `[]`
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"data":{"timesheets":{"paginatorInfo":{"total":1},"data":[{"id":"t","registrations":{"paginatorInfo":%s,"data":%s}}]}}}`, info, items)
			})
			defer srv.Close()
			var warn bytes.Buffer
			if err := New(srv.URL, "token", WithWarnWriter(&warn)).Execute(context.Background(), query, nil, nil); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if requests != 2 {
				t.Errorf("sent %d requests, want 2", requests)
			}
			if want := "warning: timesheets.data[0].registrations: only 1 of 150 items were fetched, because " + tc.reason; !strings.Contains(warn.String(), want) {
				t.Errorf("warning = %q, want %q", warn.String(), want)
			}
		})
	}
}

func TestNestedRowQueries(t *testing.T) {
	got := NestedRowQueries(nestedQuery, nestedSchema, "Timesheet")
	want := `query NestedPage { row0: timesheet(id: "1") { registrations(first: 100, page: 2) { paginatorInfo { total hasMorePages } data { date } } } }`
	if len(got) != 1 || got[0] != want {
		t.Errorf("NestedRowQueries() = %q, want [%q]", got, want)
	}
	if got := NestedRowQueries(nestedQuery, nil, ""); got != nil {
		t.Errorf("NestedRowQueries() without a schema = %q, want none", got)
	}
}
