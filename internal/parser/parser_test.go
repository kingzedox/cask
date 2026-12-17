package parser

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDirectoryRealm(t *testing.T) {
	dirPath := filepath.Join("..", "..", "gno", "r", "cask", "directory", "directory.gno")
	src, err := os.ReadFile(dirPath)
	if err != nil {
		t.Fatalf("read directory.gno: %v", err)
	}

	schema, err := ParseFiles("gno.land/r/cask/directory", map[string]string{
		"directory.gno":      string(src),
		"directory_test.gno": "package directory\nfunc TestIgnoreMe() {}\n",
	})
	if err != nil {
		t.Fatalf("ParseFiles error: %v", err)
	}

	if schema.PackageName != "directory" {
		t.Fatalf("PackageName = %q, want directory", schema.PackageName)
	}
	if !schema.HasRender {
		t.Fatal("expected HasRender = true")
	}

	// Verify RealmEntry struct extracted with proper TS field types.
	if len(schema.Structs) != 1 || schema.Structs[0].Name != "RealmEntry" {
		t.Fatalf("unexpected structs: %+v", schema.Structs)
	}
	var updatedHeightTS string
	for _, f := range schema.Structs[0].Fields {
		if f.Name == "UpdatedAtHeight" {
			updatedHeightTS = f.TSType
		}
	}
	if updatedHeightTS != "string" {
		t.Fatalf("UpdatedAtHeight TSType = %q, want string (int64 safety)", updatedHeightTS)
	}

	// Verify Register has cur realm stripped and KindWrite assigned.
	fnMap := make(map[string]FuncDef)
	for _, fn := range schema.Functions {
		fnMap[fn.Name] = fn
	}

	if _, hasTest := fnMap["TestIgnoreMe"]; hasTest {
		t.Fatal("test file function should have been ignored")
	}
	if _, hasInit := fnMap["init"]; hasInit {
		t.Fatal("init function should not be exported")
	}

	reg, ok := fnMap["Register"]
	if !ok || reg.Kind != KindWrite {
		t.Fatalf("expected Register to be KindWrite, got %+v", reg)
	}
	if len(reg.Params) != 6 || reg.Params[0].Name != "pkgPath" {
		t.Fatalf("expected cur realm stripped from Register params, got %+v", reg.Params)
	}

	listFn, ok := fnMap["List"]
	if !ok || listFn.Kind != KindRead {
		t.Fatalf("expected List to be KindRead, got %+v", listFn)
	}
	if len(listFn.Returns) != 1 || listFn.Returns[0].TSType != "RealmEntry[]" {
		t.Fatalf("List returns = %+v, want RealmEntry[]", listFn.Returns)
	}

	renderFn, ok := fnMap["Render"]
	if !ok || renderFn.Kind != KindRender {
		t.Fatalf("expected Render to be KindRender, got %+v", renderFn)
	}

	// Verify typed events extracted from both wire.Emit and wire.Event.
	evMap := make(map[string]EventDef)
	for _, ev := range schema.Events {
		evMap[ev.Name] = ev
	}
	if _, ok := evMap["RealmRegistered"]; !ok {
		t.Fatalf("missing RealmRegistered event in %+v", schema.Events)
	}
	if ev, ok := evMap["RealmVerified"]; !ok || len(ev.Fields) != 3 {
		t.Fatalf("unexpected RealmVerified event: %+v", ev)
	}
}

func TestParseChainEmitAndCrossing(t *testing.T) {
	src := `package demo

import "chain"

type Bid struct {
	Bidder address
	Amount uint64
}

func PlaceBid(amount uint64) {
	crossing()
	chain.Emit("BidPlaced", "amount", "100")
}
`
	schema, err := ParseFiles("gno.land/r/demo/auction", map[string]string{"auction.gno": src})
	if err != nil {
		t.Fatalf("ParseFiles error: %v", err)
	}
	if len(schema.Functions) != 1 || schema.Functions[0].Kind != KindWrite {
		t.Fatalf("expected crossing() function to be KindWrite, got %+v", schema.Functions)
	}
	if len(schema.Events) != 1 || schema.Events[0].Name != "BidPlaced" || schema.Events[0].Source != "chain" {
		t.Fatalf("expected chain.Emit event, got %+v", schema.Events)
	}
}
