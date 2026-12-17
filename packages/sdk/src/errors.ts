export interface CaskVMErrorOptions {
  code?: number;
  message: string;
  log?: string;
  pkgPath?: string;
  expr?: string;
}

export class CaskVMError extends Error {
  readonly code?: number;
  readonly log?: string;
  readonly pkgPath?: string;
  readonly expr?: string;

  constructor(opts: CaskVMErrorOptions) {
    const detail = opts.log ? `${opts.message}: ${opts.log}` : opts.message;
    super(detail);
    this.name = "CaskVMError";
    this.code = opts.code;
    this.log = opts.log;
    this.pkgPath = opts.pkgPath;
    this.expr = opts.expr;
  }

  get isOutOfGas(): boolean {
    const text = `${this.message} ${this.log ?? ""}`.toLowerCase();
    return text.includes("out of gas");
  }

  get isUnauthorized(): boolean {
    const text = `${this.message} ${this.log ?? ""}`.toLowerCase();
    return text.includes("unauthorized") || text.includes("admin only");
  }
}

export function extractABCIError(
  rawErr: unknown,
  log?: string,
  pkgPath?: string,
  expr?: string,
  code?: number
): CaskVMError | null {
  if (rawErr === null || rawErr === undefined) {
    if (code && code !== 0) {
      return new CaskVMError({ code, message: "ABCI query failed", log, pkgPath, expr });
    }
    return null;
  }
  const msg =
    typeof rawErr === "string"
      ? rawErr
      : typeof rawErr === "object" && rawErr !== null && "@type" in rawErr
        ? String((rawErr as Record<string, unknown>)["@type"])
        : JSON.stringify(rawErr);

  return new CaskVMError({ code, message: msg, log, pkgPath, expr });
}
