// Package server exposes Cask's source inspection, SDK generation and query
// operations to the browser playground.
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"cask/internal/codegen"
	"cask/internal/parser"
	"cask/internal/rpc"
)

type api struct {
	rpcURL, gnowebURL, indexerURL string
	webhookMu                     sync.RWMutex
	webhooks                      map[string]webhookSubscription
}

func ListenAndServe(addr, rpcURL, gnowebURL, indexerURL, webDir string) error {
	a := &api{rpcURL: rpcURL, gnowebURL: gnowebURL, indexerURL: indexerURL, webhooks: make(map[string]webhookSubscription)}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", a.health)
	mux.HandleFunc("/api/inspect", a.inspect)
	mux.HandleFunc("/api/generate", a.generate)
	mux.HandleFunc("/api/eval", a.evaluate)
	mux.HandleFunc("/api/render", a.render)
	mux.HandleFunc("/api/events", a.events)
	mux.HandleFunc("/api/webhook-test", a.webhookTest)
	mux.HandleFunc("/api/webhook-subscriptions", a.webhookSubscriptions)
	mux.Handle("/", http.FileServer(http.Dir(webDir)))
	s := &http.Server{Addr: addr, Handler: cors(mux), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("Cask API and playground listening at http://%s", addr)
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()
	go a.watchWebhooks(watchCtx)
	return s.ListenAndServe()
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Last-Event-ID")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	jsonOut(w, map[string]string{"status": "ok", "network": "onyx-1"})
}

type realmRequest struct {
	PkgPath   string `json:"pkgPath"`
	Expr      string `json:"expr"`
	Path      string `json:"path"`
	SDKImport string `json:"sdkImport"`
}

func (a *api) inspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		method(w)
		return
	}
	var in realmRequest
	if !decode(w, r, &in) {
		return
	}
	schema, err := a.load(r.Context(), in.PkgPath)
	if err != nil {
		fail(w, err)
		return
	}
	jsonOut(w, schema)
}
func (a *api) generate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		method(w)
		return
	}
	var in realmRequest
	if !decode(w, r, &in) {
		return
	}
	schema, err := a.load(r.Context(), in.PkgPath)
	if err != nil {
		fail(w, err)
		return
	}
	generated := codegen.Generate(schema, codegen.Options{SDKImportPath: in.SDKImport, GenerateHooks: true})
	jsonOut(w, map[string]any{"schema": schema, "clientTs": generated.ClientTS, "hooksTsx": generated.HooksTSX})
}
func (a *api) evaluate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		method(w)
		return
	}
	var in realmRequest
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Expr) == "" {
		http.Error(w, "expr is required", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	values, err := rpc.NewClient(a.rpcURL, a.gnowebURL).QueryEvalJSON(ctx, in.PkgPath, in.Expr)
	if err != nil {
		fail(w, err)
		return
	}
	jsonOut(w, map[string]any{"values": values})
}
func (a *api) render(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		method(w)
		return
	}
	var in realmRequest
	if !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out, err := rpc.NewClient(a.rpcURL, a.gnowebURL).QueryRender(ctx, in.PkgPath, in.Path)
	if err != nil {
		fail(w, err)
		return
	}
	jsonOut(w, map[string]string{"render": out})
}

type webhookRequest struct {
	URL   string         `json:"url"`
	Event map[string]any `json:"event"`
}

type webhookSubscriptionRequest struct {
	URL     string `json:"url"`
	PkgPath string `json:"pkgPath"`
	ID      string `json:"id"`
}

type webhookSubscription struct {
	ID      string
	URL     string
	PkgPath string
}

func validateWebhookURL(raw string) (*url.URL, error) {
	target, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || target.Scheme != "https" || target.User != nil || (target.Port() != "" && target.Port() != "443") {
		return nil, fmt.Errorf("use an HTTPS Discord or Slack incoming webhook URL")
	}
	switch target.Hostname() {
	case "discord.com":
		if !strings.HasPrefix(target.Path, "/api/webhooks/") {
			return nil, fmt.Errorf("invalid Discord webhook path")
		}
	case "hooks.slack.com":
		if !strings.HasPrefix(target.Path, "/services/") {
			return nil, fmt.Errorf("invalid Slack webhook path")
		}
	default:
		return nil, fmt.Errorf("use an HTTPS Discord or Slack incoming webhook URL")
	}
	return target, nil
}

func (a *api) webhookSubscriptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		method(w)
		return
	}
	var in webhookSubscriptionRequest
	if !decode(w, r, &in) {
		return
	}
	if r.Method == http.MethodDelete {
		a.webhookMu.Lock()
		delete(a.webhooks, in.ID)
		a.webhookMu.Unlock()
		jsonOut(w, map[string]string{"status": "stopped"})
		return
	}
	if !strings.HasPrefix(in.PkgPath, "gno.land/r/") || strings.ContainsAny(in.PkgPath, " \t\r\n") {
		http.Error(w, "pkgPath must be a deployed gno.land/r/ realm path", http.StatusBadRequest)
		return
	}
	target, err := validateWebhookURL(in.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var token [18]byte
	if _, err := rand.Read(token[:]); err != nil {
		fail(w, err)
		return
	}
	id := base64.RawURLEncoding.EncodeToString(token[:])
	sub := webhookSubscription{ID: id, URL: target.String(), PkgPath: in.PkgPath}
	a.webhookMu.Lock()
	a.webhooks[id] = sub
	a.webhookMu.Unlock()
	jsonOut(w, map[string]string{"id": id, "status": "listening", "pkgPath": sub.PkgPath})
}

// webhookTest sends one user-requested sample event to a Discord or Slack
// incoming webhook. Restricting hosts prevents this local helper becoming an SSRF proxy.
func (a *api) webhookTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		method(w)
		return
	}
	var in webhookRequest
	if !decode(w, r, &in) {
		return
	}
	target, err := validateWebhookURL(in.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if in.Event == nil {
		in.Event = map[string]any{"type": "CaskTest", "pkgPath": "gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory", "attrs": map[string]string{"message": "Cask webhook test"}}
	}
	if err := postWebhook(r.Context(), target.String(), in.Event); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	jsonOut(w, map[string]string{"status": "sent"})
}

func (a *api) webhookSnapshot() []webhookSubscription {
	a.webhookMu.RLock()
	defer a.webhookMu.RUnlock()
	result := make([]webhookSubscription, 0, len(a.webhooks))
	for _, sub := range a.webhooks {
		result = append(result, sub)
	}
	return result
}

// watchWebhooks polls indexed transactions while at least one subscription is
// active. The first poll establishes a baseline so subscribing never replays
// old events. Subscriptions are intentionally memory-only for this local tool.
func (a *api) watchWebhooks(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	seen := make(map[string]bool)
	initialized := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if len(a.webhookSnapshot()) == 0 {
			initialized = false
			seen = make(map[string]bool)
			continue
		}
		queryCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		events, err := a.indexedEvents(queryCtx, "", 30)
		cancel()
		if err != nil {
			log.Printf("Cask webhook watcher: tx-indexer query failed: %v", err)
			continue
		}
		if !initialized {
			for _, ev := range events {
				seen[ev.ID] = true
			}
			initialized = true
			continue
		}
		for _, ev := range events {
			if ev.ID == "" || seen[ev.ID] {
				continue
			}
			seen[ev.ID] = true
			for _, sub := range a.webhookSnapshot() {
				if ev.PkgPath != sub.PkgPath {
					continue
				}
				payload := map[string]any{"type": ev.Type, "pkgPath": ev.PkgPath, "blockHeight": ev.BlockHeight, "txHash": ev.TxHash, "attrs": ev.Attrs}
				if err := postWebhook(ctx, sub.URL, payload); err != nil {
					log.Printf("Cask webhook delivery failed for %s event %s: %v", sub.PkgPath, ev.ID, err)
				}
			}
		}
		if len(seen) > 4096 {
			ids := make([]string, 0, len(seen))
			for id := range seen {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids[:len(ids)-2048] {
				delete(seen, id)
			}
		}
	}
}

func postWebhook(parent context.Context, target string, event any) error {
	encoded, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	message := "Cask · Gno event\n" + string(encoded)
	if len(message) > 1800 {
		message = message[:1797] + "..."
	}
	payload := map[string]string{"content": message, "text": message}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode webhook message: %w", err)
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	webhookClient := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webhookClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
func (a *api) load(ctx context.Context, pkgPath string) (*parser.RealmSchema, error) {
	if strings.TrimSpace(pkgPath) == "" {
		return nil, fmt.Errorf("pkgPath is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	files, err := rpc.NewClient(a.rpcURL, a.gnowebURL).FetchPackageFiles(ctx, pkgPath)
	if err != nil {
		return nil, err
	}
	return parser.ParseFiles(pkgPath, files)
}

// events polls the configured transaction indexer and streams newly seen events.
func (a *api) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		method(w)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	pkg := r.URL.Query().Get("pkg")
	seen := map[string]bool{}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		events, err := a.indexedEvents(ctx, pkg, 30)
		cancel()
		if err == nil {
			for _, ev := range events {
				if seen[ev.ID] {
					continue
				}
				seen[ev.ID] = true
				b, _ := json.Marshal(ev)
				fmt.Fprintf(w, "id: %s\ndata: %s\n\n", ev.ID, b)
				flusher.Flush()
			}
		}
		fmt.Fprint(w, ": keepalive\n\n")
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

// indexedEvents queries the Gno tx-indexer. Public RPC nodes don't expose
// tx_search; event history is available through the network's GraphQL indexer.
func (a *api) indexedEvents(ctx context.Context, pkg string, limit int) ([]streamEvent, error) {
	if limit < 1 || limit > 100 {
		limit = 30
	}
	query := fmt.Sprintf(`query CaskRecentEvents {
		getTransactions(where: { success: { eq: true } }, order: { heightAndIndex: DESC }, limit: %d) {
			hash
			block_height
			response {
				events {
					... on GnoEvent { type pkg_path attrs { key value } }
				}
			}
		}
	}`, limit)
	body, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.indexerURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 8 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("indexer HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(responseBody)))
	}
	var result struct {
		Data struct {
			GetTransactions []struct {
				Hash        string `json:"hash"`
				BlockHeight int64  `json:"block_height"`
				Response    struct {
					Events []struct {
						Type    string `json:"type"`
						PkgPath string `json:"pkg_path"`
						Attrs   []struct {
							Key   string `json:"key"`
							Value string `json:"value"`
						} `json:"attrs"`
					} `json:"events"`
				} `json:"response"`
			} `json:"getTransactions"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(responseBody, &result); err != nil {
		return nil, fmt.Errorf("decode indexer response: %w", err)
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("indexer GraphQL: %s", result.Errors[0].Message)
	}
	var events []streamEvent
	for _, tx := range result.Data.GetTransactions {
		for i, indexed := range tx.Response.Events {
			attrs := make(map[string]string, len(indexed.Attrs))
			for _, attr := range indexed.Attrs {
				attrs[attr.Key] = attr.Value
			}
			path := attrs["pkgPath"]
			if path == "" {
				path = attrs["pkg_path"]
			}
			if path == "" {
				path = indexed.PkgPath
			}
			if indexed.Type == "" || (pkg != "" && path != pkg) {
				continue
			}
			events = append(events, streamEvent{
				ID: fmt.Sprintf("%s-%d", tx.Hash, i), Type: indexed.Type, PkgPath: path,
				BlockHeight: tx.BlockHeight, TxHash: tx.Hash, Attrs: attrs,
			})
		}
	}
	return events, nil
}

type streamEvent struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"`
	PkgPath     string            `json:"pkgPath"`
	BlockHeight int64             `json:"blockHeight,omitempty"`
	TxHash      string            `json:"txHash,omitempty"`
	Attrs       map[string]string `json:"attrs"`
}

func decodeEvents(raw json.RawMessage, pkg string) []streamEvent {
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return nil
	}
	result, _ := root["txs"].([]any)
	out := []streamEvent{}
	for _, item := range result {
		tx, _ := item.(map[string]any)
		hash, _ := tx["hash"].(string)
		height := int64(0)
		if n, ok := tx["height"].(float64); ok {
			height = int64(n)
		}
		res, _ := tx["tx_result"].(map[string]any)
		events, _ := res["events"].([]any)
		for i, item := range events {
			rawEv, _ := item.(map[string]any)
			typ, _ := rawEv["type"].(string)
			attrs := map[string]string{}
			pairs, _ := rawEv["attributes"].([]any)
			for _, pair := range pairs {
				p, _ := pair.(map[string]any)
				k, _ := p["key"].(string)
				v, _ := p["value"].(string)
				attrs[k] = v
			}
			path := attrs["pkg_path"]
			if path == "" {
				path = attrs["pkgPath"]
			}
			if path == "" {
				path, _ = rawEv["pkg_path"].(string)
			}
			if path == "" {
				path, _ = rawEv["pkgPath"].(string)
			}
			if pkg != "" && path != pkg {
				continue
			}
			id := fmt.Sprintf("%s-%d", hash, i)
			out = append(out, streamEvent{ID: id, Type: typ, PkgPath: path, BlockHeight: height, TxHash: hash, Attrs: attrs})
		}
	}
	return out
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), 400)
		return false
	}
	return true
}
func jsonOut(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, err error) { http.Error(w, err.Error(), 502) }
func method(w http.ResponseWriter)          { http.Error(w, "method not allowed", 405) }
