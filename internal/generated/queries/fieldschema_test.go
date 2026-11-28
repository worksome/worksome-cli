package queries

// Hand-written. The generator only writes queries.go and fieldschema.go, so
// this file survives `make generate`.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/validator/rules"
	"github.com/worksome/worksome-cli/internal/client"
	"github.com/worksome/worksome-cli/internal/output"
)

// capture serves an empty timesheets page and records the query sent.
func capture(t *testing.T, sent *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		*sent = req.Query
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"timesheets":{"paginatorInfo":{"hasMorePages":false},"data":[]}}}`))
	}))
}

// The default selection leaves a nested worker's contact details out; naming
// them in --fields still selects them.
func TestTimesheetsWorkerContactDetailsOnlyOnRequest(t *testing.T) {
	var sent string
	srv := capture(t, &sent)
	defer srv.Close()

	if _, err := NewQuerier(client.New(srv.URL, "token")).Timesheets(context.Background(), map[string]any{"first": 10}); err != nil {
		t.Fatalf("Timesheets() error = %v", err)
	}
	if strings.Contains(sent, "email") || strings.Contains(sent, "phone") {
		t.Errorf("default query selects contact details: %s", sent)
	}

	q := NewQuerier(client.New(srv.URL, "token", client.WithFields([]string{"id", "worker.email", "worker.phone"})))
	if _, err := q.Timesheets(context.Background(), map[string]any{"first": 10}); err != nil {
		t.Fatalf("Timesheets() error = %v", err)
	}
	if !strings.Contains(sent, "worker { email phone }") {
		t.Errorf("--fields worker.email,worker.phone should select them: %s", sent)
	}
}

// The acceptance case for --fields on timesheets: registration items, and the
// hire's job and company, none of which the default query selects.
func TestTimesheetsFieldsReachTheWholeSchema(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		sent = req.Query
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"timesheets":{"paginatorInfo":{"hasMorePages":false},"data":[]}}}`))
	}))
	defer srv.Close()

	fields := []string{"id", "startDate", "registrations.date", "registrations.duration", "hire.job.name", "hire.company.name"}
	q := NewQuerier(client.New(srv.URL, "token", client.WithFields(fields)))
	if _, err := q.Timesheets(context.Background(), map[string]any{"first": 10}); err != nil {
		t.Fatalf("Timesheets() error = %v", err)
	}

	for _, want := range []string{
		"registrations { paginatorInfo { total } data { date duration } }",
		"hire { job { name } company { name } }",
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("wire query = %s\nwant it to contain %s", sent, want)
		}
	}

	assertValidQuery(t, sent)
}

// A field_arguments entry is reached by its alias, sent with its fixed
// arguments, and printed under the alias.
func TestPaymentRequestsCompanyAmountByAlias(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		sent = req.Query
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"paymentRequests":{"paginatorInfo":{"hasMorePages":false},"data":[{"id":"1","companyNetAmount":120.5}]}}}`))
	}))
	defer srv.Close()

	fields := []string{"id", "companyNetAmount"}
	q := NewQuerier(client.New(srv.URL, "token", client.WithFields(fields)))
	result, err := q.PaymentRequests(context.Background(), map[string]any{"first": 10})
	if err != nil {
		t.Fatalf("PaymentRequests() error = %v", err)
	}
	if want := "data { id companyNetAmount: netAmount(accountType: COMPANY) }"; !strings.Contains(sent, want) {
		t.Errorf("wire query = %s\nwant it to contain %s", sent, want)
	}
	assertValidQuery(t, sent)

	rows, _ := output.FilterFields(result["paymentRequests"].(map[string]any)["data"], fields).([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["companyNetAmount"] != 120.5 {
		t.Errorf("FilterFields() = %v, want companyNetAmount kept", rows)
	}

	// Not named: the default selection stays without it.
	sent = ""
	q = NewQuerier(client.New(srv.URL, "token"))
	if _, err := q.PaymentRequests(context.Background(), map[string]any{"first": 10}); err != nil {
		t.Fatalf("PaymentRequests() error = %v", err)
	}
	if strings.Contains(sent, "companyNetAmount") || strings.Contains(sent, "netAmount(") {
		t.Errorf("default query selects a field_arguments entry: %s", sent)
	}
}

func assertValidQuery(t *testing.T, query string) {
	t.Helper()
	schemaSrc, err := os.ReadFile("../../../schema/schema.graphql")
	if err != nil {
		t.Fatalf("reading schema: %v", err)
	}
	schema, gqlErr := gqlparser.LoadSchema(&ast.Source{Name: "schema.graphql", Input: string(schemaSrc)})
	if gqlErr != nil {
		t.Fatalf("loading schema: %v", gqlErr)
	}
	if _, errs := gqlparser.LoadQueryWithRules(schema, query, rules.NewDefaultRules()); errs != nil {
		t.Errorf("wire query is invalid against the schema: %v\n%s", errs, query)
	}
}

// multiFactor returns a union: a nested contact field left out of the default
// is still reachable through the union's interface fragment.
func TestMultiFactorOwnerEmailThroughUnion(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		sent = req.Query
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"multiFactor":null}}`))
	}))
	defer srv.Close()

	q := NewQuerier(client.New(srv.URL, "token", client.WithFields([]string{"id", "owner.email"})))
	if _, err := q.MultiFactor(context.Background(), map[string]any{"id": "1"}); err != nil {
		t.Fatalf("MultiFactor() error = %v", err)
	}
	if want := "... on HasMultiFactorMetadata { id owner { email } }"; !strings.Contains(sent, want) {
		t.Errorf("wire query = %s\nwant it to contain %s", sent, want)
	}
	assertValidQuery(t, sent)
}

func TestTimesheetsUnknownFieldListsValidFields(t *testing.T) {
	q := NewQuerier(client.New("http://127.0.0.1:1", "token", client.WithFields([]string{"registrations.hours"})))
	_, err := q.Timesheets(context.Background(), map[string]any{"first": 10})
	if err == nil {
		t.Fatal("Timesheets() error = nil, want an unknown-field error")
	}
	for _, want := range []string{`unknown field "registrations.hours"`, "date", "duration"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %s", err, want)
		}
	}
}
