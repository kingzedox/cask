import { AminoObject, AminoResolver, AminoUnwrapper } from "./amino.js";
import { CaskVMError, extractABCIError } from "./errors.js";
import { CaskSigner, MsgCallRequest, TxReceipt } from "./wallet.js";

export interface CaskClientConfig {
  rpcUrl?: string;
  streamUrl?: string;
  signer?: CaskSigner;
  maxDepth?: number;
  fetchImpl?: typeof fetch;
}

export interface DecodedGnoEvent {
  type: string;
  pkgPath: string;
  blockHeight?: number;
  txHash?: string;
  attrs: Record<string, string>;
}

export interface CallOptions {
  send?: string;
  memo?: string;
  gasWanted?: number;
}

export class CaskClient implements AminoResolver {
  readonly rpcUrl: string;
  readonly streamUrl?: string;
  signer?: CaskSigner;
  private readonly maxDepth: number;
  private readonly fetchFn: typeof fetch;

  constructor(config: CaskClientConfig = {}) {
    this.rpcUrl = (config.rpcUrl ?? "https://rpc.onyx.testnets.gno.land").replace(/\/+$/, "");
    this.streamUrl = config.streamUrl?.replace(/\/+$/, "");
    this.signer = config.signer;
    this.maxDepth = config.maxDepth ?? 5;
    this.fetchFn = config.fetchImpl ?? globalThis.fetch.bind(globalThis);
  }

  async abciQuery(path: string, data: string): Promise<string> {
    const payload = {
      jsonrpc: "2.0",
      id: Date.now(),
      method: "abci_query",
      params: {
        path,
        data: encodeBase64(data),
      },
    };

    const res = await this.fetchFn(this.rpcUrl, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });

    if (!res.ok) {
      throw new Error(`RPC ${this.rpcUrl} HTTP ${res.status}`);
    }

    const body = (await res.json()) as {
      error?: { code: number; message: string; data?: string };
      result?: {
        response?: {
          ResponseBase?: { Error?: unknown; Data?: string; Log?: string };
          code?: number;
          log?: string;
          value?: string;
        };
      };
    };

    if (body.error) {
      throw new CaskVMError({
        code: body.error.code,
        message: body.error.message,
        log: body.error.data,
        pkgPath: path,
        expr: data,
      });
    }

    const resp = body.result?.response;
    const rb = resp?.ResponseBase;
    const vmErr = extractABCIError(
      rb?.Error,
      rb?.Log || resp?.log,
      path,
      data,
      resp?.code
    );
    if (vmErr) throw vmErr;

    const b64 = rb?.Data || resp?.value || "";
    return b64 ? decodeBase64(b64) : "";
  }

  async queryObjectJSON(objectID: string): Promise<AminoObject> {
    const raw = await this.abciQuery("vm/qobject_json", objectID);
    return JSON.parse(raw) as AminoObject;
  }

  async queryTypeJSON(typeID: string): Promise<AminoObject> {
    const raw = await this.abciQuery("vm/qtype_json", typeID);
    return JSON.parse(raw) as AminoObject;
  }

  async eval<T = unknown[]>(pkgPath: string, expr: string): Promise<T> {
    const raw = await this.abciQuery("vm/qeval_json", `${pkgPath}.${expr}`);
    if (!raw) return [] as unknown as T;
    const parsed = JSON.parse(raw) as { results?: AminoObject[] };
    const unwrapper = new AminoUnwrapper(this, this.maxDepth);
    const values = await unwrapper.unwrapEvalResults(parsed);
    return values as unknown as T;
  }

  async evalOne<T = unknown>(pkgPath: string, expr: string): Promise<T> {
    const values = await this.eval<unknown[]>(pkgPath, expr);
    return values[0] as T;
  }

  async render(pkgPath: string, path = ""): Promise<string> {
    const cleanPath = path.replace(/^:/, "");
    return this.abciQuery("vm/qrender", `${pkgPath}:${cleanPath}`);
  }

  async call(
    pkgPath: string,
    func: string,
    args: string[],
    opts: CallOptions = {}
  ): Promise<TxReceipt> {
    if (!this.signer) {
      throw new Error("No signer configured on CaskClient (attach Adena or GnoConnect signer)");
    }
    const req: MsgCallRequest = {
      pkgPath,
      func,
      args,
      send: opts.send,
      memo: opts.memo,
      gasWanted: opts.gasWanted,
    };
    return this.signer.call(req);
  }

  subscribeEvents(
    pkgPath: string,
    onEvent: (ev: DecodedGnoEvent) => void,
    onError?: (err: Event) => void
  ): () => void {
    if (!this.streamUrl) {
      throw new Error("streamUrl is required for SSE event subscriptions");
    }
    const url = `${this.streamUrl}/api/events?pkg=${encodeURIComponent(pkgPath)}`;
    const es = new EventSource(url);
    es.onmessage = (msg) => {
      try {
        onEvent(JSON.parse(msg.data) as DecodedGnoEvent);
      } catch {
        // Ignore keepalive / non-JSON messages.
      }
    };
    if (onError) {
      es.onerror = onError;
    }
    return () => es.close();
  }
}

export function formatGnoArg(value: unknown): string {
  if (value === null || value === undefined) return "";
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean" || typeof value === "bigint") {
    return String(value);
  }
  return JSON.stringify(value);
}

export function quoteGnoExprArg(value: unknown): string {
  if (typeof value === "string") return JSON.stringify(value);
  if (typeof value === "number" || typeof value === "boolean" || typeof value === "bigint") {
    return String(value);
  }
  return JSON.stringify(String(value));
}

function encodeBase64(input: string): string {
  const bytes = new TextEncoder().encode(input);
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin);
}

function decodeBase64(b64: string): string {
  const bin = atob(b64);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return new TextDecoder().decode(bytes);
}
