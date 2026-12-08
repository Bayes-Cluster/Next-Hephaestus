package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type Tokens func(context.Context) (bearer, git string, err error)

const gitTokenHeader = "X-Heph-Git-Token"

type requestProgressKey struct{}

// WithRequestProgress sets a callback around non-streaming API calls.
func WithRequestProgress(ctx context.Context, start func() func()) context.Context {
	return context.WithValue(ctx, requestProgressKey{}, start)
}

type Client struct {
	base          string
	http          *http.Client
	tokens        Tokens
	requireGitTLS bool
}

func NewClient(server string, tokens Tokens) (*Client, error) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("server must be an HTTP(S) URL without credentials, query or fragment")
	}
	return &Client{base: strings.TrimRight(u.String(), "/"), http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, tokens: tokens, requireGitTLS: true}, nil
}

func (c *Client) request(ctx context.Context, method, path string, data any) (*http.Response, error) {
	var body io.Reader
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, body)
	if err != nil {
		return nil, err
	}
	if uid := api.ExpectedJobUID(ctx); uid != "" && strings.HasPrefix(path, "/jobs/") {
		query := req.URL.Query()
		query.Set("uid", uid)
		req.URL.RawQuery = query.Encode()
	}
	if group := api.JobLogGroup(ctx); group != "" && strings.HasPrefix(req.URL.Path, "/api/v1/jobs/") && strings.HasSuffix(req.URL.Path, "/logs") {
		query := req.URL.Query()
		query.Set("group", group)
		req.URL.RawQuery = query.Encode()
	}
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var git string
	if c.tokens != nil && path != "/auth/config" {
		bearer, token, err := c.tokens(ctx)
		if err != nil {
			return nil, err
		}
		setBearer(req.Header, bearer)
		git = token
	}
	if method == http.MethodPost && (path == "/jobs" || path == "/workflows" || path == "/devpods") {
		var username string
		if credential, ok := ctx.Value(gitCredentialKey{}).(gitCredential); ok {
			git, username = credential.secret, credential.username
		}
		if git != "" {
			if c.requireGitTLS && req.URL.Scheme != "https" {
				return nil, fmt.Errorf("Git credentials require an HTTPS server URL")
			}
			req.Header.Set(gitTokenHeader, git)
			if username != "" {
				req.Header.Set("X-Heph-Git-Username", username)
			}
		}
	}
	return c.do(req)
}

// setBearer puts the tenant's bearer token on a request or handshake header; every
// authenticated call in this package goes through it.
func setBearer(header http.Header, bearer string) {
	header.Set("Authorization", "Bearer "+bearer)
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	return nil, responseError(resp)
}

func responseError(resp *http.Response) error {
	defer resp.Body.Close()
	var details api.ErrorResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&details); err == nil && details.Error.Code != "" {
		return details.Error
	}
	return &StatusError{Status: resp.StatusCode, Text: fmt.Sprintf("server returned HTTP %s", resp.Status)}
}

// StatusError is a rejection whose body carried no API error: the status line is all the
// server said. Transient-failure classification reads the status instead of matching the
// message's text.
type StatusError struct {
	Status int
	Text   string
}

func (e *StatusError) Error() string { return e.Text }

// IsTransient reports whether a failed call is the machinery refusing to answer — the
// server's transient codes, a gateway rejection without an error body, or a transport
// failure — rather than its answer about the workload. Waiters and watchers retry these;
// anything else is final.
func IsTransient(err error) bool {
	var apiErr api.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case "UNAVAILABLE", "BAD_GATEWAY", "NOT_READY":
			return true
		}
		return false
	}
	var status *StatusError
	if errors.As(err, &status) {
		return status.Status == http.StatusBadGateway || status.Status == http.StatusServiceUnavailable
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (c *Client) json(ctx context.Context, method, path string, input, output any) error {
	return c.jsonTimeout(ctx, method, path, input, output, 30*time.Second)
}

func (c *Client) jsonTimeout(ctx context.Context, method, path string, input, output any, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if start, ok := ctx.Value(requestProgressKey{}).(func() func()); ok {
		defer start()()
	}
	resp, err := c.request(ctx, method, path, input)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if output == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(output)
}

func (c *Client) AuthConfig(ctx context.Context) (out api.AuthConfigResponse, err error) {
	err = c.json(ctx, http.MethodGet, "/auth/config", nil, &out)
	return
}

func (c *Client) WhoAmI(ctx context.Context) (out api.UserInfo, err error) {
	err = c.json(ctx, http.MethodGet, "/me", nil, &out)
	return
}

// Healthz probes the server's unauthenticated health endpoint without credentials, so it
// answers where every other call would demand a login first.
func (c *Client) Healthz(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// groupQuery selects the group a read acts under. An empty group is left to the server, which
// uses the caller's default group.
func groupQuery(group string) string {
	if group == "" {
		return ""
	}
	return "?group=" + url.QueryEscape(group)
}

func (c *Client) BillingSummary(ctx context.Context, group string) (out api.BillingSummary, err error) {
	err = c.json(ctx, http.MethodGet, "/billing/summary"+groupQuery(group), nil, &out)
	return out, err
}

func (c *Client) Flavors(ctx context.Context) (out []api.FlavorInfo, err error) {
	err = c.json(ctx, http.MethodGet, "/flavors", nil, &out)
	return
}

func (c *Client) Images(ctx context.Context) (out []api.ImageInfo, err error) {
	err = c.json(ctx, http.MethodGet, "/images", nil, &out)
	return
}

func (c *Client) Datasets(ctx context.Context, group string) (out []api.DatasetInfo, err error) {
	err = c.json(ctx, http.MethodGet, "/datasets"+groupQuery(group), nil, &out)
	return
}

func (c *Client) Quota(ctx context.Context, group string) (out api.QuotaResponse, err error) {
	err = c.json(ctx, http.MethodGet, "/quota"+groupQuery(group), nil, &out)
	return
}

func (c *Client) Jobs(ctx context.Context, options api.JobListOptions) (out []api.JobInfo, err error) {
	if options.Limit < 0 {
		return nil, fmt.Errorf("limit must be non-negative")
	}
	query := url.Values{}
	if options.Limit > 0 {
		query.Set("limit", strconv.Itoa(options.Limit))
	}
	if options.Status != "" {
		query.Set("status", options.Status)
	}
	if options.History {
		query.Set("history", "true")
	}
	if options.After != "" {
		query.Set("after", options.After)
	}
	if options.Group != "" {
		query.Set("group", options.Group)
	}
	path := (&url.URL{Path: "/jobs", RawQuery: query.Encode()}).String()
	err = c.json(ctx, http.MethodGet, path, nil, &out)
	return
}

func (c *Client) JobMetrics(ctx context.Context, name string) (out api.WorkloadMetrics, err error) {
	path, err := resourcePath("/jobs", name)
	if err == nil {
		err = c.json(ctx, http.MethodGet, path+"/metrics", nil, &out)
	}
	return
}

// JobHistoryMetrics reads one page of a job's collected training scalars. An empty group leaves
// the choice to the server, after continues from a previous page's next cursor, and a limit of
// zero takes the server's page size.
func (c *Client) JobHistoryMetrics(ctx context.Context, uid, group string, limit int, after string) (out storage.MetricsPage, err error) {
	path, err := resourcePath("/job-history", uid)
	if err != nil {
		return out, err
	}
	query := url.Values{}
	if group != "" {
		query.Set("group", group)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	if after != "" {
		query.Set("after", after)
	}
	suffix := ""
	if len(query) > 0 {
		suffix = "?" + query.Encode()
	}
	err = c.json(ctx, http.MethodGet, path+"/metrics"+suffix, nil, &out)
	return
}

func (c *Client) GetJob(ctx context.Context, name string) (out api.JobInfo, err error) {
	path, err := jobPath(name)
	if err == nil {
		err = c.json(ctx, http.MethodGet, path, nil, &out)
	}
	return
}

func (c *Client) Submit(ctx context.Context, req api.SubmitJobRequest) (out api.JobInfo, err error) {
	err = c.json(ctx, http.MethodPost, "/jobs", req, &out)
	return
}

func (c *Client) Cancel(ctx context.Context, name string) error {
	path, err := jobPath(name)
	if err != nil {
		return err
	}
	return c.json(ctx, http.MethodDelete, path, nil, nil)
}

func jobPath(name string) (string, error) {
	return resourcePath("/jobs", name)
}

func resourcePath(collection, name string) (string, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", api.Error{Code: "INVALID_ARGUMENT", Message: "invalid resource name"}
	}
	return collection + "/" + url.PathEscape(name), nil
}

func (c *Client) Logs(ctx context.Context, name, pod string, tail int, follow bool, w io.Writer) error {
	path, err := jobPath(name)
	if err != nil {
		return err
	}
	return c.logs(ctx, path, "pod", pod, tail, follow, w)
}

// JobLogRecords reads one Pod's logs after the cursor, returning nil on a completed stream.
func (c *Client) JobLogRecords(ctx context.Context, name string, pod api.PodStatusInfo, cursor string, follow bool, emit func(api.LogEvent) error, warn func(string)) error {
	path, err := jobPath(name)
	if err != nil {
		return err
	}
	q := url.Values{"format": {"records"}, "pod": {pod.Name}, "follow": {strconv.FormatBool(follow)}}
	recordPod := pod.Name
	if pod.UID != "" {
		q.Set("pod_uid", pod.UID)
		recordPod += "/" + pod.UID
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	resp, err := c.request(ctx, http.MethodGet, path+"/logs?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("server did not return an SSE stream")
	}
	complete := false
	followComplete := errors.New("log follow complete")
	err = readSSE(resp.Body, func(kind string, data []byte) error {
		var event api.LogEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		switch kind {
		case "complete":
			if follow {
				return followComplete
			}
			complete = true
		case "error":
			return fmt.Errorf("%s", event.Line)
		case "warning":
			warn(event.Line)
		case "":
			if event.Pod != recordPod || event.Cursor == "" {
				return fmt.Errorf("invalid log record for pod %q", recordPod)
			}
			return emit(event)
		}
		return nil
	})
	if err == followComplete {
		return nil
	}
	if err == nil && !complete {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (c *Client) logs(ctx context.Context, path, key, selection string, tail int, follow bool, w io.Writer) error {
	if tail < 0 {
		return fmt.Errorf("tail_lines must be non-negative")
	}
	q := url.Values{"follow": {strconv.FormatBool(follow)}, "tail_lines": {strconv.Itoa(tail)}}
	if selection != "" {
		q.Set(key, selection)
	}
	if !follow {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	resp, err := c.request(ctx, http.MethodGet, path+"/logs?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !follow {
		_, err = io.Copy(w, resp.Body)
		return err
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("server did not return an SSE stream")
	}
	return readSSE(resp.Body, func(eventType string, data []byte) error {
		var event api.LogEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return err
		}
		if eventType == "error" {
			return fmt.Errorf("%s: %s", event.Pod, event.Line)
		}
		if selection == "" {
			_, err := fmt.Fprintf(w, "[%s] %s\n", event.Pod, event.Line)
			return err
		}
		_, err := fmt.Fprintln(w, event.Line)
		return err
	})
}
func (c *Client) Usage(ctx context.Context, group string) (out api.UsageSummary, err error) {
	err = c.json(ctx, http.MethodGet, "/usage"+groupQuery(group), nil, &out)
	return
}
