package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Client is a GraphQL client that sends queries to a Worksome API endpoint.
type Client struct {
	endpoint   string
	token      string
	httpClient *http.Client
	verbose    bool
	timeout    time.Duration
	userAgent  string
	cache      *Cache
	warnw      io.Writer
	fields     []string

	// nestedMu guards the follow-up request budget, shared by every query of
	// one command, so --all cannot multiply it by the number of pages.
	nestedMu    sync.Mutex
	nestedLimit int
	nestedUsed  int
}

// Option configures the Client.
type Option func(*Client)

// WithVerbose enables or disables verbose request/response logging to stderr.
func WithVerbose(v bool) Option {
	return func(c *Client) {
		c.verbose = v
	}
}

// WithTimeout sets the timeout for HTTP requests. If zero, the default 30s
// timeout is used. This is ignored when a custom HTTP client is provided via
// WithHTTPClient.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		c.timeout = d
	}
}

// WithUserAgent sets the User-Agent header for HTTP requests.
func WithUserAgent(ua string) Option {
	return func(c *Client) {
		c.userAgent = ua
	}
}

// WithHTTPClient overrides the default HTTP client used for requests.
// When set, any timeout configured via WithTimeout is ignored.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		c.httpClient = hc
	}
}

// WithCache enables response caching for read queries. Mutations are never
// cached. Pass a *Cache created with NewCache to share the cache across
// multiple clients, or create one per client.
func WithCache(cache *Cache) Option {
	return func(c *Client) {
		c.cache = cache
	}
}

// WithWarnWriter sets where non-fatal warnings (such as field errors in a
// partial response) are written. Defaults to os.Stderr so warnings stay out of
// piped stdout.
func WithWarnWriter(w io.Writer) Option {
	return func(c *Client) {
		c.warnw = w
	}
}

// WithFields narrows the GraphQL selection set of every operation to the given
// dot-notation field paths (e.g. "id", "worker.name"). Operations whose shape
// cannot be narrowed safely are sent unchanged.
func WithFields(fields []string) Option {
	return func(c *Client) {
		c.fields = slices.Clone(fields)
	}
}

// New creates a new GraphQL Client for the given endpoint and bearer token.
func New(endpoint, token string, opts ...Option) *Client {
	c := &Client{
		endpoint:    endpoint,
		token:       token,
		nestedLimit: maxNestedRequests,
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.userAgent == "" {
		c.userAgent = clientName
	}
	if c.warnw == nil {
		c.warnw = os.Stderr
	}
	// If no custom HTTP client was provided, create a default one with the
	// configured (or default 30s) timeout.
	if c.httpClient == nil {
		timeout := c.timeout
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		c.httpClient = &http.Client{Timeout: timeout}
	}
	return c
}

// graphqlRequest is the JSON body sent to the GraphQL endpoint.
type graphqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

// graphqlResponse is the top-level JSON envelope returned by the GraphQL endpoint.
type graphqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors GraphQLErrors   `json:"errors,omitempty"`
}

// GraphQLError represents a single error returned by a GraphQL API.
type GraphQLError struct {
	Message    string         `json:"message"`
	Path       []any          `json:"path,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
}

// Error implements the error interface. The response path is included when the
// API reports one, since a bare "Internal server error" repeated once per field
// says nothing about which field failed. The extensions code and any trace id
// follow in brackets, so a failure can be classified and looked up in the
// server's logs without re-running under --verbose.
func (e GraphQLError) Error() string {
	msg := e.Message
	if loc := e.Location(); loc != "" {
		msg = loc + ": " + msg
	}
	if tag := e.tag(); tag != "" {
		msg += " [" + tag + "]"
	}
	return msg
}

// traceKeys are the extension keys under which GraphQL servers commonly report
// an id that can be found in their logs. Lighthouse sets none by default; a
// platform-side error handler may add one, and it should reach the user when
// it does.
var traceKeys = []string{"trace_id", "traceId", "request_id", "requestId", "event_id", "eventId", "correlationId"}

// tag renders the machine-readable parts of an error's extensions: the code
// (BAD_USER_INPUT, FORBIDDEN, ...) and the first trace id present.
func (e GraphQLError) tag() string {
	var parts []string
	if code, ok := e.Extensions["code"].(string); ok && code != "" {
		parts = append(parts, code)
	}
	for _, k := range traceKeys {
		if id, ok := e.Extensions[k].(string); ok && id != "" {
			parts = append(parts, "trace "+id)
			break
		}
	}
	return strings.Join(parts, ", ")
}

// Location renders the error's response path in dotted form, e.g.
// ["hires","data",0,"triggersApproval"] becomes "hires.data[0].triggersApproval".
// It returns an empty string when the API reported no path.
func (e GraphQLError) Location() string {
	var b strings.Builder
	for _, seg := range e.Path {
		switch v := seg.(type) {
		case string:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(v)
		case float64: // list indices arrive as JSON numbers
			fmt.Fprintf(&b, "[%d]", int(v))
		default:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			fmt.Fprint(&b, v)
		}
	}
	return b.String()
}

// GraphQLErrors is a slice of GraphQLError that implements the error interface.
type GraphQLErrors []GraphQLError

// maxReportedErrors caps how many individual errors are rendered. A single page
// can carry one error per row per field, which is noise past the first few.
const maxReportedErrors = 5

// Error returns a combined error message from all GraphQL errors.
func (errs GraphQLErrors) Error() string {
	shown := errs
	var suffix string
	if len(errs) > maxReportedErrors {
		shown = errs[:maxReportedErrors]
		suffix = fmt.Sprintf("; (and %d more)", len(errs)-maxReportedErrors)
	}
	msgs := make([]string, len(shown))
	for i, e := range shown {
		msgs[i] = e.Error()
	}
	return strings.Join(msgs, "; ") + suffix
}

// Warning renders the errors as a multi-line stderr notice for the case where
// the API returned usable data alongside them.
func (errs GraphQLErrors) Warning() string {
	var b strings.Builder
	fmt.Fprintf(&b, "warning: the API returned %s alongside the data:\n", pluralise(len(errs), "error"))
	shown := errs
	if len(errs) > maxReportedErrors {
		shown = errs[:maxReportedErrors]
	}
	for _, e := range shown {
		fmt.Fprintf(&b, "  %s\n", e.Error())
	}
	if len(errs) > len(shown) {
		fmt.Fprintf(&b, "  (and %d more)\n", len(errs)-len(shown))
	}
	return b.String()
}

func pluralise(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// IsAuthError reports whether the errors contain an authentication failure.
func (errs GraphQLErrors) IsAuthError() bool {
	for _, e := range errs {
		if strings.Contains(e.Message, "Unauthenticated") {
			return true
		}
	}
	return false
}

// IsAuthError is a convenience helper that checks whether an error is, or wraps,
// a GraphQL authentication error (i.e. contains "Unauthenticated").
func IsAuthError(err error) bool {
	var gqlErrs GraphQLErrors
	return errors.As(err, &gqlErrs) && gqlErrs.IsAuthError()
}

const (
	maxRetries   = 3
	baseBackoff  = 1 * time.Second
	backoffScale = 2
)

// isQuery returns true when the GraphQL operation is a read query (not a
// mutation or subscription). It checks for a leading "query" keyword or an
// anonymous query (starts with "{").
func isQuery(query string) bool {
	q := strings.TrimSpace(query)
	return strings.HasPrefix(q, "query") || strings.HasPrefix(q, "{")
}

// ExecuteFor is Execute for an operation whose printed object has type typeName in
// schema: --fields may then name any field of that type, not only those the
// default query selects.
func (c *Client) ExecuteFor(ctx context.Context, query string, schema Schema, typeName string, variables map[string]any, result any) error {
	if len(c.fields) > 0 {
		selected, err := selectFields(query, schema, typeName, c.fields)
		if err != nil {
			return err
		}
		query = selected
	}
	return c.execute(ctx, query, schema, typeName, variables, result)
}

// Execute sends a GraphQL query and unmarshals the response data into result.
// It retries on transient network errors with exponential backoff (1s, 2s, 4s).
// When a Cache is configured via WithCache, read queries are served from the
// cache on hit and stored on miss. Mutations are never cached.
func (c *Client) Execute(ctx context.Context, query string, variables map[string]any, result any) error {
	if len(c.fields) > 0 {
		pruned, err := pruneQuery(query, c.fields)
		if err != nil {
			return err
		}
		query = pruned
	}
	return c.execute(ctx, query, nil, "", variables, result)
}

// execute sends query as is, completing nested paginated lists of a read
// query, and decodes the data into result. schema and typeName, when known,
// let nested lists be completed row by row.
func (c *Client) execute(ctx context.Context, query string, schema Schema, typeName string, variables map[string]any, result any) error {
	plan := planNestedPages(query, schema, typeName)
	if plan != nil {
		query = plan.query
	}
	data, err := c.fetch(ctx, query, variables)
	if err != nil {
		return err
	}
	if plan != nil && hasData(data) {
		if data, err = c.completeNested(ctx, plan, variables, data); err != nil {
			return err
		}
	}
	if result != nil && data != nil {
		if err := json.Unmarshal(data, result); err != nil {
			return fmt.Errorf("decoding data: %w", err)
		}
	}
	return nil
}

// fetch sends query and returns the response's data, from the cache when one
// is configured and holds it.
func (c *Client) fetch(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error) {
	cacheable := c.cache != nil && isQuery(query)

	// Check cache before making a network request.
	if cacheable {
		if data, ok := c.cache.Get(query, variables); ok {
			if c.verbose {
				log.Printf("[graphql] cache hit for query")
			}
			return data, nil
		}
	}

	reqBody := graphqlRequest{
		Query:     query,
		Variables: variables,
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshaling request: %w", err)
	}

	if c.verbose {
		log.Printf("[graphql] --> POST %s\n%s", c.endpoint, string(payload))
	}

	// A mutation that got no response may have been applied, so it is never retried.
	isMutation := !isQuery(query)
	attempts := maxRetries
	if isMutation {
		attempts = 1
	}

	var lastErr error
	for attempt := range attempts {
		var respBody []byte
		respBody, lastErr = c.doRequest(ctx, payload)
		if lastErr != nil {
			// Don't retry non-transient errors (HTTP status codes, context cancellation).
			if ctx.Err() != nil {
				if isMutation && !requestNotSent(lastErr) {
					return nil, fmt.Errorf("request cancelled (%w); the server may have applied the mutation — read the record before retrying", ctx.Err())
				}
				return nil, fmt.Errorf("request cancelled: %w", ctx.Err())
			}
			var he *httpError
			if errors.As(lastErr, &he) {
				return nil, lastErr
			}
			// A certificate that doesn't verify won't start verifying on
			// attempt three. Common in slim containers with no CA bundle.
			var cve *tls.CertificateVerificationError
			if errors.As(lastErr, &cve) {
				return nil, lastErr
			}
			if isMutation {
				if requestNotSent(lastErr) {
					return nil, fmt.Errorf("mutation not sent (%w); the server never received it", lastErr)
				}
				return nil, fmt.Errorf("mutation sent but no response received (%w); the server may have applied it — read the record before retrying", lastErr)
			}
			if c.verbose {
				log.Printf("[graphql] attempt %d/%d failed: %v", attempt+1, maxRetries, lastErr)
			}
			backoff := baseBackoff * time.Duration(pow(backoffScale, attempt))
			select {
			case <-time.After(backoff):
				continue
			case <-ctx.Done():
				return nil, fmt.Errorf("request cancelled during backoff: %w", ctx.Err())
			}
		}

		if c.verbose {
			log.Printf("[graphql] <-- %s", string(respBody))
		}

		var gqlResp graphqlResponse
		if err := json.Unmarshal(respBody, &gqlResp); err != nil {
			return nil, fmt.Errorf("decoding response: %w", err)
		}

		// GraphQL reports field-level failures in "errors" while still
		// returning every field that did resolve. Per the spec, data is null
		// only when the request could not be executed at all — that is the
		// case that deserves a non-zero exit. Anything else is a partial
		// success: surface the failures on stderr and hand back the data.
		partial := len(gqlResp.Errors) > 0
		if partial && !hasData(gqlResp.Data) {
			return nil, gqlResp.Errors
		}
		if partial {
			_, _ = fmt.Fprint(c.warnw, gqlResp.Errors.Warning())
		}

		// Store successful query responses in the cache. A partial response is
		// not cached: the missing fields would be served as though they were
		// real for the lifetime of the entry.
		if cacheable && !partial && hasData(gqlResp.Data) {
			c.cache.Set(query, variables, gqlResp.Data)
		}

		return gqlResp.Data, nil
	}

	return nil, fmt.Errorf("request failed after %d attempts: %w", maxRetries, lastErr)
}

// errCreatingRequest marks a failure to build the HTTP request, before anything is sent.
var errCreatingRequest = errors.New("creating request")

// sentError marks a transport failure after a connection was obtained, such as a failed redirect hop.
type sentError struct{ err error }

func (e *sentError) Error() string { return e.err.Error() }
func (e *sentError) Unwrap() error { return e.err }

// notSentError marks a transport failure before any connection was obtained, so nothing was written.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }

// requestNotSent reports whether err happened before the request could reach the server.
func requestNotSent(err error) bool {
	var se *sentError
	if errors.As(err, &se) {
		return false
	}
	var nse *notSentError
	if errors.Is(err, errCreatingRequest) || errors.As(err, &nse) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// httpError is a non-retryable error indicating an unexpected HTTP status code.
type httpError struct {
	StatusCode int
	Body       string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("unexpected status %d: %s", e.StatusCode, e.Body)
}

// Client names reported to the API. The introspection tool gets one of its own
// so the usage dashboard can tell the nightly schema-drift run apart from human
// CLI use rather than lumping both under one client.
const (
	clientName           = "worksome-cli"
	introspectClientName = clientName + "-introspect"
)

// UserAgent identifies the CLI and its platform to the API. Every client.New
// caller needs it: an unversioned agent also drops the Apollo client-version.
func UserAgent(version string) string {
	return agent(clientName, version)
}

// IntrospectUserAgent identifies cmd/introspect, which builds its own request
// rather than going through Client, so that its traffic is attributed to this
// tooling instead of Go's default agent.
func IntrospectUserAgent(version string) string {
	return agent(introspectClientName, version)
}

func agent(name, version string) string {
	return fmt.Sprintf("%s/%s (%s/%s)", name, version, runtime.GOOS, runtime.GOARCH)
}

// SetIdentityHeaders labels req as coming from this tooling. Callers that build
// their own request — cmd/introspect — go through here so every call path
// identifies itself the same way, and so a header added here reaches all of
// them.
func SetIdentityHeaders(req *http.Request, userAgent string) {
	req.Header.Set("User-Agent", userAgent)

	// Apollo client awareness: the gateway tags its spans with these, and it
	// replaces the User-Agent before the API sees it.
	name, ver := clientNameVersion(userAgent)
	if name != "" {
		req.Header.Set("apollographql-client-name", name)
	}
	if ver != "" {
		req.Header.Set("apollographql-client-version", ver)
	}
}

// clientNameVersion splits a User-Agent such as "worksome-cli/0.7.0 (darwin/arm64)"
// into the Apollo client-awareness name and version, leaving the platform detail
// to the User-Agent alone.
func clientNameVersion(userAgent string) (name, version string) {
	product, _, _ := strings.Cut(userAgent, " ")
	name, version, _ = strings.Cut(product, "/")
	return name, version
}

// doRequest performs a single HTTP POST and returns the raw response body.
func (c *Client) doRequest(ctx context.Context, payload []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCreatingRequest, err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	SetIdentityHeaders(req, c.userAgent)

	var gotConn atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { gotConn.Store(true) },
	}))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if gotConn.Load() {
			err = &sentError{err: err}
		} else {
			err = &notSentError{err: err}
		}
		return nil, fmt.Errorf("sending request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		contentType := resp.Header.Get("Content-Type")
		bodyStr := string(body)
		// A 401 demanding Basic auth is a gateway in front of the endpoint, not
		// a bad token: the Bearer token occupies the Authorization header, so
		// the CLI cannot satisfy it. Only the UI hosts are gated this way, so
		// name the API host rather than saying "check the URL".
		if resp.StatusCode == http.StatusUnauthorized &&
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(resp.Header.Get("WWW-Authenticate"))), "basic") {
			body := "this endpoint is behind HTTP Basic authentication, which the CLI cannot pass — you may be using the UI hostname instead of the API hostname"
			if hint := apiHostHint(c.endpoint); hint != "" {
				body += ". Try " + hint
			}
			return nil, &httpError{StatusCode: resp.StatusCode, Body: body}
		}
		// Detect non-JSON responses (HTML error pages, etc.) and show a clean message
		if !strings.Contains(contentType, "json") || strings.HasPrefix(strings.TrimSpace(bodyStr), "<") {
			return nil, &httpError{
				StatusCode: resp.StatusCode,
				Body:       fmt.Sprintf("endpoint returned %s (expected JSON). Check that the endpoint URL is correct.", contentType),
			}
		}
		return nil, &httpError{StatusCode: resp.StatusCode, Body: bodyStr}
	}

	return body, nil
}

// apiHostHint turns a Worksome UI endpoint into its API counterpart
// ("demo.sand.aws…" -> "demo-api.sand.aws…"), or "" when there is nothing to
// suggest.
func apiHostHint(endpoint string) string {
	u, err := url.Parse(endpoint)
	// Hosts are case-insensitive, so match and rebuild on a lowered copy.
	if err != nil || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".worksome.com") {
		return ""
	}
	label, rest, ok := strings.Cut(strings.ToLower(u.Host), ".")
	if !ok || label == "api" || strings.HasSuffix(label, "-api") {
		return ""
	}
	u.Host = label + "-api." + rest
	// The endpoint may carry basic-auth credentials; the hint is shown to the user.
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// hasData reports whether the response carries a usable data envelope. An
// absent key and a literal JSON null both mean "nothing resolved".
func hasData(data json.RawMessage) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// pow computes base^exp for small non-negative integers.
func pow(base, exp int) int {
	result := 1
	for range exp {
		result *= base
	}
	return result
}

// WrapOperation prefixes an error with the GraphQL operation name for context.
//
// A GraphQL error already renders its own response path, whose first segment
// is usually the operation name, so a naive prefix produced "profile: profile:
// Unauthenticated." The prefix is skipped when it would just be repeated, and
// still applied to transport and decode errors, which carry no location.
func WrapOperation(operation string, err error) error {
	if err == nil {
		return nil
	}
	// Skip the prefix when the message already opens with this operation as a
	// whole path segment: "profile: ..." or "hires.data[0].field: ...". The
	// delimiter check stops "hire" matching an error located at "hires".
	if msg := err.Error(); strings.HasPrefix(msg, operation) {
		switch rest := msg[len(operation):]; {
		case rest == "", rest[0] == ':', rest[0] == '.', rest[0] == '[':
			return err
		}
	}
	return fmt.Errorf("%s: %w", operation, err)
}
