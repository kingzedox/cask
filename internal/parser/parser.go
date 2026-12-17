package parser

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

// ParseFiles parses a map of filename -> source code for a Gno package/realm
// and returns its extracted RealmSchema.
func ParseFiles(pkgPath string, files map[string]string) (*RealmSchema, error) {
	fset := token.NewFileSet()
	var parsedFiles []*ast.File
	pkgName := ""

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		if !strings.HasSuffix(name, ".gno") {
			continue
		}
		if strings.HasSuffix(name, "_test.gno") || strings.HasSuffix(name, "_filetest.gno") {
			continue
		}
		af, err := parser.ParseFile(fset, name, files[name], parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		if pkgName == "" && af.Name != nil {
			pkgName = af.Name.Name
		}
		parsedFiles = append(parsedFiles, af)
	}

	if len(parsedFiles) == 0 {
		return nil, fmt.Errorf("no non-test .gno files found for %s", pkgPath)
	}

	schema := &RealmSchema{
		PkgPath:     pkgPath,
		PackageName: pkgName,
		Structs:     []StructDef{},
		Functions:   []FuncDef{},
		Events:      []EventDef{},
	}

	// Collect declared struct names first so type mapper preserves local type references.
	knownStructs := make(map[string]bool)
	for _, af := range parsedFiles {
		for _, decl := range af.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !ts.Name.IsExported() {
					continue
				}
				if _, isStruct := ts.Type.(*ast.StructType); isStruct {
					knownStructs[ts.Name.Name] = true
				}
			}
		}
	}

	eventMap := make(map[string]*EventDef)

	for _, af := range parsedFiles {
		for _, decl := range af.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok == token.TYPE {
					extractStructs(fset, d, knownStructs, schema)
				}
			case *ast.FuncDecl:
				if d.Recv != nil || d.Name == nil || !d.Name.IsExported() || d.Name.Name == "init" {
					continue
				}
				fnDef := extractFunc(fset, d, knownStructs, eventMap)
				if fnDef.Kind == KindRender {
					schema.HasRender = true
				}
				schema.Functions = append(schema.Functions, fnDef)
			}
		}
	}

	// Sort events deterministically by name.
	evNames := make([]string, 0, len(eventMap))
	for k := range eventMap {
		evNames = append(evNames, k)
	}
	sort.Strings(evNames)
	for _, k := range evNames {
		schema.Events = append(schema.Events, *eventMap[k])
	}

	return schema, nil
}

func extractStructs(fset *token.FileSet, gd *ast.GenDecl, known map[string]bool, schema *RealmSchema) {
	groupDoc := cleanDoc(gd.Doc)
	for _, spec := range gd.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok || !ts.Name.IsExported() {
			continue
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			continue
		}

		doc := cleanDoc(ts.Doc)
		if doc == "" {
			doc = groupDoc
		}

		sd := StructDef{
			Name:   ts.Name.Name,
			Doc:    doc,
			Fields: []FieldDef{},
		}
		if st.Fields != nil {
			for _, f := range st.Fields.List {
				gnoT := exprString(fset, f.Type)
				tsT := MapGnoTypeToTS(gnoT, known)
				if len(f.Names) == 0 {
					// Embedded field.
					name := gnoT
					if idx := strings.LastIndex(name, "."); idx >= 0 {
						name = name[idx+1:]
					}
					sd.Fields = append(sd.Fields, FieldDef{
						Name:    strings.TrimPrefix(name, "*"),
						GnoType: gnoT,
						TSType:  tsT,
					})
					continue
				}
				for _, n := range f.Names {
					sd.Fields = append(sd.Fields, FieldDef{
						Name:    n.Name,
						GnoType: gnoT,
						TSType:  tsT,
					})
				}
			}
		}
		schema.Structs = append(schema.Structs, sd)
	}
}

func extractFunc(fset *token.FileSet, fn *ast.FuncDecl, known map[string]bool, eventMap map[string]*EventDef) FuncDef {
	params := flattenFieldList(fset, fn.Type.Params, known, "arg")
	returns := flattenFieldList(fset, fn.Type.Results, known, "res")

	isMutating := false
	if len(params) > 0 && params[0].GnoType == "realm" {
		isMutating = true
		params = params[1:]
	} else if fn.Body != nil && hasCrossingCall(fn.Body) {
		isMutating = true
	}

	kind := KindHelper
	switch {
	case fn.Name.Name == "Render" && !isMutating && len(params) == 1 && params[0].GnoType == "string" && len(returns) == 1 && returns[0].GnoType == "string":
		kind = KindRender
	case isMutating:
		kind = KindWrite
	case len(returns) > 0:
		kind = KindRead
	}

	emitted := []string{}
	if fn.Body != nil {
		emitted = extractEventsFromBody(fn.Body, eventMap)
	}

	return FuncDef{
		Name:    fn.Name.Name,
		Kind:    kind,
		Doc:     cleanDoc(fn.Doc),
		Params:  params,
		Returns: returns,
		Emits:   emitted,
	}
}

func flattenFieldList(fset *token.FileSet, fl *ast.FieldList, known map[string]bool, fallbackPrefix string) []ParamDef {
	if fl == nil || len(fl.List) == 0 {
		return []ParamDef{}
	}
	out := []ParamDef{}
	anonIdx := 0
	for _, f := range fl.List {
		gnoT := exprString(fset, f.Type)
		tsT := MapGnoTypeToTS(gnoT, known)
		if len(f.Names) == 0 {
			out = append(out, ParamDef{
				Name:    fmt.Sprintf("%s%d", fallbackPrefix, anonIdx),
				GnoType: gnoT,
				TSType:  tsT,
			})
			anonIdx++
			continue
		}
		for _, n := range f.Names {
			name := n.Name
			if name == "_" {
				name = fmt.Sprintf("%s%d", fallbackPrefix, anonIdx)
			}
			out = append(out, ParamDef{
				Name:    name,
				GnoType: gnoT,
				TSType:  tsT,
			})
			anonIdx++
		}
	}
	return out
}

func hasCrossingCall(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "crossing" {
			found = true
			return false
		}
		return true
	})
	return found
}

func extractEventsFromBody(body *ast.BlockStmt, eventMap map[string]*EventDef) []string {
	seenInFn := make(map[string]bool)
	var list []string

	addEv := func(ev *EventDef) {
		if ev == nil || ev.Name == "" {
			return
		}
		if !seenInFn[ev.Name] {
			seenInFn[ev.Name] = true
			list = append(list, ev.Name)
		}
		existing, ok := eventMap[ev.Name]
		if !ok {
			eventMap[ev.Name] = ev
			return
		}
		// Prefer richer typed definitions (schema / wire) over bare chain.Emit.
		if len(ev.Fields) > len(existing.Fields) || (existing.Source == "chain" && ev.Source != "chain") {
			eventMap[ev.Name] = ev
		}
	}

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}

		switch {
		case (pkgIdent.Name == "chain" || pkgIdent.Name == "std") && sel.Sel.Name == "Emit":
			if len(call.Args) == 0 {
				return true
			}
			evName, ok := stringLit(call.Args[0])
			if !ok || evName == "" {
				return true
			}
			ev := &EventDef{Name: evName, Source: "chain", Fields: []EventFieldDef{}}
			for i := 1; i+1 < len(call.Args); i += 2 {
				if key, ok := stringLit(call.Args[i]); ok && key != "" {
					ev.Fields = append(ev.Fields, EventFieldDef{
						Name:    key,
						GnoType: "string",
						TSType:  "string",
					})
				}
			}
			addEv(ev)

		case pkgIdent.Name == "wire" && sel.Sel.Name == "Emit":
			if len(call.Args) == 0 {
				return true
			}
			evName, ok := stringLit(call.Args[0])
			if !ok || evName == "" {
				return true
			}
			ev := &EventDef{Name: evName, Source: "wire", Fields: []EventFieldDef{}}
			for _, arg := range call.Args[1:] {
				if f, ok := parseWireAttrCall(arg); ok {
					ev.Fields = append(ev.Fields, f)
				}
			}
			addEv(ev)

		case pkgIdent.Name == "wire" && sel.Sel.Name == "Event":
			if len(call.Args) == 0 {
				return true
			}
			evName, ok := stringLit(call.Args[0])
			if !ok || evName == "" {
				return true
			}
			ev := &EventDef{Name: evName, Source: "schema", Fields: []EventFieldDef{}}
			for _, arg := range call.Args[1:] {
				if f, ok := parseWireFieldCall(arg); ok {
					ev.Fields = append(ev.Fields, f)
				}
			}
			addEv(ev)
		}

		return true
	})

	return list
}

func parseWireAttrCall(expr ast.Expr) (EventFieldDef, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) < 1 {
		return EventFieldDef{}, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return EventFieldDef{}, false
	}
	key, ok := stringLit(call.Args[0])
	if !ok || key == "" {
		return EventFieldDef{}, false
	}
	var gnoT string
	switch sel.Sel.Name {
	case "Str":
		gnoT = "string"
	case "Int":
		gnoT = "int"
	case "Int64":
		gnoT = "int64"
	case "Uint64":
		gnoT = "uint64"
	case "Bool":
		gnoT = "bool"
	case "Addr":
		gnoT = "address"
	case "Coin":
		gnoT = "chain.Coin"
	case "Coins":
		gnoT = "chain.Coins"
	default:
		gnoT = "string"
	}
	return EventFieldDef{
		Name:    key,
		GnoType: gnoT,
		TSType:  MapGnoTypeToTS(gnoT, nil),
	}, true
}

func parseWireFieldCall(expr ast.Expr) (EventFieldDef, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) < 2 {
		return EventFieldDef{}, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Field" {
		return EventFieldDef{}, false
	}
	name, ok1 := stringLit(call.Args[0])
	typ, ok2 := stringLit(call.Args[1])
	if !ok1 || !ok2 || name == "" {
		return EventFieldDef{}, false
	}
	if typ == "coin" {
		typ = "chain.Coin"
	} else if typ == "coins" {
		typ = "chain.Coins"
	}
	return EventFieldDef{
		Name:    name,
		GnoType: typ,
		TSType:  MapGnoTypeToTS(typ, nil),
	}, true
}

// MapGnoTypeToTS converts a Gno type expression string into an idiomatic TypeScript type.
func MapGnoTypeToTS(gnoType string, knownStructs map[string]bool) string {
	t := strings.TrimSpace(gnoType)
	if t == "" {
		return "unknown"
	}

	// Variadic parameter ...T -> T[]
	if strings.HasPrefix(t, "...") {
		return MapGnoTypeToTS(strings.TrimPrefix(t, "..."), knownStructs) + "[]"
	}

	// Pointer *T -> T | null
	if strings.HasPrefix(t, "*") {
		inner := MapGnoTypeToTS(strings.TrimPrefix(t, "*"), knownStructs)
		return inner + " | null"
	}

	// []byte -> string (base64 / hex)
	if t == "[]byte" || t == "[]uint8" {
		return "string"
	}

	// Slice []T
	if strings.HasPrefix(t, "[]") {
		elem := MapGnoTypeToTS(strings.TrimPrefix(t, "[]"), knownStructs)
		if strings.Contains(elem, " | ") {
			return "(" + elem + ")[]"
		}
		return elem + "[]"
	}

	// Map map[K]V
	if strings.HasPrefix(t, "map[") {
		if idx := strings.Index(t, "]"); idx > 4 {
			k := MapGnoTypeToTS(t[4:idx], knownStructs)
			v := MapGnoTypeToTS(t[idx+1:], knownStructs)
			if k != "string" && k != "number" {
				return fmt.Sprintf("Array<{ key: %s; value: %s }>", k, v)
			}
			return fmt.Sprintf("Record<%s, %s>", k, v)
		}
	}

	switch t {
	case "string", "address", "std.Address", "crypto.Bech32Address":
		return "string"
	case "bool":
		return "boolean"
	case "int", "int8", "int16", "int32", "rune", "uint", "uint8", "byte", "uint16", "uint32", "float32", "float64":
		return "number"
	case "int64", "uint64":
		// 64-bit ints serialize as decimal strings to avoid JS Number precision loss.
		return "string"
	case "chain.Coin", "std.Coin":
		return "Coin"
	case "chain.Coins", "std.Coins":
		return "Coin[]"
	case "any", "interface{}":
		return "unknown"
	}

	if knownStructs != nil && knownStructs[t] {
		return t
	}

	// External struct or type alias: keep simple identifier if exported, else unknown.
	if idx := strings.LastIndex(t, "."); idx >= 0 {
		ident := t[idx+1:]
		if len(ident) > 0 && ident[0] >= 'A' && ident[0] <= 'Z' {
			return "Record<string, unknown>"
		}
	}
	return "unknown"
}

func exprString(fset *token.FileSet, expr ast.Expr) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, expr); err != nil {
		return "unknown"
	}
	return buf.String()
}

func stringLit(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return val, true
}

func cleanDoc(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.TrimSpace(cg.Text())
}
