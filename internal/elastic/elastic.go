// Package elastic is a read-only (GET-only) Elasticsearch client.
package elastic

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxBody caps the response body we are willing to read.
const maxBody = 5 << 20

// Response is a raw Elasticsearch response.
type Response struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// Client is a GET-only Elasticsearch client.
type Client struct {
	base     *url.URL
	http     *http.Client
	apiKey   string
	username string
	password string
	hasBasic bool
}

// Options configures the Elasticsearch client.
type Options struct {
	APIKey             string
	InsecureSkipVerify bool
}

// New builds a client with only an optional API key.
func New(rawURL, apiKey string) (*Client, error) {
	return NewWithOptions(rawURL, Options{APIKey: apiKey})
}

// NewWithOptions builds a client for rawURL. Basic-auth userinfo in the URL is
// copied into the client and stripped from the stored URL. A non-empty API key
// is sent as an ApiKey Authorization header and takes precedence over userinfo.
func NewWithOptions(rawURL string, opts Options) (*Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		// Do not wrap err: url.Error includes the raw URL, possibly with a password.
		return nil, fmt.Errorf("parse elasticsearch URL: invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("elasticsearch URL must be http or https")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("elasticsearch URL must include a host")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if opts.InsecureSkipVerify {
		// Explicit per-connection opt-in, surfaced in the UI as a warning.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	}
	c := &Client{
		base:   u,
		apiKey: opts.APIKey,
		http: &http.Client{
			Timeout:   15 * time.Second,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	if u.User != nil {
		c.username = u.User.Username()
		c.password, c.hasBasic = u.User.Password()
		u.User = nil
	}
	return c, nil
}

// Ping checks that the cluster is reachable.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.do(ctx, "/", nil)
	return err
}

// Indices lists indices in JSON form.
func (c *Client) Indices(ctx context.Context) (*Response, error) {
	return c.do(ctx, "/_cat/indices?format=json", nil)
}

// Mapping fetches the mapping for index.
func (c *Client) Mapping(ctx context.Context, index string) (*Response, error) {
	return c.do(ctx, "/"+url.PathEscape(index)+"/_mapping", nil)
}

// Count fetches the document count for index.
func (c *Client) Count(ctx context.Context, index string) (*Response, error) {
	return c.do(ctx, "/"+url.PathEscape(index)+"/_count", nil)
}

// Search runs a search against index with the given JSON body.
func (c *Client) Search(ctx context.Context, index string, body []byte) (*Response, error) {
	return c.do(ctx, "/"+url.PathEscape(index)+"/_search", body)
}

// GetDoc fetches a single document by index and id.
func (c *Client) GetDoc(ctx context.Context, index, id string) (*Response, error) {
	return c.do(ctx, "/"+url.PathEscape(index)+"/_doc/"+url.PathEscape(id), nil)
}

// do issues a GET for a path relative to the base URL.
func (c *Client) do(ctx context.Context, path string, body []byte) (*Response, error) {
	if strings.Contains(path, "://") || !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("invalid elasticsearch path %q", path)
	}
	rel, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse elasticsearch path: %w", err)
	}
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/") + rel.Path
	u.RawPath = strings.TrimSuffix(c.base.EscapedPath(), "/") + rel.EscapedPath()
	u.RawQuery = rel.RawQuery

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("build elasticsearch request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case c.apiKey != "":
		req.Header.Set("Authorization", "ApiKey "+c.apiKey)
	case c.hasBasic:
		req.SetBasicAuth(c.username, c.password)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: read response: %w", path, err)
	}
	if len(data) > maxBody {
		return nil, fmt.Errorf("GET %s: response exceeds %d bytes", path, maxBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("GET %s: status %d", path, resp.StatusCode)
	}
	return &Response{Status: resp.StatusCode, Body: data}, nil
}
