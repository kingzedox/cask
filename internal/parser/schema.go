package parser

// FuncKind classifies an exported realm function for SDK generation and UI forms.
type FuncKind string

const (
	KindRead   FuncKind = "read"
	KindWrite  FuncKind = "write"
	KindRender FuncKind = "render"
	KindHelper FuncKind = "helper"
)

// RealmSchema is the extracted ABI-like metadata for a Gno package or realm.
type RealmSchema struct {
	PkgPath     string      `json:"pkgPath"`
	PackageName string      `json:"packageName"`
	HasRender   bool        `json:"hasRender"`
	Structs     []StructDef `json:"structs"`
	Functions   []FuncDef   `json:"functions"`
	Events      []EventDef  `json:"events"`
}

// StructDef represents an exported Go/Gno struct type.
type StructDef struct {
	Name   string     `json:"name"`
	Doc    string     `json:"doc,omitempty"`
	Fields []FieldDef `json:"fields"`
}

// FieldDef represents a single field on a StructDef.
type FieldDef struct {
	Name    string `json:"name"`
	GnoType string `json:"gnoType"`
	TSType  string `json:"tsType"`
}

// ParamDef represents a function parameter or return value.
type ParamDef struct {
	Name    string `json:"name"`
	GnoType string `json:"gnoType"`
	TSType  string `json:"tsType"`
}

// FuncDef represents an exported top-level function in a Gno realm.
type FuncDef struct {
	Name    string     `json:"name"`
	Kind    FuncKind   `json:"kind"`
	Doc     string     `json:"doc,omitempty"`
	Params  []ParamDef `json:"params"`
	Returns []ParamDef `json:"returns"`
	Emits   []string   `json:"emits,omitempty"`
}

// EventFieldDef represents a typed attribute of an emitted GnoEvent.
type EventFieldDef struct {
	Name    string `json:"name"`
	GnoType string `json:"gnoType"`
	TSType  string `json:"tsType"`
}

// EventDef represents a discovered chain.Emit / wire.Emit / wire.Event schema.
type EventDef struct {
	Name   string          `json:"name"`
	Source string          `json:"source"`
	Fields []EventFieldDef `json:"fields"`
}
