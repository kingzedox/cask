// Package server exposes Cask's source inspection, SDK generation and query
// operations to the browser playground.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cask/internal/codegen"
	"cask/internal/parser"
	"cask/internal/rpc"
)

type api struct{ rpcURL, gnowebURL string }

func ListenAndServe(addr, rpcURL, gnowebURL, webDir string) error {
	a := &api{rpcURL: rpcURL, gnowebURL: gnowebURL}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", a.health)
	mux.HandleFunc("/api/inspect", a.inspect)
	mux.HandleFunc("/api/generate", a.generate)
	mux.HandleFunc("/api/eval", a.evaluate)
	mux.HandleFunc("/api/render", a.render)
	mux.HandleFunc("/api/events", a.events)
	mux.HandleFunc("/api/webhook-test", a.webhookTest)
	mux.Handle("/", http.FileServer(http.Dir(webDir)))
	s := &http.Server{Addr: addr, Handler: cors(mux), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("Cask API and playground listening at http://localhost%s", addr)
	return s.ListenAndServe()
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Last-Event-ID")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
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
	target, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || target.Scheme != "https" || target.User != nil || (target.Port() != "" && target.Port() != "443") || (target.Hostname() != "discord.com" && target.Hostname() != "hooks.slack.com") {
		http.Error(w, "Use an HTTPS Discord or Slack incoming webhook URL", 400)
		return
	}
	if target.Hostname() == "discord.com" && !strings.HasPrefix(target.Path, "/api/webhooks/") {
		http.Error(w, "Invalid Discord webhook path", 400)
		return
	}
	if target.Hostname() == "hooks.slack.com" && !strings.HasPrefix(target.Path, "/services/") {
		http.Error(w, "Invalid Slack webhook path", 400)
		return
	}
	if in.Event == nil {
		in.Event = map[string]any{"type": "CaskTest", "pkgPath": "gno.land/r/g1swuw7xfwszygn9xzexht8ztvglgjqesgjdp2g0/directory", "attrs": map[string]string{"message": "Cask webhook test"}}
	}
	encoded, _ := json.Marshal(in.Event)
	payload := map[string]any{"content": "Cask event: " + string(encoded), "text": "Cask event: " + string(encoded)}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		fail(w, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	webhookClient := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webhookClient.Do(req)
	if err != nil {
		fail(w, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		http.Error(w, fmt.Sprintf("webhook returned HTTP %d", resp.StatusCode), 502)
		return
	}
	jsonOut(w, map[string]string{"status": "sent"})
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

// events polls the node's indexed transaction search and forwards newly seen
// event records. It needs a node with tx indexing enabled.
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
	client := rpc.NewClient(a.rpcURL, a.gnowebURL)
	seen := map[string]bool{}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		raw, err := client.TxSearch(ctx, "tm.event = 'Tx'", 1, 30)
		cancel()
		if err == nil {
			for _, ev := range decodeEvents(raw, pkg) {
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
