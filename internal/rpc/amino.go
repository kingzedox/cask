package rpc

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"sync"
)

// Gno PrimitiveType bitmask values from gnolang/types.go.
const (
	primInvalid       = 1 << 0
	primUntypedBool   = 1 << 1
	primBool          = 1 << 2
	primUntypedString = 1 << 3
	primString        = 1 << 4
	primInt           = 1 << 5
	primInt8          = 1 << 6
	primInt16         = 1 << 7
	primUntypedRune   = 1 << 8
	primInt32         = 1 << 9
	primInt64         = 1 << 10
	primUint          = 1 << 11
	primUint8         = 1 << 12
	primDataByte      = 1 << 13
	primUint16        = 1 << 14
	primUint32        = 1 << 15
	primUint64        = 1 << 16
	primFloat32       = 1 << 17
	primFloat64       = 1 << 18
	primUntypedBigint = 1 << 19
	primUntypedBigdec = 1 << 20
)

// ObjectTypeResolver resolves RefValue ObjectIDs and RefType TypeIDs over ABCI queries.
type ObjectTypeResolver interface {
	QueryObjectJSON(ctx context.Context, objectID string) ([]byte, error)
	QueryTypeJSON(ctx context.Context, typeID string) ([]byte, error)
}

// Unwrapper recursively decodes Gno Amino JSON responses (vm/qeval_json) into plain values.
type Unwrapper struct {
	Resolver ObjectTypeResolver
	MaxDepth int

	mu        sync.Mutex
	typeCache map[string]map[string]any
	objCache  map[string]map[string]any
}

// NewUnwrapper creates an Amino JSON unwrapper with default cycle & depth guards.
func NewUnwrapper(resolver ObjectTypeResolver) *Unwrapper {
	return &Unwrapper{
		Resolver:  resolver,
		MaxDepth:  5,
		typeCache: make(map[string]map[string]any),
		objCache:  make(map[string]map[string]any),
	}
}

// UnwrapEvalResponse parses the JSON body returned by vm/qeval_json ({"results":[...]})
// and returns decoded plain Go values ready for JSON serialization.
func (u *Unwrapper) UnwrapEvalResponse(ctx context.Context, raw []byte) ([]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var payload struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decode qeval_json envelope: %w", err)
	}

	visited := make(map[string]bool)
	out := make([]any, len(payload.Results))
	for i, tv := range payload.Results {
		val, err := u.unwrapTypedValue(ctx, tv, 0, visited)
		if err != nil {
			return nil, fmt.Errorf("unwrap result[%d]: %w", i, err)
		}
		out[i] = val
	}
	return out, nil
}

func (u *Unwrapper) unwrapTypedValue(ctx context.Context, tv map[string]any, depth int, visited map[string]bool) (any, error) {
	if tv == nil {
		return nil, nil
	}
	if depth > u.MaxDepth {
		return map[string]any{"_truncated": true, "depth": depth}, nil
	}

	typeObj, _ := tv["T"].(map[string]any)
	valObj, _ := tv["V"].(map[string]any)
	nStr, _ := tv["N"].(string)

	resolvedType, err := u.resolveType(ctx, typeObj, 0)
	if err != nil {
		return nil, err
	}

	// If V is missing, check if type is primitive (zero-value omitted by Amino omitempty) or nil ref.
	if valObj == nil {
		if primMask, ok := primitiveBitmask(resolvedType); ok {
			return decodePrimitive(primMask, nStr, nil)
		}
		if resolvedType != nil {
			switch strField(resolvedType, "@type") {
			case "/gno.SliceType":
				return []any{}, nil
			case "/gno.MapType":
				return map[string]any{}, nil
			case "/gno.PointerType":
				return nil, nil
			}
		}
		if nStr != "" {
			// Fallback if N present without resolved primitive type.
			return decodeUint64LE(nStr)
		}
		return nil, nil
	}

	// If V is a RefValue or PointerValue, unwrap recursively.
	return u.unwrapValue(ctx, resolvedType, valObj, nStr, depth, visited)
}

func (u *Unwrapper) unwrapValue(ctx context.Context, typeNode, valObj map[string]any, nStr string, depth int, visited map[string]bool) (any, error) {
	if valObj == nil {
		return nil, nil
	}

	if primMask, ok := primitiveBitmask(typeNode); ok {
		return decodePrimitive(primMask, nStr, valObj)
	}

	valType := strField(valObj, "@type")
	switch valType {
	case "/gno.StringValue":
		return strField(valObj, "value"), nil

	case "/gno.BigintValue", "/gno.BigdecValue":
		return strField(valObj, "value"), nil

	case "/gno.RefValue":
		oid := strField(valObj, "ObjectID")
		if oid == "" {
			if pkg := strField(valObj, "PkgPath"); pkg != "" {
				return map[string]any{"$pkgRef": pkg}, nil
			}
			return nil, nil
		}
		if visited[oid] {
			return map[string]any{"$ref": oid, "_cycle": true}, nil
		}
		if depth >= u.MaxDepth {
			return map[string]any{"$ref": oid, "_truncated": true}, nil
		}
		if u.Resolver == nil {
			return map[string]any{"$ref": oid}, nil
		}

		obj, err := u.fetchObject(ctx, oid)
		if err != nil {
			return nil, err
		}
		visited[oid] = true
		defer delete(visited, oid)

		return u.unwrapValue(ctx, typeNode, obj, nStr, depth+1, visited)

	case "/gno.ExportRefValue":
		return map[string]any{"$exportRef": strField(valObj, "ObjectID")}, nil

	case "/gno.HeapItemValue":
		innerTV, _ := valObj["Value"].(map[string]any)
		return u.unwrapTypedValue(ctx, innerTV, depth+1, visited)

	case "/gno.PointerValue":
		if tv, ok := valObj["TV"].(map[string]any); ok && tv != nil {
			return u.unwrapTypedValue(ctx, tv, depth+1, visited)
		}
		if base, ok := valObj["Base"].(map[string]any); ok && base != nil {
			elemType := typeNode
			if elem, ok := typeNode["Elt"].(map[string]any); ok {
				elemType = elem
			}
			resolvedBase, err := u.unwrapValue(ctx, elemType, base, "", depth+1, visited)
			if err != nil {
				return nil, err
			}
			return resolvedBase, nil
		}
		return nil, nil

	case "/gno.StructValue":
		return u.unwrapStruct(ctx, typeNode, valObj, depth, visited)

	case "/gno.SliceValue":
		return u.unwrapSlice(ctx, typeNode, valObj, depth, visited)

	case "/gno.ArrayValue":
		return u.unwrapArray(ctx, typeNode, valObj, depth, visited)

	case "/gno.MapValue":
		return u.unwrapMap(ctx, typeNode, valObj, depth, visited)

	default:
		// If valObj has a "value" field, return it; otherwise return the map minus @type noise.
		if v, ok := valObj["value"]; ok {
			return v, nil
		}
		return valObj, nil
	}
}

func (u *Unwrapper) unwrapStruct(ctx context.Context, typeNode, valObj map[string]any, depth int, visited map[string]bool) (map[string]any, error) {
	rawFields, _ := valObj["Fields"].([]any)
	fieldNames := u.extractStructFieldNames(ctx, typeNode)

	out := make(map[string]any, len(rawFields))
	for i, rawF := range rawFields {
		fMap, _ := rawF.(map[string]any)
		decoded, err := u.unwrapTypedValue(ctx, fMap, depth+1, visited)
		if err != nil {
			return nil, err
		}
		key := fmt.Sprintf("field_%d", i)
		if i < len(fieldNames) && fieldNames[i] != "" {
			key = fieldNames[i]
		}
		out[key] = decoded
	}
	return out, nil
}

func (u *Unwrapper) unwrapSlice(ctx context.Context, typeNode, valObj map[string]any, depth int, visited map[string]bool) (any, error) {
	length := intField(valObj, "Length")
	offset := intField(valObj, "Offset")
	base, _ := valObj["Base"].(map[string]any)
	if base == nil || length == 0 {
		return []any{}, nil
	}

	var elemType map[string]any
	if typeNode != nil {
		if elt, ok := typeNode["Elt"].(map[string]any); ok {
			elemType = elt
		}
	}

	baseVal, err := u.unwrapValue(ctx, elemType, base, "", depth+1, visited)
	if err != nil {
		return nil, err
	}

	switch arr := baseVal.(type) {
	case []any:
		if offset < 0 {
			offset = 0
		}
		if offset >= len(arr) {
			return []any{}, nil
		}
		end := offset + length
		if end > len(arr) {
			end = len(arr)
		}
		return arr[offset:end], nil
	case string:
		// []byte encoded via ArrayValue.Data base64.
		return arr, nil
	default:
		return baseVal, nil
	}
}

func (u *Unwrapper) unwrapArray(ctx context.Context, typeNode, valObj map[string]any, depth int, visited map[string]bool) (any, error) {
	if dataB64 := strField(valObj, "Data"); dataB64 != "" {
		return dataB64, nil
	}
	list, _ := valObj["List"].([]any)
	out := make([]any, 0, len(list))
	for _, item := range list {
		tv, _ := item.(map[string]any)
		decoded, err := u.unwrapTypedValue(ctx, tv, depth+1, visited)
		if err != nil {
			return nil, err
		}
		out = append(out, decoded)
	}
	return out, nil
}

func (u *Unwrapper) unwrapMap(ctx context.Context, _ map[string]any, valObj map[string]any, depth int, visited map[string]bool) (any, error) {
	var rawItems []any
	if listObj, ok := valObj["List"].(map[string]any); ok {
		rawItems, _ = listObj["List"].([]any)
	} else if arr, ok := valObj["List"].([]any); ok {
		rawItems = arr
	}

	out := make(map[string]any, len(rawItems))
	entries := make([]map[string]any, 0, len(rawItems))
	allStringKeys := true

	for _, rawItem := range rawItems {
		item, _ := rawItem.(map[string]any)
		kTV, _ := item["Key"].(map[string]any)
		vTV, _ := item["Value"].(map[string]any)

		kVal, err := u.unwrapTypedValue(ctx, kTV, depth+1, visited)
		if err != nil {
			return nil, err
		}
		vVal, err := u.unwrapTypedValue(ctx, vTV, depth+1, visited)
		if err != nil {
			return nil, err
		}
		entries = append(entries, map[string]any{"key": kVal, "value": vVal})
		if ks, ok := kVal.(string); ok {
			out[ks] = vVal
		} else {
			allStringKeys = false
		}
	}

	if allStringKeys {
		return out, nil
	}
	return entries, nil
}

func (u *Unwrapper) resolveType(ctx context.Context, typeNode map[string]any, depth int) (map[string]any, error) {
	if typeNode == nil || depth > 8 {
		return typeNode, nil
	}

	switch strField(typeNode, "@type") {
	case "/gno.DeclaredType":
		if base, ok := typeNode["Base"].(map[string]any); ok && base != nil {
			return u.resolveType(ctx, base, depth+1)
		}
		return typeNode, nil
	case "/gno.RefType":
		tid := strField(typeNode, "ID")
		if tid == "" || u.Resolver == nil {
			return typeNode, nil
		}
		resolved, err := u.fetchType(ctx, tid)
		if err != nil {
			return typeNode, nil // graceful fallback if type lookup fails
		}
		return u.resolveType(ctx, resolved, depth+1)
	default:
		return typeNode, nil
	}
}

func (u *Unwrapper) extractStructFieldNames(ctx context.Context, typeNode map[string]any) []string {
	resolved, err := u.resolveType(ctx, typeNode, 0)
	if err != nil || resolved == nil {
		return nil
	}
	fields, _ := resolved["Fields"].([]any)
	if len(fields) == 0 {
		return nil
	}
	names := make([]string, len(fields))
	for i, raw := range fields {
		fMap, _ := raw.(map[string]any)
		names[i] = strField(fMap, "Name")
	}
	return names
}

func (u *Unwrapper) fetchObject(ctx context.Context, oid string) (map[string]any, error) {
	u.mu.Lock()
	if cached, ok := u.objCache[oid]; ok {
		u.mu.Unlock()
		return cached, nil
	}
	u.mu.Unlock()

	raw, err := u.Resolver.QueryObjectJSON(ctx, oid)
	if err != nil {
		return nil, fmt.Errorf("qobject_json(%s): %w", oid, err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decode qobject_json(%s): %w", oid, err)
	}

	u.mu.Lock()
	u.objCache[oid] = obj
	u.mu.Unlock()
	return obj, nil
}

func (u *Unwrapper) fetchType(ctx context.Context, tid string) (map[string]any, error) {
	u.mu.Lock()
	if cached, ok := u.typeCache[tid]; ok {
		u.mu.Unlock()
		return cached, nil
	}
	u.mu.Unlock()

	raw, err := u.Resolver.QueryTypeJSON(ctx, tid)
	if err != nil {
		return nil, fmt.Errorf("qtype_json(%s): %w", tid, err)
	}
	var typ map[string]any
	if err := json.Unmarshal(raw, &typ); err != nil {
		return nil, fmt.Errorf("decode qtype_json(%s): %w", tid, err)
	}

	u.mu.Lock()
	u.typeCache[tid] = typ
	u.mu.Unlock()
	return typ, nil
}

func primitiveBitmask(typeNode map[string]any) (int, bool) {
	if typeNode == nil || strField(typeNode, "@type") != "/gno.PrimitiveType" {
		return 0, false
	}
	valStr := strField(typeNode, "value")
	if valStr == "" {
		if num, ok := typeNode["value"].(float64); ok {
			return int(num), true
		}
		return 0, false
	}
	mask, err := strconv.Atoi(valStr)
	if err != nil {
		return 0, false
	}
	return mask, true
}

func decodePrimitive(mask int, nStr string, valObj map[string]any) (any, error) {
	switch mask {
	case primBool, primUntypedBool:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return u64 != 0, nil

	case primString, primUntypedString:
		if valObj == nil {
			return "", nil
		}
		return strField(valObj, "value"), nil

	case primInt, primInt32, primUntypedRune:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return int64(int32(u64)), nil

	case primInt8:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return int64(int8(u64)), nil

	case primInt16:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return int64(int16(u64)), nil

	case primInt64:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		// Return string for 64-bit integers to avoid JS 53-bit precision loss.
		return strconv.FormatInt(int64(u64), 10), nil

	case primUint, primUint8, primDataByte, primUint16, primUint32:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return u64, nil

	case primUint64:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return strconv.FormatUint(u64, 10), nil

	case primFloat32:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return float64(math.Float32frombits(uint32(u64))), nil

	case primFloat64:
		u64, err := decodeUint64LE(nStr)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(u64), nil

	case primUntypedBigint, primUntypedBigdec:
		if valObj == nil {
			return "0", nil
		}
		return strField(valObj, "value"), nil

	default:
		if valObj != nil {
			if s, ok := valObj["value"].(string); ok {
				return s, nil
			}
		}
		return decodeUint64LE(nStr)
	}
}

func decodeUint64LE(b64 string) (uint64, error) {
	if b64 == "" {
		return 0, nil
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return 0, fmt.Errorf("decode N base64 %q: %w", b64, err)
	}
	var buf [8]byte
	copy(buf[:], raw)
	return binary.LittleEndian.Uint64(buf[:]), nil
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func intField(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	default:
		return 0
	}
}
