export interface Coin {
  denom: string;
  amount: string;
}

export interface MsgCallRequest {
  pkgPath: string;
  func: string;
  args: string[];
  send?: string;
  memo?: string;
  gasFee?: string;
  gasWanted?: number;
}

export interface TxReceipt {
  hash?: string;
  height?: number;
  raw?: unknown;
}

export interface CaskSigner {
  readonly kind: "adena" | "gnoconnect" | "custom";
  getAddress(): Promise<string>;
  call(req: MsgCallRequest): Promise<TxReceipt>;
}

interface AdenaWindow {
  adena?: {
    AddEstablish(name: string): Promise<{ status: string; message?: string }>;
    GetAccount(): Promise<{ status: string; data?: { address?: string } }>;
    DoContract(params: {
      messages: Array<{
        type: string;
        value: {
          caller: string;
          send: string;
          pkg_path: string;
          func: string;
          args: string[];
        };
      }>;
      gasFee?: number;
      gasWanted?: number;
      memo?: string;
    }): Promise<{ status: string; message?: string; data?: { hash?: string; height?: string } }>;
  };
}

export function createAdenaSigner(appName = "Cask Playground"): CaskSigner {
  const getAdena = () => {
    const win = globalThis as unknown as AdenaWindow;
    if (!win.adena) {
      throw new Error("Adena wallet extension not detected");
    }
    return win.adena;
  };

  return {
    kind: "adena",
    async getAddress(): Promise<string> {
      const adena = getAdena();
      await adena.AddEstablish(appName);
      const acct = await adena.GetAccount();
      const addr = acct.data?.address;
      if (!addr) {
        throw new Error("Adena returned no active account address");
      }
      return addr;
    },
    async call(req: MsgCallRequest): Promise<TxReceipt> {
      const adena = getAdena();
      const caller = await this.getAddress();
      const res = await adena.DoContract({
        messages: [
          {
            type: "/vm.m_call",
            value: {
              caller,
              send: req.send ?? "",
              pkg_path: req.pkgPath,
              func: req.func,
              args: req.args,
            },
          },
        ],
        gasWanted: req.gasWanted ?? 2_000_000,
        memo: req.memo,
      });
      if (res.status === "failure") {
        throw new Error(res.message || "Adena transaction rejected");
      }
      return {
        hash: res.data?.hash,
        height: res.data?.height ? Number(res.data.height) : undefined,
        raw: res,
      };
    },
  };
}

export interface GnoConnectBridge {
  getAddress(): Promise<string>;
  signAndBroadcast(req: MsgCallRequest): Promise<TxReceipt>;
}

export function createGnoConnectSigner(bridge: GnoConnectBridge): CaskSigner {
  return {
    kind: "gnoconnect",
    getAddress: () => bridge.getAddress(),
    call: (req) => bridge.signAndBroadcast(req),
  };
}

export function buildGnoConnectURL(req: MsgCallRequest, chainId = "onyx-1"): string {
  const params = new URLSearchParams({
    chainId,
    pkgPath: req.pkgPath,
    func: req.func,
    args: JSON.stringify(req.args),
  });
  if (req.send) params.set("send", req.send);
  if (req.memo) params.set("memo", req.memo);
  return `gnoconnect://call?${params.toString()}`;
}
