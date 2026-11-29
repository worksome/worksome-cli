package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	gqlparse "github.com/vektah/gqlparser/v2/parser"
)

// nestedPageSize is the page size asked for on nested paginated lists. Without
// it the server's default of 10 applies, and a row's eleventh item is lost.
const nestedPageSize = 100

// maxNestedPage caps the pages fetched for one nested list: 5,000 items.
const maxNestedPage = 50

// maxNestedRequests caps the follow-up requests of one command, across every
// page that --all fetches.
const maxNestedRequests = 200

// maxRowsPerRequest caps how many rows one row-by-row follow-up asks for.
const maxRowsPerRequest = 100

// nestedPlan is a read query rewritten so its nested paginated lists can be
// completed.
type nestedPlan struct {
	query string
	shape operationShape
	roots []*selection
	// lists are the nested paginated selections, each with the
	// paginatorInfo keys the rewrite added and must strip from the output.
	lists map[*selection][]string
	// base holds each list's head before a page argument is added.
	base map[*selection]string
	// get holds, for a list whose parent type has one, the root query field
	// that returns the parent by id, so the list can be paged for its row alone.
	get    map[*selection]string
	schema Schema
}

// planNestedPages rewrites query so that every nested paginated list asks for
// nestedPageSize items and reports hasMorePages and total. schema and
// itemType, when known, type the selections so lists can be paged row by row.
// It returns nil for mutations, for queries without nested lists, and for
// queries it cannot parse.
func planNestedPages(query string, schema Schema, itemType string) *nestedPlan {
	if !isQuery(query) {
		return nil
	}
	open := operationSelectionStart(query)
	if open < 0 {
		return nil
	}
	roots, end, err := parseSelectionSet(query, open)
	if err != nil {
		return nil
	}
	plan := &nestedPlan{roots: roots, lists: map[*selection][]string{}, base: map[*selection]string{}, get: map[*selection]string{}, schema: schema}
	if len(roots) != 1 {
		itemType = ""
	}
	for _, r := range roots {
		if info, data := paginatorParts(r); data != nil {
			plan.mark(info.children, "")
			plan.mark(data.children, itemType)
			continue
		}
		plan.mark(r.children, itemType)
	}
	if len(plan.lists) == 0 {
		return nil
	}
	plan.shape = operationShape{query: query, open: open, end: end}
	plan.query = plan.render(0, nil)
	return plan
}

// mark records the paginated lists among sels, which select on typeName ("" when
// unknown).
func (p *nestedPlan) mark(sels []*selection, typeName string) {
	for _, s := range sels {
		if s.key == "" {
			p.mark(s.children, fragmentType(s.head, typeName))
			continue
		}
		field := p.schema[typeName].Fields[fieldName(s.head)]
		info, data := paginatorParts(s)
		if info != nil && data != nil && !hasArg(s.head, "page") {
			var added []string
			for _, key := range []string{"hasMorePages", "total"} {
				if findSelection(info.children, key) == nil {
					info.children = append(info.children, &selection{head: key, key: key})
					added = append(added, key)
				}
			}
			p.lists[s] = added
			p.base[s] = withArg(s.head, "first", fmt.Sprint(nestedPageSize))
			if get := p.schema[typeName].Get; get != "" && !strings.Contains(s.render(), "$") {
				p.get[s] = get
			}
			p.mark(info.children, "")
			p.mark(data.children, field.Type)
			continue
		}
		p.mark(s.children, field.Type)
	}
}

// fieldName is the schema field a selection head names, without alias or
// arguments.
func fieldName(head string) string {
	name, _, _ := strings.Cut(head, "(")
	if _, after, ok := strings.Cut(name, ":"); ok {
		name = after
	}
	return strings.TrimSpace(name)
}

// fragmentType is the type an inline fragment selects on, or typeName when the
// fragment names none.
func fragmentType(head, typeName string) string {
	if after, ok := strings.CutPrefix(strings.TrimSpace(head), "... on "); ok {
		return strings.TrimSpace(after)
	}
	return typeName
}

// setPage puts the lists in only, or every nested list when only is nil, on
// the given page; the rest, and page 0, leave the page argument out.
func (p *nestedPlan) setPage(page int, only map[*selection]bool) {
	for s, head := range p.base {
		s.head = head
		if page > 0 && (only == nil || only[s]) {
			s.head = withArg(head, "page", fmt.Sprint(page))
		}
	}
}

// render returns the query with the lists in only, or every nested list when
// only is nil, on the given page.
func (p *nestedPlan) render(page int, only map[*selection]bool) string {
	p.setPage(page, only)
	parts := make([]string, len(p.roots))
	for i, r := range p.roots {
		parts[i] = r.render()
	}
	q := p.shape.query
	return q[:p.shape.open] + "{ " + strings.Join(parts, " ") + " }" + q[p.shape.end:]
}

// rowQuery asks for the given page of each list, for its row alone: the
// parent is fetched by id through its type's get query, under alias rowN.
func (p *nestedPlan) rowQuery(page int, lists []*nestedList) string {
	p.setPage(0, nil)
	parts := make([]string, len(lists))
	for i, l := range lists {
		l.sel.head = withArg(p.base[l.sel], "page", fmt.Sprint(page))
		parts[i] = fmt.Sprintf("%s: %s(id: %s) { %s }", rowAlias(i), p.get[l.sel], quoteString(fmt.Sprint(l.parent["id"])), l.sel.render())
		l.sel.head = p.base[l.sel]
	}
	return "query NestedPage { " + strings.Join(parts, " ") + " }"
}

func rowAlias(i int) string { return fmt.Sprintf("row%d", i) }

// quoteString writes s as a GraphQL string literal; JSON escapes are valid
// GraphQL escapes.
func quoteString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(buf.String())
}

// paginatorParts returns the paginatorInfo and data selections of a paginated
// list, or nils when s is not one.
func paginatorParts(s *selection) (info, data *selection) {
	if s.key == "" {
		return nil, nil
	}
	info = findSelection(s.children, "paginatorInfo")
	data = findSelection(s.children, "data")
	if info == nil || data == nil || len(info.children) == 0 || len(data.children) == 0 {
		return nil, nil
	}
	return info, data
}

// hasArg reports whether a field head passes the named argument.
func hasArg(head, name string) bool {
	doc, err := gqlparse.ParseQuery(&ast.Source{Input: "{ " + head + " }"})
	if err != nil || len(doc.Operations) == 0 || len(doc.Operations[0].SelectionSet) == 0 {
		return false
	}
	field, ok := doc.Operations[0].SelectionSet[0].(*ast.Field)
	return ok && field.Arguments.ForName(name) != nil
}

// withArg adds name: value to a field head, unless the head already passes it.
func withArg(head, name, value string) string {
	if hasArg(head, name) {
		return head
	}
	if i := strings.LastIndex(head, ")"); i >= 0 {
		return head[:i] + ", " + name + ": " + value + head[i:]
	}
	return head + "(" + name + ": " + value + ")"
}

// nestedList is one occurrence of a nested paginated list in a response.
type nestedList struct {
	path   []any
	sel    *selection
	list   map[string]any
	parent map[string]any
	// inner marks a list inside another nested list's items. Its parent row
	// moves between pages of the outer list, so it cannot be completed.
	inner bool
}

// collectLists walks data alongside the plan's selections and returns every
// nested paginated list in it, keyed by response path.
func (p *nestedPlan) collectLists(data any) map[string]*nestedList {
	out := map[string]*nestedList{}
	m, _ := data.(map[string]any)
	p.walk(m, p.roots, nil, false, out)
	return out
}

func (p *nestedPlan) walk(obj map[string]any, sels []*selection, path []any, inner bool, out map[string]*nestedList) {
	if obj == nil {
		return
	}
	for _, s := range sels {
		if s.key == "" {
			p.walk(obj, s.children, path, inner, out)
			continue
		}
		val := obj[s.key]
		here := append(append([]any(nil), path...), s.key)
		if _, ok := p.lists[s]; ok {
			list, _ := val.(map[string]any)
			if list == nil {
				continue
			}
			out[formatPath(here)] = &nestedList{path: here, sel: s, list: list, parent: obj, inner: inner}
			_, data := paginatorParts(s)
			items, _ := list["data"].([]any)
			for i, item := range items {
				m, _ := item.(map[string]any)
				p.walk(m, data.children, append(append([]any(nil), here...), "data", i), true, out)
			}
			continue
		}
		switch v := val.(type) {
		case map[string]any:
			p.walk(v, s.children, here, inner, out)
		case []any:
			for i, item := range v {
				m, _ := item.(map[string]any)
				p.walk(m, s.children, append(append([]any(nil), here...), i), inner, out)
			}
		}
	}
}

// completeNested fetches the remaining pages of every nested list the first
// response cut short, appends them, and warns on stderr about any list it
// could not complete. A list whose parent has an id and a get query is paged
// for its row alone; any other list by re-sending the whole query.
func (c *Client) completeNested(ctx context.Context, plan *nestedPlan, variables map[string]any, raw json.RawMessage) (json.RawMessage, error) {
	data, err := decodeNumbers(raw)
	if err != nil {
		return nil, fmt.Errorf("decoding data: %w", err)
	}
	lists := plan.collectLists(data)

	byRow := map[string]*nestedList{}
	whole := map[string]*nestedList{}
	unfinished := map[string]string{}
	for key, l := range lists {
		if !hasMore(l.list) {
			continue
		}
		_, hasID := l.parent["id"]
		switch {
		case l.inner:
			unfinished[key] = "it is inside another paginated list"
		case hasID && plan.get[l.sel] != "":
			byRow[key] = l
		case !hasID && inList(l.path):
			unfinished[key] = "its row has no id to match it across requests (add id to --fields)"
		default:
			whole[key] = l
		}
	}

	for page := 2; len(byRow)+len(whole) > 0; page++ {
		if page > maxNestedPage {
			stopAll(unfinished, fmt.Sprintf("the CLI stops after %d pages", maxNestedPage), byRow, whole)
			break
		}
		keys := sortedKeys(byRow)
		for start := 0; start < len(keys); start += maxRowsPerRequest {
			if err := c.nextPageByRow(ctx, plan, page, keys[start:min(start+maxRowsPerRequest, len(keys))], byRow, unfinished); err != nil {
				return nil, err
			}
		}
		if len(whole) > 0 {
			if err := c.nextPageWhole(ctx, plan, page, variables, whole, unfinished); err != nil {
				return nil, err
			}
		}
	}

	// Rows appended above bring inner lists of their own, on their first page.
	lists = plan.collectLists(data)
	for key, l := range lists {
		if _, cut := unfinished[key]; !cut && hasMore(l.list) {
			unfinished[key] = "it is inside another paginated list"
		}
	}
	for _, key := range sortedKeys(unfinished) {
		reason, l := unfinished[key], lists[key]
		items, _ := l.list["data"].([]any)
		info, _ := l.list["paginatorInfo"].(map[string]any)
		_, _ = fmt.Fprintf(c.warnw, "warning: %s: only %d of %v items were fetched, because %s\n", key, len(items), info["total"], reason)
	}
	for _, l := range lists {
		if info, ok := l.list["paginatorInfo"].(map[string]any); ok {
			for _, key := range plan.lists[l.sel] {
				delete(info, key)
			}
		}
	}

	out, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("encoding data: %w", err)
	}
	return out, nil
}

// nextPageByRow fetches the given page of the lists under keys, each for its
// row alone, in one request.
func (c *Client) nextPageByRow(ctx context.Context, plan *nestedPlan, page int, keys []string, pending map[string]*nestedList, unfinished map[string]string) error {
	batch := make(map[string]*nestedList, len(keys))
	lists := make([]*nestedList, len(keys))
	for i, key := range keys {
		batch[key], lists[i] = pending[key], pending[key]
	}
	next, ok, err := c.followUp(ctx, plan.rowQuery(page, lists), nil, unfinished, batch)
	if err != nil {
		return err
	}
	if !ok {
		for _, key := range keys {
			delete(pending, key)
		}
		return nil
	}
	m, _ := next.(map[string]any)
	for i, key := range keys {
		row, _ := m[rowAlias(i)].(map[string]any)
		more, _ := row[lists[i].sel.key].(map[string]any)
		if more == nil {
			unfinished[key] = "a follow-up request did not return its row"
			delete(pending, key)
			continue
		}
		if done, cut := appendPage(lists[i].list, more); done {
			if cut != "" {
				unfinished[key] = cut
			}
			delete(pending, key)
		}
	}
	return nil
}

// nextPageWhole re-sends the whole query with the pending lists on the given
// page, and appends their pages, matching rows by id. Other lists stay on page
// 1, so a row first seen on this page gets its own lists from their start.
func (c *Client) nextPageWhole(ctx context.Context, plan *nestedPlan, page int, variables map[string]any, pending map[string]*nestedList, unfinished map[string]string) error {
	only := make(map[*selection]bool, len(pending))
	for _, l := range pending {
		only[l.sel] = true
	}
	next, ok, err := c.followUp(ctx, plan.render(page, only), variables, unfinished, pending)
	if err != nil {
		return err
	}
	if !ok {
		clear(pending)
		return nil
	}
	nextLists := plan.collectLists(next)
	for key, l := range pending {
		more := nextLists[key]
		if more == nil || !sameRow(l.parent, more.parent) {
			unfinished[key] = "the data changed between requests"
			delete(pending, key)
			continue
		}
		if done, cut := appendPage(l.list, more.list); done {
			if cut != "" {
				unfinished[key] = cut
			}
			delete(pending, key)
		}
	}
	return nil
}

// followUp sends one follow-up request within the command's budget. When the
// budget is spent or the request fails, it records why for every list in
// pending and reports false; the pages fetched so far are kept. A cancelled
// or expired context is returned as an error instead.
func (c *Client) followUp(ctx context.Context, query string, variables map[string]any, unfinished map[string]string, pending map[string]*nestedList) (any, bool, error) {
	if !c.takeFollowUp() {
		stopAll(unfinished, fmt.Sprintf("the CLI stops after %d follow-up requests in one command", c.nestedLimit), pending)
		return nil, false, nil
	}
	raw, err := c.fetch(ctx, query, variables)
	var data any
	if err == nil {
		data, err = decodeNumbers(raw)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, fmt.Errorf("request cancelled: %w", ctx.Err())
		}
		stopAll(unfinished, fmt.Sprintf("a follow-up request failed: %v", err), pending)
		return nil, false, nil
	}
	return data, true, nil
}

// takeFollowUp spends one follow-up request from the command's budget.
func (c *Client) takeFollowUp() bool {
	c.nestedMu.Lock()
	defer c.nestedMu.Unlock()
	if c.nestedUsed >= c.nestedLimit {
		return false
	}
	c.nestedUsed++
	return true
}

// ResetFollowUps restores the follow-up budget, for a command that fetches
// the same data again, such as each --watch refresh.
func (c *Client) ResetFollowUps() {
	c.nestedMu.Lock()
	defer c.nestedMu.Unlock()
	c.nestedUsed = 0
}

// stopAll records reason for every list still pending and clears them.
func stopAll(unfinished map[string]string, reason string, pending ...map[string]*nestedList) {
	for _, m := range pending {
		for key := range m {
			unfinished[key] = reason
		}
		clear(m)
	}
}

// appendPage appends more's items to list and reports whether list needs no
// further page; cut says why it stays incomplete when more cannot show its end.
func appendPage(list, more map[string]any) (done bool, cut string) {
	items, _ := list["data"].([]any)
	moreItems, _ := more["data"].([]any)
	list["data"] = append(items, moreItems...)
	info, _ := more["paginatorInfo"].(map[string]any)
	hasMorePages, known := info["hasMorePages"].(bool)
	switch {
	case !known:
		return true, "a follow-up page did not say whether more items exist"
	case !hasMorePages:
		markComplete(list)
		return true, ""
	case len(moreItems) == 0:
		return true, "a follow-up page was empty but said more items exist"
	}
	return false, ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func hasMore(list map[string]any) bool {
	info, _ := list["paginatorInfo"].(map[string]any)
	more, _ := info["hasMorePages"].(bool)
	return more
}

// markComplete makes a completed list's paginatorInfo describe what it holds.
func markComplete(list map[string]any) {
	info, _ := list["paginatorInfo"].(map[string]any)
	if info == nil {
		return
	}
	info["hasMorePages"] = false
	if _, ok := info["count"]; ok {
		items, _ := list["data"].([]any)
		info["count"] = len(items)
	}
}

// sameRow reports whether two responses' parent rows are the same record.
// Rows are matched by position, so a row inserted between requests would
// otherwise receive another row's items; the id says whether it moved. A row
// without an id is only completed when it is not in a list.
func sameRow(a, b map[string]any) bool {
	return fmt.Sprint(a["id"]) == fmt.Sprint(b["id"])
}

// inList reports whether a response path passes through a list index.
func inList(path []any) bool {
	for _, seg := range path {
		if _, ok := seg.(int); ok {
			return true
		}
	}
	return false
}

// decodeNumbers decodes JSON keeping numbers verbatim, so re-encoding the data
// does not reformat them.
func decodeNumbers(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// formatPath renders a response path as GraphQLError.Location does.
func formatPath(path []any) string {
	jsonPath := make([]any, len(path))
	for i, seg := range path {
		if n, ok := seg.(int); ok {
			jsonPath[i] = float64(n)
			continue
		}
		jsonPath[i] = seg
	}
	return GraphQLError{Path: jsonPath}.Location()
}

// NestedPageQuery is query as sent for the given page of its nested lists, or
// query unchanged when it has none. Exported for the codegen schema guard.
func NestedPageQuery(query string, page int) string {
	plan := planNestedPages(query, nil, "")
	if plan == nil {
		return query
	}
	return plan.render(page, nil)
}

// NestedRowQueries are the row-by-row follow-ups ExecuteFor may send for
// query, one per nested list that can be paged for its row alone, with a
// placeholder id. Exported for the codegen schema guard.
func NestedRowQueries(query string, schema Schema, itemType string) []string {
	plan := planNestedPages(query, schema, itemType)
	if plan == nil {
		return nil
	}
	var out []string
	for s := range plan.get {
		out = append(out, plan.rowQuery(2, []*nestedList{{sel: s, parent: map[string]any{"id": "1"}}}))
	}
	sort.Strings(out)
	return out
}
