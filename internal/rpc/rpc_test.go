package rpc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type mockResolver struct {
	objects map[string]string
	types   map[string]string
}

func (m *mockResolver) QueryObjectJSON(_ context.Context, oid string) ([]byte, error) {
	return []byte(m.objects[oid]), nil
}

func (m *mockResolver) QueryTypeJSON(_ context.Context, tid string) ([]byte, error) {
	return []byte(m.types[tid]), nil
}

func TestUnwrapPrimitivesAndExtremes(t *testing.T) {
	raw := `{
		"results": [
			{"T": {"@type": "/gno.PrimitiveType", "value": "32"}},
			{"T": {"@type": "/gno.PrimitiveType", "value": "4"}, "N": "AQAAAAAAAAA="},
			{"T": {"@type": "/gno.PrimitiveType", "value": "16"}, "V": {"@type": "/gno.StringValue", "value": "tavern"}},
			{"T": {"@type": "/gno.PrimitiveType", "value": "1024"}, "N": "/////////38="},
			{"T": {"@type": "/gno.PrimitiveType", "value": "1024"}, "N": "AAAAAAAAAIA="},
			{"T": {"@type": "/gno.PrimitiveType", "value": "65536"}, "N": "//////////8="}
		]
	}`

	u := NewUnwrapper(nil)
	got, err := u.UnwrapEvalResponse(context.Background(), []byte(raw))
	if err != nil {
		t.Fatalf("UnwrapEvalResponse error: %v", err)
	}

	want := []any{
		int64(0),
		true,
		"tavern",
		"9223372036854775807",
		"-9223372036854775808",
		"18446744073709551615",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestUnwrapStructSliceAndObjectRef(t *testing.T) {
	resolver := &mockResolver{
		types: map[string]string{
			"gno.land/r/cask/directory.RealmEntry": `{
				"@type": "/gno.StructType",
				"Fields": [
					{"Name": "PkgPath", "Type": {"@type": "/gno.PrimitiveType", "value": "16"}},
					{"Name": "Verified", "Type": {"@type": "/gno.PrimitiveType", "value": "4"}}
				]
			}`,
		},
		objects: map[string]string{
			"oid:arr1": `{
				"@type": "/gno.ArrayValue",
				"List": [
					{
						"T": {"@type": "/gno.RefType", "ID": "gno.land/r/cask/directory.RealmEntry"},
						"V": {
							"@type": "/gno.StructValue",
							"Fields": [
								{"T": {"@type": "/gno.PrimitiveType", "value": "16"}, "V": {"@type": "/gno.StringValue", "value": "gno.land/r/alice/dice"}},
								{"T": {"@type": "/gno.PrimitiveType", "value": "4"}, "N": "AQAAAAAAAAA="}
							]
						}
					},
					{
						"T": {"@type": "/gno.RefType", "ID": "gno.land/r/cask/directory.RealmEntry"},
						"V": {
							"@type": "/gno.StructValue",
							"Fields": [
								{"T": {"@type": "/gno.PrimitiveType", "value": "16"}, "V": {"@type": "/gno.StringValue", "value": "gno.land/r/bob/swap"}},
								{"T": {"@type": "/gno.PrimitiveType", "value": "4"}}
							]
						}
					}
				]
			}`,
			"oid:loop": `{
				"@type": "/gno.HeapItemValue",
				"Value": {
					"T": {"@type": "/gno.PointerType"},
					"V": {"@type": "/gno.RefValue", "ObjectID": "oid:loop"}
				}
			}`,
		},
	}

	raw := `{
		"results": [
			{
				"T": {"@type": "/gno.SliceType"},
				"V": {
					"@type": "/gno.SliceValue",
					"Offset": 1,
					"Length": 1,
					"Base": {"@type": "/gno.RefValue", "ObjectID": "oid:arr1"}
				}
			},
			{
				"T": {"@type": "/gno.PointerType"},
				"V": {"@type": "/gno.RefValue", "ObjectID": "oid:loop"}
			}
		]
	}`

	u := NewUnwrapper(resolver)
	got, err := u.UnwrapEvalResponse(context.Background(), []byte(raw))
	if err != nil {
		t.Fatalf("UnwrapEvalResponse error: %v", err)
	}

	sliceGot, ok := got[0].([]any)
	if !ok || len(sliceGot) != 1 {
		t.Fatalf("expected 1-element slice, got %#v", got[0])
	}
	entry, _ := sliceGot[0].(map[string]any)
	if entry["PkgPath"] != "gno.land/r/bob/swap" || entry["Verified"] != false {
		t.Fatalf("unexpected decoded struct: %#v", entry)
	}

	cycleGot, _ := got[1].(map[string]any)
	if cycleGot["_cycle"] != true {
		t.Fatalf("expected cycle guard marker, got %#v", cycleGot)
	}
}

func TestFetchPackageFilesRPCAndGnowebFallback(t *testing.T) {
	rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req jsonRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		dataBytes, _ := base64.StdEncoding.DecodeString(req.Params["data"].(string))
		q := string(dataBytes)

		var out string
		switch q {
		case "gno.land/r/cask/directory":
			out = "directory.gno\ngnomod.toml"
		case "gno.land/r/cask/directory/directory.gno":
			out = "package directory\nfunc Count() int { return 1 }\n"
		case "gno.land/r/cask/directory/gnomod.toml":
			out = "module = \"gno.land/r/cask/directory\"\n"
		}
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"response": map[string]any{
					"ResponseBase": map[string]any{
						"Data": base64.StdEncoding.EncodeToString([]byte(out)),
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer rpcSrv.Close()

	c := NewClient(rpcSrv.URL, "")
	files, err := c.FetchPackageFiles(context.Background(), "gno.land/r/cask/directory")
	if err != nil {
		t.Fatalf("FetchPackageFiles rpc error: %v", err)
	}
	if !strings.Contains(files["directory.gno"], "func Count()") {
		t.Fatalf("unexpected directory.gno content: %#v", files)
	}

	// Test gnoweb fallback when RPC fails.
	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "file=realm.gno" {
			_, _ = w.Write([]byte("package demo\nfunc Ping() string { return \"pong\" }\n"))
			return
		}
		_, _ = w.Write([]byte(`<a href="/r/demo/ping$source&amp;file=realm.gno">realm.gno</a>`))
	}))
	defer webSrv.Close()

	cFallback := NewClient("http://127.0.0.1:1", webSrv.URL)
	webFiles, err := cFallback.FetchPackageFiles(context.Background(), "gno.land/r/demo/ping")
	if err != nil {
		t.Fatalf("gnoweb fallback error: %v", err)
	}
	if !strings.Contains(webFiles["realm.gno"], "func Ping()") {
		t.Fatalf("unexpected gnoweb fallback files: %#v", webFiles)
	}
}
