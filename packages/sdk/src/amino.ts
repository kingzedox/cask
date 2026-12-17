const PRIM_BOOL = 1 << 2;
const PRIM_UNTYPED_BOOL = 1 << 1;
const PRIM_STRING = 1 << 4;
const PRIM_UNTYPED_STRING = 1 << 3;
const PRIM_INT = 1 << 5;
const PRIM_INT8 = 1 << 6;
const PRIM_INT16 = 1 << 7;
const PRIM_UNTYPED_RUNE = 1 << 8;
const PRIM_INT32 = 1 << 9;
const PRIM_INT64 = 1 << 10;
const PRIM_UINT = 1 << 11;
const PRIM_UINT8 = 1 << 12;
const PRIM_DATA_BYTE = 1 << 13;
const PRIM_UINT16 = 1 << 14;
const PRIM_UINT32 = 1 << 15;
const PRIM_UINT64 = 1 << 16;
const PRIM_FLOAT32 = 1 << 17;
const PRIM_FLOAT64 = 1 << 18;
const PRIM_BIGINT = 1 << 19;
const PRIM_BIGDEC = 1 << 20;

export type AminoObject = Record<string, unknown>;

export interface AminoResolver {
  queryObjectJSON(objectID: string): Promise<AminoObject>;
  queryTypeJSON(typeID: string): Promise<AminoObject>;
}

export class AminoUnwrapper {
  private readonly maxDepth: number;
  private readonly typeCache = new Map<string, AminoObject>();
  private readonly objCache = new Map<string, AminoObject>();

  constructor(
    private readonly resolver?: AminoResolver,
    maxDepth = 5
  ) {
    this.maxDepth = maxDepth;
  }

  async unwrapEvalResults(raw: { results?: AminoObject[] }): Promise<unknown[]> {
    const results = raw.results ?? [];
    const visited = new Set<string>();
    const out: unknown[] = [];
    for (const tv of results) {
      out.push(await this.unwrapTypedValue(tv, 0, visited));
    }
    return out;
  }

  private async unwrapTypedValue(
    tv: AminoObject | undefined,
    depth: number,
    visited: Set<string>
  ): Promise<unknown> {
    if (!tv) return null;
    if (depth > this.maxDepth) {
      return { _truncated: true, depth };
    }

    const typeNode = await this.resolveType(tv.T as AminoObject | undefined, 0);
    const valObj = tv.V as AminoObject | undefined;
    const nStr = typeof tv.N === "string" ? tv.N : "";

    if (!valObj) {
      const mask = primitiveBitmask(typeNode);
      if (mask !== null) {
        return decodePrimitive(mask, nStr, undefined);
      }
      const tType = strField(typeNode, "@type");
      if (tType === "/gno.SliceType") return [];
      if (tType === "/gno.MapType") return {};
      if (tType === "/gno.PointerType") return null;
      if (nStr) return Number(decodeUint64LE(nStr));
      return null;
    }

    return this.unwrapValue(typeNode, valObj, nStr, depth, visited);
  }

  private async unwrapValue(
    typeNode: AminoObject | undefined,
    valObj: AminoObject,
    nStr: string,
    depth: number,
    visited: Set<string>
  ): Promise<unknown> {
    const mask = primitiveBitmask(typeNode);
    if (mask !== null) {
      return decodePrimitive(mask, nStr, valObj);
    }

    switch (strField(valObj, "@type")) {
      case "/gno.StringValue":
      case "/gno.BigintValue":
      case "/gno.BigdecValue":
        return strField(valObj, "value");

      case "/gno.RefValue": {
        const oid = strField(valObj, "ObjectID");
        if (!oid) {
          const pkg = strField(valObj, "PkgPath");
          return pkg ? { $pkgRef: pkg } : null;
        }
        if (visited.has(oid)) return { $ref: oid, _cycle: true };
        if (depth >= this.maxDepth || !this.resolver) {
          return { $ref: oid, _truncated: depth >= this.maxDepth };
        }
        const obj = await this.fetchObject(oid);
        visited.add(oid);
        try {
          return await this.unwrapValue(typeNode, obj, nStr, depth + 1, visited);
        } finally {
          visited.delete(oid);
        }
      }

      case "/gno.ExportRefValue":
        return { $exportRef: strField(valObj, "ObjectID") };

      case "/gno.HeapItemValue":
        return this.unwrapTypedValue(valObj.Value as AminoObject | undefined, depth + 1, visited);

      case "/gno.PointerValue": {
        if (valObj.TV && typeof valObj.TV === "object") {
          return this.unwrapTypedValue(valObj.TV as AminoObject, depth + 1, visited);
        }
        if (valObj.Base && typeof valObj.Base === "object") {
          const elemType = (typeNode?.Elt as AminoObject | undefined) ?? typeNode;
          return this.unwrapValue(elemType, valObj.Base as AminoObject, "", depth + 1, visited);
        }
        return null;
      }

      case "/gno.StructValue": {
        const fields = Array.isArray(valObj.Fields) ? (valObj.Fields as AminoObject[]) : [];
        const names = await this.extractStructFieldNames(typeNode);
        const out: Record<string, unknown> = {};
        for (let i = 0; i < fields.length; i++) {
          const key = names[i] || `field_${i}`;
          out[key] = await this.unwrapTypedValue(fields[i], depth + 1, visited);
        }
        return out;
      }

      case "/gno.SliceValue": {
        const length = Number(valObj.Length ?? 0);
        const offset = Math.max(0, Number(valObj.Offset ?? 0));
        const base = valObj.Base as AminoObject | undefined;
        if (!base || length === 0) return [];
        const elemType = typeNode?.Elt as AminoObject | undefined;
        const resolved = await this.unwrapValue(elemType, base, "", depth + 1, visited);
        if (Array.isArray(resolved)) {
          return resolved.slice(offset, offset + length);
        }
        return resolved;
      }

      case "/gno.ArrayValue": {
        const dataB64 = strField(valObj, "Data");
        if (dataB64) return dataB64;
        const list = Array.isArray(valObj.List) ? (valObj.List as AminoObject[]) : [];
        const out: unknown[] = [];
        for (const item of list) {
          out.push(await this.unwrapTypedValue(item, depth + 1, visited));
        }
        return out;
      }

      case "/gno.MapValue": {
        const listNode = valObj.List as AminoObject | AminoObject[] | undefined;
        const rawItems = Array.isArray(listNode)
          ? listNode
          : Array.isArray(listNode?.List)
            ? (listNode.List as AminoObject[])
            : [];
        const objOut: Record<string, unknown> = {};
        const entries: Array<{ key: unknown; value: unknown }> = [];
        let allStr = true;
        for (const item of rawItems) {
          const k = await this.unwrapTypedValue(item.Key as AminoObject | undefined, depth + 1, visited);
          const v = await this.unwrapTypedValue(item.Value as AminoObject | undefined, depth + 1, visited);
          entries.push({ key: k, value: v });
          if (typeof k === "string") {
            objOut[k] = v;
          } else {
            allStr = false;
          }
        }
        return allStr ? objOut : entries;
      }

      default:
        return "value" in valObj ? valObj.value : valObj;
    }
  }

  private async resolveType(
    typeNode: AminoObject | undefined,
    depth: number
  ): Promise<AminoObject | undefined> {
    if (!typeNode || depth > 8) return typeNode;
    const tag = strField(typeNode, "@type");
    if (tag === "/gno.DeclaredType" && typeNode.Base && typeof typeNode.Base === "object") {
      return this.resolveType(typeNode.Base as AminoObject, depth + 1);
    }
    if (tag === "/gno.RefType") {
      const id = strField(typeNode, "ID");
      if (!id || !this.resolver) return typeNode;
      try {
        const resolved = await this.fetchType(id);
        return this.resolveType(resolved, depth + 1);
      } catch {
        return typeNode;
      }
    }
    return typeNode;
  }

  private async extractStructFieldNames(typeNode: AminoObject | undefined): Promise<string[]> {
    const resolved = await this.resolveType(typeNode, 0);
    if (!resolved || !Array.isArray(resolved.Fields)) return [];
    return (resolved.Fields as AminoObject[]).map((f) => strField(f, "Name"));
  }

  private async fetchObject(oid: string): Promise<AminoObject> {
    const hit = this.objCache.get(oid);
    if (hit) return hit;
    if (!this.resolver) throw new Error(`missing resolver for object ${oid}`);
    const obj = await this.resolver.queryObjectJSON(oid);
    this.objCache.set(oid, obj);
    return obj;
  }

  private async fetchType(tid: string): Promise<AminoObject> {
    const hit = this.typeCache.get(tid);
    if (hit) return hit;
    if (!this.resolver) throw new Error(`missing resolver for type ${tid}`);
    const typ = await this.resolver.queryTypeJSON(tid);
    this.typeCache.set(tid, typ);
    return typ;
  }
}

function primitiveBitmask(typeNode: AminoObject | undefined): number | null {
  if (!typeNode || strField(typeNode, "@type") !== "/gno.PrimitiveType") return null;
  const raw = typeNode.value;
  if (typeof raw === "number") return raw;
  if (typeof raw === "string") {
    const n = Number.parseInt(raw, 10);
    return Number.isNaN(n) ? null : n;
  }
  return null;
}

function decodePrimitive(mask: number, nStr: string, valObj?: AminoObject): unknown {
  switch (mask) {
    case PRIM_BOOL:
    case PRIM_UNTYPED_BOOL:
      return decodeUint64LE(nStr) !== 0n;
    case PRIM_STRING:
    case PRIM_UNTYPED_STRING:
      return valObj ? strField(valObj, "value") : "";
    case PRIM_INT:
    case PRIM_INT32:
    case PRIM_UNTYPED_RUNE:
      return Number(BigInt.asIntN(32, decodeUint64LE(nStr)));
    case PRIM_INT8:
      return Number(BigInt.asIntN(8, decodeUint64LE(nStr)));
    case PRIM_INT16:
      return Number(BigInt.asIntN(16, decodeUint64LE(nStr)));
    case PRIM_INT64:
      return BigInt.asIntN(64, decodeUint64LE(nStr)).toString();
    case PRIM_UINT:
    case PRIM_UINT8:
    case PRIM_DATA_BYTE:
    case PRIM_UINT16:
    case PRIM_UINT32:
      return Number(BigInt.asUintN(32, decodeUint64LE(nStr)));
    case PRIM_UINT64:
      return BigInt.asUintN(64, decodeUint64LE(nStr)).toString();
    case PRIM_FLOAT32: {
      const bytes = decodeBytes8LE(nStr);
      return new DataView(bytes.buffer, bytes.byteOffset, 4).getFloat32(0, true);
    }
    case PRIM_FLOAT64: {
      const bytes = decodeBytes8LE(nStr);
      return new DataView(bytes.buffer, bytes.byteOffset, 8).getFloat64(0, true);
    }
    case PRIM_BIGINT:
    case PRIM_BIGDEC:
      return valObj ? strField(valObj, "value") : "0";
    default:
      return valObj && "value" in valObj ? valObj.value : decodeUint64LE(nStr).toString();
  }
}

function decodeBytes8LE(b64: string): Uint8Array {
  const out = new Uint8Array(8);
  if (!b64) return out;
  const bin = atob(b64);
  for (let i = 0; i < Math.min(8, bin.length); i++) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

function decodeUint64LE(b64: string): bigint {
  const bytes = decodeBytes8LE(b64);
  return new DataView(bytes.buffer, bytes.byteOffset, 8).getBigUint64(0, true);
}

function strField(obj: AminoObject | undefined, key: string): string {
  if (!obj) return "";
  const val = obj[key];
  return typeof val === "string" ? val : "";
}
