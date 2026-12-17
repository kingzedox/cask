package rpc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultOnyxRPC     = "https://rpc.onyx.testnets.gno.land"
	DefaultOnyxGnoweb  = "https://onyx.testnets.gno.land"
	DefaultOnyxIndexer = "https://indexer.onyx.testnets.gno.land/graphql/query"
	DefaultLocalRPC    = "http://127.0.0.1:26657"
	DefaultLocalWeb    = "http://127.0.0.1:8888"
)

// VMError represents a structured Gno VM or ABCI query error.
type VMError struct {
	Code    int    `json:"code,omitempty"`
	Message string `json:"message"`
	Log     string `json:"log,omitempty"`
	Path    string `json:"path,omitempty"`
}

func (e *VMError) Error() string {
	if e.Log != "" {
		return fmt.Sprintf("vm error (%s): %s | %s", e.Path, e.Message, e.Log)
	}
	return fmt.Sprintf("vm error (%s): %s", e.Path, e.Message)
}

// Client communicates with a Gno.land Tendermint2 RPC node and optional gnoweb fallback.
type Client struct {
	RPCEndpoints []string
	GnowebURL    string
	HTTP         *http.Client
}

// NewClient creates an RPC client with an optional fallback list and gnoweb URL.
func NewClient(rpcURL, gnowebURL string) *Client {
	var endpoints []string
	if strings.TrimSpace(rpcURL) != "" {
		for _, part := range strings.Split(rpcURL, ",") {
			p := strings.TrimRight(strings.TrimSpace(part), "/")
			if p != "" {
				endpoints = append(endpoints, p)
			}
		}
	}
	if len(endpoints) == 0 {
		endpoints = []string{DefaultOnyxRPC}
	}
	if strings.TrimSpace(gnowebURL) == "" {
		gnowebURL = DefaultOnyxGnoweb
	}
	return &Client{
		RPCEndpoints: endpoints,
		GnowebURL:    strings.TrimRight(gnowebURL, "/"),
		HTTP: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

type jsonRPCRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      int            `json:"id"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Error   *rpcErrorObj    `json:"error,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
}

type rpcErrorObj struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

type abciQueryEnvelope struct {
	Response struct {
		ResponseBase struct {
			Error any    `json:"Error"`
			Data  string `json:"Data"`
			Log   string `json:"Log"`
			Info  string `json:"Info"`
		} `json:"ResponseBase"`
		// Fallback fields if node returns flat Tendermint response.
		Code  int    `json:"code"`
		Log   string `json:"log"`
		Value string `json:"value"`
	} `json:"response"`
}

// ABCIQuery executes an abci_query across configured RPC endpoints and returns decoded response bytes.
func (c *Client) ABCIQuery(ctx context.Context, path, data string) ([]byte, error) {
	reqBody := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "abci_query",
		Params: map[string]any{
			"path": path,
			"data": base64.StdEncoding.EncodeToString([]byte(data)),
		},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, endpoint := range c.RPCEndpoints {
		raw, err := c.postRPC(ctx, endpoint, payload)
		if err != nil {
			lastErr = err
			continue
		}

		var env abciQueryEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			lastErr = fmt.Errorf("decode abci_query envelope from %s: %w", endpoint, err)
			continue
		}

		rb := env.Response.ResponseBase
		if rb.Error != nil {
			return nil, &VMError{
				Path:    path,
				Message: fmt.Sprintf("%v", rb.Error),
				Log:     rb.Log,
			}
		}
		if env.Response.Code != 0 {
			return nil, &VMError{
				Code:    env.Response.Code,
				Path:    path,
				Message: "abci query failed",
				Log:     env.Response.Log,
			}
		}

		b64 := rb.Data
		if b64 == "" {
			b64 = env.Response.Value
		}
		if b64 == "" {
			return nil, nil
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("base64 decode abci_query data: %w", err)
		}
		return decoded, nil
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("no RPC endpoints configured")
}

func (c *Client) postRPC(ctx context.Context, endpoint string, payload []byte) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rpc request to %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("read rpc response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rpc %s HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rpcResp jsonRPCResponse
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		return nil, fmt.Errorf("decode rpc json: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("rpc error %d: %s (%s)", rpcResp.Error.Code, rpcResp.Error.Message, rpcResp.Error.Data)
	}
	return rpcResp.Result, nil
}

// FetchPackageFiles lists and fetches all source files for pkgPath via vm/qfile,
// falling back to gnoweb $source if RPC endpoints are unreachable.
func (c *Client) FetchPackageFiles(ctx context.Context, pkgPath string) (map[string]string, error) {
	pkgPath = normalizePkgPath(pkgPath)
	if pkgPath == "" {
		return nil, errors.New("pkgPath cannot be empty")
	}

	files, rpcErr := c.fetchFilesViaRPC(ctx, pkgPath)
	if rpcErr == nil && len(files) > 0 {
		return files, nil
	}

	if c.GnowebURL != "" {
		webFiles, webErr := c.fetchFilesViaGnoweb(ctx, pkgPath)
		if webErr == nil && len(webFiles) > 0 {
			return webFiles, nil
		}
		if rpcErr != nil {
			return nil, fmt.Errorf("rpc failed (%v) and gnoweb fallback failed (%w)", rpcErr, webErr)
		}
		return nil, webErr
	}

	if rpcErr != nil {
		return nil, rpcErr
	}
	return nil, fmt.Errorf("no files found for %s", pkgPath)
}

func (c *Client) fetchFilesViaRPC(ctx context.Context, pkgPath string) (map[string]string, error) {
	rawList, err := c.ABCIQuery(ctx, "vm/qfile", pkgPath)
	if err != nil {
		return nil, err
	}
	names := splitLines(string(rawList))
	if len(names) == 0 {
		return nil, fmt.Errorf("empty file list for %s", pkgPath)
	}

	out := make(map[string]string, len(names))
	for _, name := range names {
		if !strings.HasSuffix(name, ".gno") && name != "gnomod.toml" && name != "gno.mod" {
			continue
		}
		content, err := c.ABCIQuery(ctx, "vm/qfile", pkgPath+"/"+name)
		if err != nil {
			return nil, fmt.Errorf("fetch %s/%s: %w", pkgPath, name, err)
		}
		out[name] = string(content)
	}
	return out, nil
}

var sourceLinkRe = regexp.MustCompile(`href="[^"]*\$source&amp;file=([^"&]+)"|href="[^"]*\$source\?file=([^"&]+)"|file=([A-Za-z0-9_.-]+\.gno)`)

func (c *Client) fetchFilesViaGnoweb(ctx context.Context, pkgPath string) (map[string]string, error) {
	rel := strings.TrimPrefix(pkgPath, "gno.land")
	sourceURL := c.GnowebURL + rel + "$source"
	body, err := c.getText(ctx, sourceURL)
	if err != nil {
		return nil, err
	}

	// Collect candidate .gno file names from gnoweb $source listing.
	seen := make(map[string]struct{})
	for _, m := range sourceLinkRe.FindAllStringSubmatch(body, -1) {
		for _, g := range m[1:] {
			if g != "" {
				unescaped, err := url.QueryUnescape(g)
				if err == nil {
					g = unescaped
				}
				if strings.HasSuffix(g, ".gno") {
					seen[g] = struct{}{}
				}
			}
		}
	}

	out := make(map[string]string)
	if len(seen) == 0 {
		// Some gnoweb versions return raw source directly on $source when single file.
		if strings.Contains(body, "package ") && !strings.Contains(body, "<html") {
			out["realm.gno"] = body
			return out, nil
		}
		return nil, fmt.Errorf("no .gno files discovered at %s", sourceURL)
	}

	for name := range seen {
		candidates := []string{
			fmt.Sprintf("%s%s$source?file=%s", c.GnowebURL, rel, url.QueryEscape(name)),
			fmt.Sprintf("%s%s$source&file=%s", c.GnowebURL, rel, url.QueryEscape(name)),
		}
		for _, fileURL := range candidates {
			src, err := c.getText(ctx, fileURL)
			if err != nil {
				continue
			}
			trimmed := strings.TrimSpace(src)
			if strings.HasPrefix(trimmed, "<") {
				continue
			}
			out[name] = src
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("failed to download raw .gno files from %s", sourceURL)
	}
	return out, nil
}

func (c *Client) getText(ctx context.Context, targetURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GET %s HTTP %d", targetURL, resp.StatusCode)
	}
	return string(b), nil
}

// QueryEvalJSON calls vm/qeval_json and unwraps the Amino JSON results into clean Go/JSON values.
func (c *Client) QueryEvalJSON(ctx context.Context, pkgPath, expr string) ([]any, error) {
	pkgPath = normalizePkgPath(pkgPath)
	raw, err := c.ABCIQuery(ctx, "vm/qeval_json", pkgPath+"."+expr)
	if err != nil {
		return nil, err
	}
	u := NewUnwrapper(c)
	return u.UnwrapEvalResponse(ctx, raw)
}

// QueryObjectJSON fetches an Amino JSON object from vm/qobject_json.
func (c *Client) QueryObjectJSON(ctx context.Context, objectID string) ([]byte, error) {
	return c.ABCIQuery(ctx, "vm/qobject_json", objectID)
}

// QueryTypeJSON fetches an Amino JSON type descriptor from vm/qtype_json.
func (c *Client) QueryTypeJSON(ctx context.Context, typeID string) ([]byte, error) {
	return c.ABCIQuery(ctx, "vm/qtype_json", typeID)
}

// QueryRender calls vm/qrender for a realm path and sub-path.
func (c *Client) QueryRender(ctx context.Context, pkgPath, subPath string) (string, error) {
	pkgPath = normalizePkgPath(pkgPath)
	data := pkgPath + ":" + strings.TrimPrefix(subPath, ":")
	raw, err := c.ABCIQuery(ctx, "vm/qrender", data)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// TxSearch returns recent transaction results matching a Tendermint event query.
// It is used by the SSE bridge to relay committed Gno events to browser clients.
func (c *Client) TxSearch(ctx context.Context, query string, page, perPage int) (json.RawMessage, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 || perPage > 100 {
		perPage = 50
	}
	values := url.Values{}
	values.Set("query", query)
	values.Set("prove", "false")
	values.Set("page", fmt.Sprint(page))
	values.Set("per_page", fmt.Sprint(perPage))
	values.Set("order_by", "desc")
	var lastErr error
	for _, endpoint := range c.RPCEndpoints {
		raw, err := c.getRPC(ctx, endpoint+"/tx_search?"+values.Encode())
		if err == nil {
			return raw, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (c *Client) getRPC(ctx context.Context, target string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rpc HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var envelope jsonRPCResponse
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	if envelope.Error != nil {
		return nil, fmt.Errorf("rpc error %d: %s", envelope.Error.Code, envelope.Error.Message)
	}
	return envelope.Result, nil
}

func normalizePkgPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, "https://")
	p = strings.TrimPrefix(p, "http://")
	if idx := strings.Index(p, "/r/"); idx > 0 && !strings.HasPrefix(p, "gno.land/") {
		p = "gno.land" + p[idx:]
	}
	return strings.TrimSuffix(p, "/")
}

func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}
